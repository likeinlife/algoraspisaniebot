package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/robfig/cron/v3"

	"algobot/internal/store"
)

const (
	helpText = "Я публикую опрос о дне проведения алгоритмов и собираю расписание по голосам. В опросе можно выбрать несколько ответов и переголосовать.\n" +
		"Команды:\n" +
		"/chat_id — ID группы\n" +
		"/poll_now — отправить опрос сейчас\n" +
		"/schedule_now — закрыть опрос и прислать расписание\n" +
		"/test_schedule — расписание по последнему голосованию, опрос не закрывается\n" +
		"/save_poll — ответом на опрос сохранить его для теста\n" +
		"/duty — последний дежурный и история"
	voteSettleDelay = 2 * time.Second
)

type Config struct {
	SchedulerEnabled bool
	CronSpec         string
	Timezone         string
	ScheduleEnabled  bool
	ScheduleCron     string
	SessionHour      int
	SessionMinute    int
	SessionMinutes   int
}

type App struct {
	api        *tgbotapi.BotAPI
	store      *store.Store
	cfg        Config
	cron       *cron.Cron
	loc        *time.Location
	voteSettle time.Duration

	mu         sync.Mutex
	finalizing bool
}

func New(api *tgbotapi.BotAPI, db *store.Store, cfg Config) (*App, error) {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", cfg.Timezone, err)
	}
	if cfg.SessionMinutes <= 0 {
		return nil, errors.New("session duration must be positive")
	}
	if cfg.SessionHour < 0 || cfg.SessionHour > 23 || cfg.SessionMinute < 0 || cfg.SessionMinute > 59 {
		return nil, errors.New("session start is out of range")
	}
	app := &App{
		api:        api,
		store:      db,
		cfg:        cfg,
		loc:        loc,
		voteSettle: voteSettleDelay,
	}
	if !cfg.SchedulerEnabled && !cfg.ScheduleEnabled {
		return app, nil
	}
	c := cron.New(cron.WithLocation(loc))
	if cfg.SchedulerEnabled {
		if _, err := c.AddFunc(cfg.CronSpec, app.publishPoll); err != nil {
			return nil, fmt.Errorf("parse POLL_CRON: %w", err)
		}
	}
	if cfg.ScheduleEnabled {
		if _, err := c.AddFunc(cfg.ScheduleCron, app.publishSchedule); err != nil {
			return nil, fmt.Errorf("parse SCHEDULE_CRON: %w", err)
		}
	}
	app.cron = c
	return app, nil
}

func (a *App) Run(ctx context.Context) error {
	if a.cron != nil {
		a.cron.Start()
		defer a.cron.Stop()
	}

	log.Printf("authenticated with Telegram as @%s (bot_id=%d)", a.api.Self.UserName, a.api.Self.ID)
	chatID, err := a.store.ChatID(ctx)
	if err != nil {
		return fmt.Errorf("read target group: %w", err)
	}
	if chatID == 0 {
		log.Printf("target group is not bound yet; send /chat_id in the group")
	} else {
		chat, err := a.api.GetChat(tgbotapi.ChatInfoConfig{
			ChatConfig: tgbotapi.ChatConfig{ChatID: chatID},
		})
		if err != nil {
			log.Printf("cannot verify target group chat_id=%d: %v (check the ID and that the bot is still in the group)", chatID, err)
		} else {
			log.Printf("target group is accessible: title=%q chat_id=%d type=%s", chat.Title, chat.ID, chat.Type)
		}
	}
	log.Printf("long polling started; polls enabled: %t; schedule enabled: %t; session %02d:%02d for %d minutes (%s)",
		a.cfg.SchedulerEnabled, a.cfg.ScheduleEnabled, a.cfg.SessionHour, a.cfg.SessionMinute, a.cfg.SessionMinutes, a.cfg.Timezone)

	updatesConfig := tgbotapi.NewUpdate(0)
	updatesConfig.Timeout = 60
	updatesConfig.AllowedUpdates = []string{"message", "poll_answer"}
	updates := a.api.GetUpdatesChan(updatesConfig)

	for {
		select {
		case <-ctx.Done():
			a.api.StopReceivingUpdates()
			return ctx.Err()
		case update, ok := <-updates:
			if !ok {
				log.Printf("Telegram update channel closed")
				return nil
			}
			if err := a.handleUpdate(ctx, update); err != nil {
				log.Printf("handle update %d: %v", update.UpdateID, err)
			}
		}
	}
}

func (a *App) handleUpdate(ctx context.Context, update tgbotapi.Update) error {
	if update.Message != nil {
		return a.handleMessage(ctx, update.Message)
	}
	if update.PollAnswer != nil {
		return a.handlePollAnswer(ctx, update.PollAnswer)
	}
	return nil
}

func (a *App) handlePollAnswer(ctx context.Context, answer *tgbotapi.PollAnswer) error {
	if answer == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	poll, found, err := a.store.Poll(ctx, answer.PollID)
	if err != nil {
		return err
	}
	if !found {
		log.Printf("ignore poll answer for unknown poll_id=%s", answer.PollID)
		return nil
	}
	if poll.Closed {
		return nil
	}
	if err := a.store.RememberVoter(ctx, store.KnownVoter{
		ChatID:   poll.ChatID,
		UserID:   answer.User.ID,
		Username: answer.User.UserName,
		LastSeen: time.Now().UTC(),
	}); err != nil {
		return err
	}
	if len(answer.OptionIDs) == 0 {
		log.Printf("poll vote retracted: poll_id=%s user_id=%d", answer.PollID, answer.User.ID)
		return a.store.DeleteVote(ctx, answer.PollID, answer.User.ID)
	}
	log.Printf("poll vote: poll_id=%s user_id=%d username=%s options=%s", answer.PollID, answer.User.ID, answer.User.UserName, encodeOptions(answer.OptionIDs))
	return a.store.UpsertVote(ctx, store.Vote{
		PollID:    answer.PollID,
		UserID:    answer.User.ID,
		Username:  answer.User.UserName,
		OptionIDs: encodeOptions(answer.OptionIDs),
		UpdatedAt: time.Now().UTC(),
	})
}

func (a *App) handleMessage(ctx context.Context, message *tgbotapi.Message) error {
	if message == nil || message.Chat == nil {
		return nil
	}
	command := commandName(message)
	log.Printf("received message update: chat_id=%d type=%s command=%q", message.Chat.ID, message.Chat.Type, command)
	if command == "" || (!message.IsCommand() && !knownCommand(command)) {
		return nil
	}
	if message.Chat.Type != "group" && message.Chat.Type != "supergroup" {
		return nil
	}

	chatID, err := a.store.ChatID(ctx)
	if err != nil {
		return err
	}
	if chatID != 0 && chatID != message.Chat.ID {
		return nil
	}
	if chatID == 0 {
		if command != "chat_id" {
			return a.send(message.Chat.ID, "Сначала привяжите группу командой /chat_id.")
		}
		if err := a.store.SetChatID(ctx, message.Chat.ID); err != nil {
			return err
		}
		log.Printf("bound target group: title=%q chat_id=%d", message.Chat.Title, message.Chat.ID)
	}

	switch command {
	case "chat_id":
		return a.send(message.Chat.ID, fmt.Sprintf("ID этой группы: %d", message.Chat.ID))
	case "start", "help":
		return a.send(message.Chat.ID, helpText)
	case "poll_now":
		if err := a.publishPollToConfiguredChat(ctx); err != nil {
			log.Printf("send poll on command: %v", err)
			return a.send(message.Chat.ID, "Не удалось отправить опрос. Проверьте настройки и права бота.")
		}
		return nil
	case "schedule_now":
		go a.runSchedule(true)
		return nil
	case "test_schedule":
		go a.runTestSchedule()
		return nil
	case "save_poll":
		return a.saveRepliedPoll(ctx, message)
	case "duty":
		text, entities, err := a.dutyReport(ctx)
		if err != nil {
			log.Printf("read duty history: %v", err)
			return a.send(message.Chat.ID, "Не удалось прочитать историю дежурств.")
		}
		return a.sendRich(message.Chat.ID, text, entities)
	default:
		return nil
	}
}

func knownCommand(command string) bool {
	switch command {
	case "chat_id", "start", "help", "poll_now", "schedule_now", "test_schedule", "save_poll", "duty":
		return true
	default:
		return false
	}
}

func commandName(message *tgbotapi.Message) string {
	if message.IsCommand() {
		return message.Command()
	}
	fields := strings.Fields(message.Text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return ""
	}
	command := strings.TrimPrefix(fields[0], "/")
	if at := strings.IndexByte(command, '@'); at >= 0 {
		command = command[:at]
	}
	return command
}

func (a *App) dutyReport(ctx context.Context) (string, []tgbotapi.MessageEntity, error) {
	history, err := a.store.ListDuty(ctx)
	if err != nil {
		return "", nil, err
	}
	text, entities := formatDutyReport(history)
	return text, entities, nil
}

func (a *App) saveRepliedPoll(ctx context.Context, message *tgbotapi.Message) error {
	reply := message.ReplyToMessage
	if reply == nil || reply.Poll == nil || reply.Poll.ID == "" {
		return a.send(message.Chat.ID, "Ответьте этой командой на сообщение с опросом.")
	}
	poll := reply.Poll
	if poll.IsAnonymous {
		return a.send(message.Chat.ID, "Нужен неанонимный опрос: иначе нельзя узнать, кто как проголосовал.")
	}
	if !samePollOptions(poll.Options) {
		return a.send(message.Chat.ID, "В опросе должны быть варианты: Суббота, Воскресенье, Узнать результаты.")
	}
	created := time.Now().UTC()
	if reply.Date > 0 {
		created = time.Unix(int64(reply.Date), 0).UTC()
	}
	err := a.store.SavePoll(ctx, store.Poll{
		ID:        poll.ID,
		ChatID:    message.Chat.ID,
		MessageID: int64(reply.MessageID),
		CreatedAt: created,
		Closed:    poll.IsClosed,
	})
	if errors.Is(err, store.ErrPollExists) {
		return a.send(message.Chat.ID, "Этот опрос уже сохранён.")
	}
	if err != nil {
		log.Printf("save poll %s: %v", poll.ID, err)
		return a.send(message.Chat.ID, "Не удалось сохранить опрос.")
	}
	log.Printf("poll saved from reply: poll_id=%s chat_id=%d message_id=%d closed=%t voters=%d", poll.ID, message.Chat.ID, reply.MessageID, poll.IsClosed, poll.TotalVoterCount)
	if poll.IsClosed {
		return a.send(message.Chat.ID, "Опрос сохранён. Он уже закрыт, а список голосов в сообщении не приходит, поэтому расписание по старым голосам не собрать.")
	}
	if poll.TotalVoterCount > 0 {
		return a.send(message.Chat.ID, "Опрос сохранён. Голоса до этой команды в базу не попали: выберите ответ ещё раз, затем /test_schedule.")
	}
	return a.send(message.Chat.ID, "Опрос сохранён. Голоса с этого момента записываются. Расписание: /test_schedule.")
}

func samePollOptions(options []tgbotapi.PollOption) bool {
	if len(options) != len(pollOptions) {
		return false
	}
	for i, option := range options {
		if option.Text != pollOptions[i] {
			return false
		}
	}
	return true
}

func (a *App) publishPoll() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.publishPollToConfiguredChat(ctx); err != nil {
		log.Printf("send scheduled poll: %v", err)
	}
}

func (a *App) publishPollToConfiguredChat(ctx context.Context) error {
	chatID, err := a.configuredChat(ctx)
	if err != nil {
		return err
	}
	members, err := a.refreshMembers(ctx, chatID)
	if err != nil {
		return err
	}
	if len(members) > 0 {
		sortParticipants(members)
		text, entities := formatPollMentions(members)
		if err := a.sendRich(chatID, text, entities); err != nil {
			return fmt.Errorf("send poll mentions: %w", err)
		}
	} else {
		log.Printf("poll mentions skipped: no known voters in chat_id=%d", chatID)
	}
	poll := tgbotapi.NewPoll(chatID, "Когда проводим алгоритмы?", pollOptions...)
	poll.IsAnonymous = false
	poll.AllowsMultipleAnswers = true
	sent, err := a.api.Send(poll)
	if err != nil {
		return fmt.Errorf("send poll: %w", err)
	}
	if sent.Poll == nil || sent.Poll.ID == "" {
		return errors.New("telegram did not return a poll id")
	}
	if err := a.store.CreatePoll(ctx, store.Poll{
		ID:        sent.Poll.ID,
		ChatID:    chatID,
		MessageID: int64(sent.MessageID),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("save poll %s: %w", sent.Poll.ID, err)
	}
	log.Printf("poll published: poll_id=%s chat_id=%d message_id=%d mentions=%d", sent.Poll.ID, chatID, sent.MessageID, len(members))
	return nil
}

func (a *App) publishSchedule() {
	a.runSchedule(false)
}

func (a *App) runSchedule(report bool) {
	if !a.beginFinalize() {
		return
	}
	defer a.endFinalize()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.publishScheduleToConfiguredChat(ctx); err != nil {
		log.Printf("send schedule: %v", err)
		if !report {
			return
		}
		chatID, chatErr := a.store.ChatID(context.Background())
		if chatErr != nil || chatID == 0 {
			return
		}
		if sendErr := a.send(chatID, scheduleErrorText(err)); sendErr != nil {
			log.Printf("report schedule error: %v", sendErr)
		}
	}
}

func (a *App) publishScheduleToConfiguredChat(ctx context.Context) error {
	chatID, err := a.configuredChat(ctx)
	if err != nil {
		return err
	}
	poll, found, err := a.store.LatestOpenPoll(ctx, chatID)
	if err != nil {
		return err
	}
	if !found {
		return a.resendClosedSchedule(ctx, chatID)
	}
	if _, err := a.api.Send(tgbotapi.NewStopPoll(chatID, int(poll.MessageID))); err != nil {
		log.Printf("stop poll %s: %v", poll.ID, err)
	}
	if err := a.waitVotes(ctx); err != nil {
		return err
	}
	members, err := a.refreshMembers(ctx, chatID)
	if err != nil {
		return err
	}
	text, entities, err := a.freezeSchedule(ctx, poll.ID, members)
	if err != nil || text == "" {
		return err
	}
	if err := a.sendRich(chatID, text, entities); err != nil {
		return fmt.Errorf("send schedule: %w", err)
	}
	log.Printf("schedule published: poll_id=%s chat_id=%d", poll.ID, chatID)
	return nil
}

func (a *App) resendClosedSchedule(ctx context.Context, chatID int64) error {
	poll, found, err := a.store.LatestPoll(ctx, chatID)
	if err != nil {
		return err
	}
	if !found {
		return errNoPoll
	}
	members, err := a.refreshMembers(ctx, chatID)
	if err != nil {
		return err
	}
	text, entities, err := a.scheduleFromVotes(ctx, poll.ID, members, true)
	if err != nil || text == "" {
		return err
	}
	return a.sendRich(chatID, text, entities)
}

func (a *App) runTestSchedule() {
	if !a.beginFinalize() {
		return
	}
	defer a.endFinalize()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.publishTestSchedule(ctx); err != nil {
		log.Printf("test schedule: %v", err)
		chatID, chatErr := a.store.ChatID(context.Background())
		if chatErr != nil || chatID == 0 {
			return
		}
		if sendErr := a.send(chatID, scheduleErrorText(err)); sendErr != nil {
			log.Printf("report test schedule error: %v", sendErr)
		}
	}
}

func (a *App) publishTestSchedule(ctx context.Context) error {
	chatID, err := a.configuredChat(ctx)
	if err != nil {
		return err
	}
	poll, found, err := a.store.LatestPoll(ctx, chatID)
	if err != nil {
		return err
	}
	if !found {
		return errNoPoll
	}
	if !poll.Closed {
		if err := a.waitVotes(ctx); err != nil {
			return err
		}
	}
	members, err := a.refreshMembers(ctx, chatID)
	if err != nil {
		return err
	}
	text, entities, err := a.scheduleFromVotes(ctx, poll.ID, members, false)
	if err != nil || text == "" {
		return err
	}
	if err := a.sendRich(chatID, text, entities); err != nil {
		return fmt.Errorf("send test schedule: %w", err)
	}
	log.Printf("test schedule published: poll_id=%s chat_id=%d closed=%t", poll.ID, chatID, poll.Closed)
	return nil
}

func (a *App) freezeSchedule(ctx context.Context, pollID string, members []Participant) (string, []tgbotapi.MessageEntity, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.scheduleFromVotes(ctx, pollID, members, true)
}

func (a *App) scheduleFromVotes(ctx context.Context, pollID string, members []Participant, commit bool) (string, []tgbotapi.MessageEntity, error) {
	votes, err := a.store.ListVotes(ctx, pollID)
	if err != nil {
		return "", nil, err
	}
	now := time.Now().In(a.loc)
	ballots := filterBallots(ballotsFromVotes(votes), members)
	plan, err := planWeekend(now, a.cfg.SessionHour, a.cfg.SessionMinute, a.cfg.SessionMinutes, ballots)
	if errors.Is(err, errNoDayVotes) || errors.Is(err, errNotEnoughPeople) {
		if clearErr := a.store.DeleteDuty(ctx, pollID); clearErr != nil {
			return "", nil, clearErr
		}
		if commit {
			if closeErr := a.store.ClosePoll(ctx, pollID, now.UTC()); closeErr != nil {
				return "", nil, closeErr
			}
		}
		if errors.Is(err, errNotEnoughPeople) {
			log.Printf("schedule skipped: poll_id=%s has fewer than two people on every day", pollID)
			text, entities := formatNotEnough()
			return text, entities, nil
		}
		log.Printf("schedule skipped: poll_id=%s has no day votes", pollID)
		text, entities := formatNoSession(members)
		return text, entities, nil
	}
	if err != nil {
		return "", nil, err
	}
	duty, err := a.rememberDuty(ctx, pollID, plan, ballots, now)
	if err != nil {
		return "", nil, err
	}
	if commit {
		if err := a.store.ClosePoll(ctx, pollID, now.UTC()); err != nil {
			return "", nil, err
		}
	}
	for _, day := range plan.Days {
		log.Printf("schedule day: poll_id=%s date=%s people=%d", pollID, day.Date.Format("2006-01-02"), len(day.People))
	}
	log.Printf("schedule duty: poll_id=%s user_id=%d", pollID, duty.ID)
	text, entities := formatWeekend(plan, duty, a.cfg.SessionHour, a.cfg.SessionMinute, a.cfg.SessionMinutes)
	return text, entities, nil
}

// rememberDuty reuses the duty stored for this poll when the votes are unchanged
// and that person is still scheduled. Otherwise it selects from the current pool
// and replaces the stored choice. created_at stays put while the same person remains.
func (a *App) rememberDuty(ctx context.Context, pollID string, plan weekendPlan, ballots []ballot, now time.Time) (Participant, error) {
	history, err := a.store.ListDuty(ctx)
	if err != nil {
		return Participant{}, err
	}
	stored, found, err := a.store.DutyByPoll(ctx, pollID)
	if err != nil {
		return Participant{}, err
	}
	var storedPtr *store.DutyAssignment
	if found {
		storedPtr = &stored
	}
	state := voteState(ballots)
	duty, replaced, err := resolveDuty(dutyPool(plan), state, storedPtr, historyWithoutPoll(history, pollID))
	if err != nil {
		return Participant{}, err
	}
	date := plan.Days[0].Date.Format("2006-01-02")
	createdAt := now.UTC()
	if found && duty.ID == stored.UserID {
		createdAt = stored.CreatedAt
	}
	if !found || replaced || stored.DutyDate != date || stored.Username != duty.Username || stored.UserID != duty.ID || stored.VoteState != state {
		if err := a.store.SaveDuty(ctx, store.DutyAssignment{
			DutyDate:  date,
			PollID:    pollID,
			UserID:    duty.ID,
			Username:  duty.Username,
			VoteState: state,
			CreatedAt: createdAt,
		}); err != nil {
			return Participant{}, err
		}
	}
	return duty, nil
}

func (a *App) refreshMembers(ctx context.Context, chatID int64) ([]Participant, error) {
	voters, err := a.store.ListKnownVoters(ctx, chatID)
	if err != nil {
		return nil, err
	}
	people := make([]Participant, 0, len(voters))
	for _, voter := range voters {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		member, err := a.api.GetChatMember(tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: chatID, UserID: voter.UserID},
		})
		if err != nil {
			log.Printf("chat member check failed: chat_id=%d user_id=%d: %v", chatID, voter.UserID, err)
			people = append(people, Participant{ID: voter.UserID, Username: voter.Username})
			continue
		}
		if !memberInChat(member.Status, member.IsMember) {
			log.Printf("remove voter who left the group: chat_id=%d user_id=%d status=%s", chatID, voter.UserID, member.Status)
			if err := a.store.ForgetVoter(ctx, chatID, voter.UserID); err != nil {
				return nil, err
			}
			continue
		}
		username := voter.Username
		firstName := ""
		if member.User != nil {
			firstName = member.User.FirstName
			if member.User.UserName != "" {
				username = member.User.UserName
			}
		}
		if username != voter.Username {
			if err := a.store.RememberVoter(ctx, store.KnownVoter{
				ChatID:   chatID,
				UserID:   voter.UserID,
				Username: username,
				LastSeen: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
		}
		people = append(people, Participant{ID: voter.UserID, Username: username, FirstName: firstName})
	}
	return people, nil
}

func (a *App) waitVotes(ctx context.Context) error {
	if a.voteSettle <= 0 {
		return nil
	}
	timer := time.NewTimer(a.voteSettle)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (a *App) beginFinalize() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.finalizing {
		return false
	}
	a.finalizing = true
	return true
}

func (a *App) endFinalize() {
	a.mu.Lock()
	a.finalizing = false
	a.mu.Unlock()
}

func (a *App) configuredChat(ctx context.Context) (int64, error) {
	chatID, err := a.store.ChatID(ctx)
	if err != nil {
		return 0, fmt.Errorf("read target chat: %w", err)
	}
	if chatID == 0 {
		return 0, errors.New("target chat is not bound; send /chat_id in the target group first")
	}
	return chatID, nil
}

func (a *App) send(chatID int64, text string) error {
	return a.sendRich(chatID, text, nil)
}

func (a *App) sendRich(chatID int64, text string, entities []tgbotapi.MessageEntity) error {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.Entities = entities
	_, err := a.api.Send(msg)
	return err
}
