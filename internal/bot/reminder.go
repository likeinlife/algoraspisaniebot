package bot

import (
	"context"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/robfig/cron/v3"
)

func (a *App) checkReminder(schedule cron.Schedule) {
	now := time.Now().In(a.loc)
	until := schedule.Next(now).Sub(now)
	if until <= 0 || until > time.Hour || !a.publicationMu.TryLock() {
		return
	}
	defer a.publicationMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.remind(ctx); err != nil {
		log.Printf("poll reminder: %v", err)
	}
}

func (a *App) remind(ctx context.Context) error {
	group, err := a.store.ChatID(ctx)
	if err != nil || group == 0 {
		return err
	}
	poll, found, err := a.store.LatestOpenPoll(ctx, group)
	if err != nil || !found {
		return err
	}
	votes, err := a.store.ListVotes(ctx, poll.ID)
	if err != nil {
		return err
	}
	sat, sun := splitDays(ballotsFromVotes(votes))
	var days []string
	if len(sat) == 1 {
		days = append(days, "субботу")
	}
	if len(sun) == 1 {
		days = append(days, "воскресенье")
	}
	if len(days) == 0 {
		return nil
	}
	claimed, err := a.store.ClaimReminder(ctx, poll.ID)
	if err != nil || !claimed {
		return err
	}
	msg := tgbotapi.NewMessage(group, "На "+strings.Join(days, " и на ")+" пока по одному участнику. Кто может составить пару? Отметьтесь в опросе.")
	if len(days) == 1 {
		msg.Text = "На " + days[0] + " пока один участник. Кто может составить пару? Отметьтесь в опросе."
	}
	msg.ReplyToMessageID = int(poll.MessageID)
	if _, err := a.api.Send(msg); err != nil {
		if releaseErr := a.store.ReleaseReminder(ctx, poll.ID); releaseErr != nil {
			return releaseErr
		}
		return err
	}
	return nil
}
