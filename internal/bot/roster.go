package bot

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"algobot/internal/store"
)

const (
	optionSaturday = 0
	optionSunday   = 1
	optionResults  = 2
)

var pollOptions = []string{"Суббота", "Воскресенье", "Узнать результаты"}

var (
	errNoDayVotes       = errors.New("no votes for saturday or sunday")
	errNotEnoughPeople  = errors.New("not enough people for a session")
	errNoDutyCandidates = errors.New("no duty candidates")
	errNoSessionDays    = errors.New("no upcoming session days")
	errNoPoll           = errors.New("no poll")
)

// Participant is someone who can be mentioned or chosen as the duty person.
// ID is the Telegram user id. Username is stored without @.
type Participant struct {
	ID        int64
	Username  string
	FirstName string
}

func (p Participant) Label() string {
	if p.Username != "" {
		return "@" + p.Username
	}
	return strconv.FormatInt(p.ID, 10)
}

func (p Participant) displayName() string {
	if name := strings.TrimSpace(p.FirstName); name != "" {
		return name
	}
	return p.Label()
}

type ballot struct {
	UserID    int64
	Username  string
	FirstName string
	Options   map[int]struct{}
}

type daySchedule struct {
	Date   time.Time
	People []Participant
}

type weekendPlan struct {
	Days []daySchedule
}

// ParseClock parses a 24-hour HH:MM value.
func ParseClock(raw string) (hour, minute int, err error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 0, 0, errors.New("clock must be HH:MM")
	}
	hour, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, errors.New("clock must be HH:MM")
	}
	minute, err = strconv.Atoi(parts[1])
	if err != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, errors.New("clock must be HH:MM in 24-hour time")
	}
	return hour, minute, nil
}

// ParseMinutes parses a session length. The upper bound is one day.
func ParseMinutes(raw string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 || n > 24*60 {
		return 0, errors.New("duration must be a positive number of minutes up to 1440")
	}
	return n, nil
}

func encodeOptions(ids []int) string {
	copied := append([]int(nil), ids...)
	sort.Ints(copied)
	parts := make([]string, len(copied))
	for i, id := range copied {
		parts[i] = strconv.Itoa(id)
	}
	return strings.Join(parts, ",")
}

func decodeOptions(raw string) map[int]struct{} {
	out := map[int]struct{}{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		out[n] = struct{}{}
	}
	return out
}

func ballotsFromVotes(votes []store.Vote) []ballot {
	out := make([]ballot, 0, len(votes))
	for _, vote := range votes {
		out = append(out, ballot{
			UserID:   vote.UserID,
			Username: vote.Username,
			Options:  decodeOptions(vote.OptionIDs),
		})
	}
	return out
}

// planWeekend assigns every day-voter to exactly one day. People who voted for
// both days are placed so that neither day is left with a single person when a
// paired day is possible, and then so the two days are as even as possible.
// A person is never scheduled on both Saturday and Sunday.
func planWeekend(now time.Time, hour, minute, duration int, votes []ballot) (weekendPlan, error) {
	var saturdayOnly, sundayOnly, both []Participant
	for _, vote := range votes {
		onSaturday, onSunday := dayChoice(vote.Options)
		if !onSaturday && !onSunday {
			continue
		}
		person := Participant{ID: vote.UserID, Username: vote.Username, FirstName: vote.FirstName}
		switch {
		case onSaturday && onSunday:
			both = append(both, person)
		case onSaturday:
			saturdayOnly = append(saturdayOnly, person)
		default:
			sundayOnly = append(sundayOnly, person)
		}
	}
	if len(saturdayOnly)+len(sundayOnly)+len(both) == 0 {
		return weekendPlan{}, errNoDayVotes
	}
	sortParticipants(both)
	saturday, sunday := assignDualVoters(saturdayOnly, sundayOnly, both)
	var days []daySchedule
	for _, side := range []struct {
		people  []Participant
		weekday time.Weekday
	}{
		{saturday, time.Saturday},
		{sunday, time.Sunday},
	} {
		if len(side.people) < 2 {
			continue
		}
		date, ok := nextSessionDate(now, side.weekday, hour, minute, duration)
		if !ok {
			return weekendPlan{}, errNoSessionDays
		}
		days = append(days, daySchedule{Date: date, People: side.people})
	}
	if len(days) == 0 {
		return weekendPlan{}, errNotEnoughPeople
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Date.Before(days[j].Date) })
	return weekendPlan{Days: days}, nil
}

// assignDualVoters puts each person who voted for both days onto one day.
// Bit i of the mask sends both[i] to Sunday; an unset bit sends them to Saturday.
// The first equally good mask wins, so ties prefer Saturday.
func assignDualVoters(saturdayOnly, sundayOnly, both []Participant) (saturday, sunday []Participant) {
	bestSingletons := 3
	bestDiff := int(^uint(0) >> 1)
	for mask := 0; mask < 1<<len(both); mask++ {
		sat := append([]Participant{}, saturdayOnly...)
		sun := append([]Participant{}, sundayOnly...)
		for i, person := range both {
			if mask&(1<<i) != 0 {
				sun = append(sun, person)
			} else {
				sat = append(sat, person)
			}
		}
		singletons := 0
		if len(sat) == 1 {
			singletons++
		}
		if len(sun) == 1 {
			singletons++
		}
		diff := len(sat) - len(sun)
		if diff < 0 {
			diff = -diff
		}
		if singletons < bestSingletons || (singletons == bestSingletons && diff < bestDiff) {
			bestSingletons = singletons
			bestDiff = diff
			saturday = sat
			sunday = sun
		}
	}
	sortParticipants(saturday)
	sortParticipants(sunday)
	return saturday, sunday
}

func dayChoice(options map[int]struct{}) (saturday, sunday bool) {
	for option := range options {
		switch option {
		case optionSaturday:
			saturday = true
		case optionSunday:
			sunday = true
		default:
			if option == optionResults {
				continue
			}
		}
	}
	return saturday, sunday
}

func sortParticipants(people []Participant) {
	sort.Slice(people, func(i, j int) bool {
		left := strings.ToLower(people[i].displayName())
		right := strings.ToLower(people[j].displayName())
		if left != right {
			return left < right
		}
		return people[i].ID < people[j].ID
	})
}

func samePerson(a, b Participant) bool {
	if a.ID != 0 && b.ID != 0 {
		return a.ID == b.ID
	}
	return a.Username != "" && strings.EqualFold(a.Username, b.Username)
}

type dutyStats struct {
	count int
	last  time.Time
	seen  bool
}

// selectDuty picks among the given candidates only. Callers must pass voters
// of the chosen day, so someone who did not vote cannot be selected.
// The candidate who has never been on duty wins. Otherwise the one whose latest
// assignment is oldest wins. Ties break toward fewer assignments, then the
// earlier candidate.
func selectDuty(candidates []Participant, history []store.DutyAssignment) (Participant, error) {
	if len(candidates) == 0 {
		return Participant{}, errNoDutyCandidates
	}
	stats := make([]dutyStats, len(candidates))
	for _, item := range history {
		person := Participant{ID: item.UserID, Username: item.Username}
		for i, candidate := range candidates {
			if !samePerson(person, candidate) {
				continue
			}
			stats[i].count++
			if !stats[i].seen || item.CreatedAt.After(stats[i].last) {
				stats[i].last = item.CreatedAt
				stats[i].seen = true
			}
			break
		}
	}
	best := 0
	for i := 1; i < len(candidates); i++ {
		if dutyLess(stats[i], stats[best]) {
			best = i
		}
	}
	return candidates[best], nil
}

// voteState is the voting snapshot that a duty choice belongs to.
// Order and display names do not change it. Only who voted and for what does.
func voteState(votes []ballot) string {
	copied := append([]ballot(nil), votes...)
	sort.Slice(copied, func(i, j int) bool { return copied[i].UserID < copied[j].UserID })
	parts := make([]string, len(copied))
	for i, vote := range copied {
		ids := make([]int, 0, len(vote.Options))
		for id := range vote.Options {
			ids = append(ids, id)
		}
		parts[i] = strconv.FormatInt(vote.UserID, 10) + "=" + encodeOptions(ids)
	}
	return strings.Join(parts, ";")
}

// dutyPool is everyone placed on a published day. A person left off the
// schedule, including a day that had only one voter, is not a candidate.
func dutyPool(plan weekendPlan) []Participant {
	var pool []Participant
	seen := map[int64]struct{}{}
	for _, day := range plan.Days {
		for _, person := range day.People {
			if person.ID == 0 {
				continue
			}
			if _, ok := seen[person.ID]; ok {
				continue
			}
			seen[person.ID] = struct{}{}
			pool = append(pool, person)
		}
	}
	sortParticipants(pool)
	return pool
}

// resolveDuty keeps the person already stored for this vote state while they
// remain in the pool. A different vote state, or a stored person who is no
// longer in the pool, selects again. history must omit the current poll, so a
// new choice rotates against earlier polls only.
// The bool reports whether this is a new selection.
func resolveDuty(pool []Participant, state string, stored *store.DutyAssignment, history []store.DutyAssignment) (Participant, bool, error) {
	if stored != nil && stored.VoteState == state {
		person := Participant{ID: stored.UserID, Username: stored.Username}
		for _, candidate := range pool {
			if samePerson(person, candidate) {
				return candidate, false, nil
			}
		}
	}
	picked, err := selectDuty(pool, history)
	if err != nil {
		return Participant{}, false, err
	}
	return picked, true, nil
}

func historyWithoutPoll(history []store.DutyAssignment, pollID string) []store.DutyAssignment {
	out := make([]store.DutyAssignment, 0, len(history))
	for _, item := range history {
		if item.PollID == pollID {
			continue
		}
		out = append(out, item)
	}
	return out
}

func dutyLess(a, b dutyStats) bool {
	if a.seen != b.seen {
		return !a.seen
	}
	if !a.seen {
		return false
	}
	if !a.last.Equal(b.last) {
		return a.last.Before(b.last)
	}
	return a.count < b.count
}

func filterBallots(votes []ballot, people []Participant) []ballot {
	present := presentPeople(people)
	out := make([]ballot, 0, len(votes))
	for _, vote := range votes {
		person, ok := present[vote.UserID]
		if !ok {
			continue
		}
		if person.Username != "" {
			vote.Username = person.Username
		}
		if person.FirstName != "" {
			vote.FirstName = person.FirstName
		}
		out = append(out, vote)
	}
	return out
}

func nextSessionDate(now time.Time, weekday time.Weekday, hour, minute, duration int) (time.Time, bool) {
	dates := upcomingSessionDates(now, []time.Weekday{weekday}, hour, minute, duration)
	if len(dates) == 0 {
		return time.Time{}, false
	}
	return dates[0], true
}

func upcomingSessionDates(now time.Time, weekdays []time.Weekday, hour, minute, duration int) []time.Time {
	if len(weekdays) == 0 {
		return nil
	}
	loc := now.Location()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	var dates []time.Time
	seen := map[string]struct{}{}
	for _, weekday := range weekdays {
		for i := 0; i < 8; i++ {
			day := startOfDay.AddDate(0, 0, i)
			if day.Weekday() != weekday {
				continue
			}
			end := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc).Add(time.Duration(duration) * time.Minute)
			if end.After(now) {
				key := day.Format("2006-01-02")
				if _, ok := seen[key]; !ok {
					seen[key] = struct{}{}
					dates = append(dates, day)
				}
			}
			break
		}
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
	return dates
}

// memberInChat reports whether a getChatMember status still belongs to the group.
// Restricted users count only while is_member is true. left and kicked do not.
func memberInChat(status string, isMember bool) bool {
	switch status {
	case "creator", "administrator", "member":
		return true
	case "restricted":
		return isMember
	default:
		return false
	}
}

func presentPeople(people []Participant) map[int64]Participant {
	set := make(map[int64]Participant, len(people))
	for _, person := range people {
		if person.ID == 0 {
			continue
		}
		set[person.ID] = person
	}
	return set
}

func formatWeekend(plan weekendPlan, duty Participant, hour, minute, duration int) (string, []tgbotapi.MessageEntity) {
	var b mentionBuilder
	for i, day := range plan.Days {
		if i > 0 {
			b.text("\n\n")
		}
		b.text(fmt.Sprintf("%s %d\n", shortWeekday[day.Date.Weekday()], day.Date.Day()))
		for _, line := range dayLines(day, hour, minute, duration) {
			b.text("\n")
			b.text(line.start.Format("15:04"))
			b.text(" ")
			b.mention(line.left)
			if line.hasRight {
				b.text(" - ")
				b.mention(line.right)
			}
		}
	}
	if duty.ID != 0 || duty.Username != "" || duty.FirstName != "" {
		b.text("\n\nДежурный: ")
		b.mention(duty)
	}
	return b.done()
}

type sessionLine struct {
	start    time.Time
	left     Participant
	right    Participant
	hasRight bool
}

func dayLines(day daySchedule, hour, minute, duration int) []sessionLine {
	people := day.People
	if len(people) == 0 {
		return nil
	}
	start := time.Date(day.Date.Year(), day.Date.Month(), day.Date.Day(), hour, minute, 0, 0, day.Date.Location())
	lines := make([]sessionLine, len(people))
	for i, person := range people {
		line := sessionLine{
			start: start.Add(time.Duration(i*duration) * time.Minute),
			left:  person,
		}
		if len(people) > 1 {
			line.right = people[(i+1)%len(people)]
			line.hasRight = true
		}
		lines[i] = line
	}
	return lines
}

func formatPollMentions(people []Participant) (string, []tgbotapi.MessageEntity) {
	var b mentionBuilder
	b.text("Голосование: когда проводим алгоритмы?\n")
	for i, person := range people {
		if i > 0 {
			b.text(" ")
		}
		b.mention(person)
	}
	return b.done()
}

func formatNotEnough() (string, []tgbotapi.MessageEntity) {
	return "Недостаточно человек.", nil
}

func formatNoSession(people []Participant) (string, []tgbotapi.MessageEntity) {
	var b mentionBuilder
	b.text("Никто не проголосовал за субботу или воскресенье.")
	appendMentions(&b, people)
	return b.done()
}

func appendMentions(b *mentionBuilder, people []Participant) {
	if len(people) == 0 {
		return
	}
	b.text("\n\n")
	for i, person := range people {
		if i > 0 {
			b.text(" ")
		}
		b.mention(person)
	}
}

const dutyHistoryLimit = 10

func formatDutyReport(history []store.DutyAssignment) (string, []tgbotapi.MessageEntity) {
	if len(history) == 0 {
		return "Дежурный ещё не выбирался.", nil
	}
	last := history[len(history)-1]
	var b mentionBuilder
	b.text("Последний дежурный: ")
	b.mention(Participant{ID: last.UserID, Username: last.Username})
	b.text("\n" + formatDutyDate(last.DutyDate) + "\n\nИстория:\n")
	start := 0
	if len(history) > dutyHistoryLimit {
		start = len(history) - dutyHistoryLimit
	}
	for i := len(history) - 1; i >= start; i-- {
		item := history[i]
		b.text(formatDutyDate(item.DutyDate) + " — ")
		b.mention(Participant{ID: item.UserID, Username: item.Username})
		b.text("\n")
	}
	return b.done()
}

func formatDutyDate(value string) string {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return value
	}
	return parsed.Format("02.01.2006")
}

func scheduleErrorText(err error) string {
	if errors.Is(err, errNoPoll) {
		return "Нет голосования. Сначала отправьте опрос командой /poll_now."
	}
	return "Не удалось опубликовать расписание. Проверьте настройки и права бота."
}

var shortWeekday = [...]string{"Вск", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб"}

type mentionBuilder struct {
	b        strings.Builder
	entities []tgbotapi.MessageEntity
}

func (m *mentionBuilder) text(value string) {
	m.b.WriteString(value)
}

func (m *mentionBuilder) mention(person Participant) {
	label := person.displayName()
	if person.ID != 0 {
		m.entities = append(m.entities, tgbotapi.MessageEntity{
			Type:   "text_mention",
			Offset: utf16Len(m.b.String()),
			Length: utf16Len(label),
			User:   &tgbotapi.User{ID: person.ID, UserName: person.Username},
		})
	}
	m.b.WriteString(label)
}

func (m *mentionBuilder) done() (string, []tgbotapi.MessageEntity) {
	return m.b.String(), m.entities
}

func utf16Len(value string) int {
	return len(utf16.Encode([]rune(value)))
}
