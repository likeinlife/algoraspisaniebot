package bot

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"algobot/internal/store"
)

type pair struct{ A, B int64 }

func partners(a, b int64) pair {
	if a > b {
		a, b = b, a
	}
	return pair{a, b}
}

type scheduledPair struct {
	pair
	Date string
}

// The frozen Telegram message can be resent even if membership, settings or
// the weekend have changed. Pair history only sees acknowledged publications.
type scheduleSnapshot struct {
	Text     string
	Entities []tgbotapi.MessageEntity
	Pairs    []scheduledPair
}

func (a *App) groupSchedule(ctx context.Context, poll store.Poll, commit bool) (scheduleSnapshot, error) {
	var result scheduleSnapshot
	raw, err := a.store.Snapshot(ctx, poll.ID)
	if err != nil {
		return result, err
	}
	if raw != "" {
		err = json.Unmarshal([]byte(raw), &result)
		return result, err
	}
	members, err := a.groupMembers(ctx, poll.ChatID, commit)
	if err != nil {
		return result, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	votes, err := a.store.ListVotes(ctx, poll.ID)
	if err != nil {
		return result, err
	}
	now := time.Now().In(a.loc)
	result, duty, err := a.simulate(ctx, poll.ChatID, poll.ID, filterBallots(ballotsFromVotes(votes), members), members, now)
	if err != nil || !commit {
		return result, err
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	return result, a.store.FreezeSchedule(ctx, poll.ID, string(payload), duty, now)
}

func (a *App) simulate(ctx context.Context, chatID int64, pollID string, votes []ballot, members []Participant, now time.Time) (scheduleSnapshot, *store.DutyAssignment, error) {
	var result scheduleSnapshot
	plan, err := planWeekend(now, a.cfg.SessionHour, a.cfg.SessionMinute, a.cfg.SessionMinutes, votes)
	switch {
	case errors.Is(err, errNotEnoughPeople):
		result.Text, result.Entities = formatNotEnough()
		return result, nil, nil
	case errors.Is(err, errNoDayVotes):
		result.Text, result.Entities = formatNoSession(members)
		return result, nil, nil
	case err != nil:
		return result, nil, err
	}
	last, _, err := a.pairHistory(ctx, chatID, pollID)
	if err != nil {
		return result, nil, err
	}
	preferFreshPairs(plan, votes, last)
	history, err := a.store.ListDuty(ctx)
	if err != nil {
		return result, nil, err
	}
	var previous *store.DutyAssignment
	for i := range history {
		if pollID != "" && history[i].PollID == pollID {
			previous = &history[i]
			break
		}
	}
	state := voteState(votes)
	duty, _, err := resolveDuty(dutyPool(plan), state, previous, historyWithoutPoll(history, pollID))
	if err != nil {
		return result, nil, err
	}
	record := store.DutyAssignment{PollID: pollID, DutyDate: plan.Days[0].Date.Format(time.DateOnly), UserID: duty.ID, Username: duty.Username, VoteState: state, CreatedAt: now}
	if previous != nil && previous.UserID == duty.ID {
		record.CreatedAt = previous.CreatedAt
	}
	result.Text, result.Entities = formatWeekend(plan, duty, a.cfg.SessionHour, a.cfg.SessionMinute, a.cfg.SessionMinutes)
	for _, day := range plan.Days {
		for i, p := range day.People {
			if i == 1 && len(day.People) == 2 {
				break
			}
			result.Pairs = append(result.Pairs, scheduledPair{partners(p.ID, day.People[(i+1)%len(day.People)].ID), day.Date.Format(time.DateOnly)})
		}
	}
	return result, &record, nil
}

func (a *App) pairHistory(ctx context.Context, chatID int64, exclude string) (last, first map[pair]string, err error) {
	rows, err := a.store.PublishedSnapshots(ctx, chatID, exclude)
	if err != nil {
		return nil, nil, err
	}
	last, first = map[pair]string{}, map[pair]string{}
	for _, raw := range rows {
		var snapshot scheduleSnapshot
		if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
			return nil, nil, err
		}
		for _, meeting := range snapshot.Pairs {
			p := meeting.pair
			if meeting.Date > last[p] {
				last[p] = meeting.Date
			}
			if first[p] == "" || meeting.Date < first[p] {
				first[p] = meeting.Date
			}
		}
	}
	return last, first, nil
}

// A swap affects only the two incoming and two outgoing links. Compare them
// newest first, including the closing link of each day's circle.
func preferFreshPairs(plan weekendPlan, votes []ballot, last map[pair]string) {
	if len(last) == 0 {
		return
	}
	flexible := map[int64]bool{}
	for _, v := range votes {
		s, u := dayChoice(v.Options)
		flexible[v.UserID] = s && u
	}
	type position struct{ day, index int }
	var positions []position
	for d, day := range plan.Days {
		for i := range day.People {
			positions = append(positions, position{d, i})
		}
	}
	for i, x := range positions {
		for _, y := range positions[i+1:] {
			left, right := plan.Days[x.day].People, plan.Days[y.day].People
			if x.day != y.day && (!flexible[left[x.index].ID] || !flexible[right[y.index].ID]) {
				continue
			}
			edges := [4]position{x, {x.day, (x.index + len(left) - 1) % len(left)}, y, {y.day, (y.index + len(right) - 1) % len(right)}}
			score := func() [4]string {
				var dates [4]string
				for k, e := range edges {
					if slices.Contains(edges[:k], e) {
						continue
					}
					p := plan.Days[e.day].People
					dates[k] = last[partners(p[e.index].ID, p[(e.index+1)%len(p)].ID)]
				}
				slices.Sort(dates[:])
				slices.Reverse(dates[:])
				return dates
			}
			before := score()
			left[x.index], right[y.index] = right[y.index], left[x.index]
			after := score()
			if slices.Compare(after[:], before[:]) >= 0 {
				left[x.index], right[y.index] = right[y.index], left[x.index]
			}
		}
	}
}
