package bot

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func monday(t time.Time) time.Time {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

func (a *App) stats(ctx context.Context, group, dest int64, args []string) error {
	now := time.Now().In(a.loc)
	start := monday(now).AddDate(0, 0, -21)
	end := start.AddDate(0, 0, 28)
	detail := len(args) > 0
	if detail {
		date, err := time.ParseInLocation(time.DateOnly, args[0], a.loc)
		if len(args) != 1 || err != nil {
			return a.send(dest, "Укажите дату недели, например /stats "+now.Format(time.DateOnly))
		}
		start = monday(date)
		end = start.AddDate(0, 0, 7)
	}
	polls, err := a.store.PeriodPolls(ctx, group, start, end)
	if err != nil {
		return err
	}
	unique := map[int64]bool{}
	var satPairs, sunPairs, flexDays int
	var lines strings.Builder
	for _, poll := range polls {
		rows, err := a.store.ListVotes(ctx, poll.ID)
		if err != nil {
			return err
		}
		votes := ballotsFromVotes(rows)
		exclusiveSat, exclusiveSun := 0, 0
		for _, v := range votes {
			s, u := dayChoice(v.Options)
			if s || u {
				unique[v.UserID] = true
			}
			if s && !u {
				exclusiveSat++
			}
			if u && !s {
				exclusiveSun++
			}
		}
		sat, sun := splitDays(votes)
		if len(sat) >= 2 {
			satPairs++
			if exclusiveSat < 2 {
				flexDays++
			}
		}
		if len(sun) >= 2 {
			sunPairs++
			if exclusiveSun < 2 {
				flexDays++
			}
		}
		if detail {
			fmt.Fprintf(&lines, "\nОпрос %s · после распределения: сб %d, вс %d", poll.CreatedAt.In(a.loc).Format("02.01 15:04"), len(sat), len(sun))
		}
	}
	body := fmt.Sprintf("Голоса группы · %s–%s\nОпросов: %d\nВыбрали хотя бы один день: %d чел.\nНабралась пара по голосам: суббота — %d из %d, воскресенье — %d из %d.\nДней, где помог голос «оба дня»: %d", start.Format("02.01"), end.AddDate(0, 0, -1).Format("02.01.2006"), len(polls), len(unique), satPairs, len(polls), sunPairs, len(polls), flexDays)
	if detail {
		body += lines.String()
	} else {
		_, first, err := a.pairHistory(ctx, group, "")
		if err != nil {
			return err
		}
		month := now.Format("2006-01")
		count := 0
		for _, date := range first {
			if strings.HasPrefix(date, month) {
				count++
			}
		}
		body += fmt.Sprintf("\nНовых пар в расписаниях за %s: %d", month, count)
		if dest != group {
			body += "\nПодробнее за неделю: /stats " + now.Format(time.DateOnly)
		}
	}
	return a.sendLines(dest, body)
}
