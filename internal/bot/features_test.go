package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"algobot/internal/store"
)

type telegramStub struct {
	role         string
	failSend     bool
	messages     []string
	destinations []string
}

func (s *telegramStub) Do(r *http.Request) (*http.Response, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	result := "{}"
	switch path.Base(r.URL.Path) {
	case "getChatMember":
		if r.Form.Get("chat_id") != "-7" {
			return nil, errors.New("wrong group")
		}
		result = fmt.Sprintf(`{"status":%q}`, s.role)
	case "sendMessage":
		if s.failSend {
			return nil, errors.New("send failed")
		}
		s.messages = append(s.messages, r.Form.Get("text"))
		s.destinations = append(s.destinations, r.Form.Get("chat_id"))
	case "stopPoll":
	default:
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + "}"))}, nil
}

func testApp(t *testing.T) (*App, *telegramStub) {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SetChatID(context.Background(), -7); err != nil {
		t.Fatal(err)
	}
	stub := &telegramStub{role: "administrator"}
	api := &tgbotapi.BotAPI{Client: stub}
	api.SetAPIEndpoint(tgbotapi.APIEndpoint)
	app, err := New(api, db, Config{Timezone: "Europe/Moscow", SessionHour: 11, SessionMinutes: 45})
	if err != nil {
		t.Fatal(err)
	}
	app.voteSettle = 0
	return app, stub
}

func seedPoll(t *testing.T, a *App, options ...string) {
	t.Helper()
	ctx := context.Background()
	if err := a.store.CreatePoll(ctx, store.Poll{ID: "p", ChatID: -7, MessageID: 10, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for i, opt := range options {
		id := int64(i + 10)
		name := "person" + strconv.Itoa(i)
		if err := a.store.RememberVoter(ctx, store.KnownVoter{ChatID: -7, UserID: id, Username: name, LastSeen: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := a.store.UpsertVote(ctx, store.Vote{PollID: "p", UserID: id, Username: name, OptionIDs: opt, UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateSandboxAndStats(t *testing.T) {
	a, telegram := testApp(t)
	ctx := context.Background()
	a.cfg.AdminIDs = []int64{1, 2}
	telegram.role = "member"
	seedPoll(t, a, "0", "0,1", "2")
	dm := func(id int64, cmd string) string {
		t.Helper()
		m := tgbotapi.Message{Chat: &tgbotapi.Chat{ID: id, Type: "private"}, From: &tgbotapi.User{ID: id}, Text: cmd}
		if err := a.handleMessage(ctx, &m); err != nil {
			t.Fatal(err)
		}
		i := len(telegram.messages) - 1
		if telegram.destinations[i] != strconv.FormatInt(id, 10) {
			t.Fatal("private output sent elsewhere")
		}
		return telegram.messages[i]
	}
	if msg := dm(1, "/sandbox копия"); !strings.Contains(msg, "@person0") {
		t.Fatal(msg)
	}
	if msg := dm(1, "/sandbox вс @person0"); !strings.Contains(msg, "@person0 — воскресенье") {
		t.Fatal(msg)
	}
	if msg := dm(1, "/sandbox сб Аня"); !strings.Contains(msg, "Аня — суббота") {
		t.Fatal(msg)
	}
	if msg := dm(2, "/sandbox"); strings.Contains(msg, "@person0") || strings.Contains(msg, "Аня — суббота") {
		t.Fatal(msg)
	}
	if msg := dm(1, "/stats"); !strings.Contains(msg, "Выбрали хотя бы один день: 2 чел.") || !strings.Contains(msg, "помог голос «оба дня»: 1") {
		t.Fatal(msg)
	}
	if msg := dm(1, "/stats "+time.Now().In(a.loc).Format(time.DateOnly)); !strings.Contains(msg, "сб 2, вс 0") {
		t.Fatal(msg)
	}
	telegram.role = "creator"
	for _, cmd := range []string{"/stats", "/sandbox пусто"} {
		if msg := dm(3, cmd); !strings.Contains(msg, "доступна администраторам") {
			t.Fatal(msg)
		}
	}
	if msg := dm(1, "/sandbox"); !strings.Contains(msg, "Аня — суббота") {
		t.Fatal(msg)
	}
	votes, err := a.store.ListVotes(ctx, "p")
	if err != nil || len(votes) != 3 || votes[0].OptionIDs != "0" {
		t.Fatalf("live votes changed: %v %v", votes, err)
	}
	if err := a.publishTestSchedule(ctx); err != nil {
		t.Fatal(err)
	}
	open, found, err := a.store.LatestOpenPoll(ctx, -7)
	if !found || err != nil || open.ID != "p" {
		t.Fatalf("open poll: %v %v", open, err)
	}
	history, err := a.store.ListDuty(ctx)
	if len(history) != 0 || err != nil {
		t.Fatalf("preview saved duty: %v %v", history, err)
	}
}

func TestRetryPublicationKeepsPairsAndMessage(t *testing.T) {
	a, telegram := testApp(t)
	seedPoll(t, a, "0", "0")
	ctx := context.Background()
	telegram.failSend = true
	if err := a.publishScheduleToConfiguredChat(ctx); err == nil {
		t.Fatal("expected delivery failure")
	}
	last, _, err := a.pairHistory(ctx, -7, "")
	if err != nil || len(last) != 0 {
		t.Fatalf("unpublished pairs %v, %v", last, err)
	}
	telegram.failSend = false
	if err := a.publishScheduleToConfiguredChat(ctx); err != nil {
		t.Fatal(err)
	}
	last, _, err = a.pairHistory(ctx, -7, "")
	if err != nil || len(last) != 1 || last[partners(10, 11)] == "" {
		t.Fatalf("published pairs %v, %v", last, err)
	}
	a.cfg.SessionHour = 18
	if err := a.publishScheduleToConfiguredChat(ctx); err != nil {
		t.Fatal(err)
	}
	if telegram.messages[0] != telegram.messages[1] {
		t.Fatal("resend changed the schedule")
	}
}

func TestReminderRetriesThenStops(t *testing.T) {
	a, telegram := testApp(t)
	ctx := context.Background()
	seedPoll(t, a, "0", "0,1", "1")
	telegram.failSend = true
	if err := a.remind(ctx); err == nil {
		t.Fatal("expected send failure")
	}
	telegram.failSend = false
	for i := 0; i < 2; i++ {
		if err := a.remind(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(telegram.messages) != 1 || !strings.Contains(telegram.messages[0], "На воскресенье пока один") {
		t.Fatal(telegram.messages)
	}
}

func TestFreshPairsCanSwapFlexibleVotersAcrossDays(t *testing.T) {
	votes := []ballot{dayVote(1, "А", 0), dayVote(2, "Б", 1), dayVote(3, "В", 0, 1), dayVote(4, "Г", 0, 1)}
	plan, err := planWeekend(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC), 11, 0, 45, votes)
	if err != nil {
		t.Fatal(err)
	}
	last := map[pair]string{}
	for _, day := range plan.Days {
		last[partners(day.People[0].ID, day.People[1].ID)] = "2026-11-21"
	}
	preferFreshPairs(plan, votes, last)
	for _, day := range plan.Days {
		if last[partners(day.People[0].ID, day.People[1].ID)] != "" {
			t.Fatal("repeated pair")
		}
		for _, p := range day.People {
			if p.ID == 1 && day.Date.Weekday() != time.Saturday || p.ID == 2 && day.Date.Weekday() != time.Sunday {
				t.Fatal("exclusive voter moved")
			}
		}
	}
}

func TestGroupStatsUsesOnlyBoundGroup(t *testing.T) {
	a, telegram := testApp(t)
	seedPoll(t, a, "1", "1")
	ctx := context.Background()
	now := time.Now()
	// A replaced poll with a repeat voter in the same period counts as a
	// second poll, but must not inflate the unique participant count.
	for _, p := range []store.Poll{
		{ID: "second", ChatID: -7, CreatedAt: now},
		{ID: "elsewhere", ChatID: -8, CreatedAt: now},
		{ID: "older", ChatID: -7, CreatedAt: now.AddDate(0, 0, -35)},
	} {
		if err := a.store.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []store.Vote{
		{PollID: "second", UserID: 10, OptionIDs: "0"},
		{PollID: "elsewhere", UserID: 99, OptionIDs: "0"},
		{PollID: "older", UserID: 98, OptionIDs: "1"},
	} {
		if err := a.store.UpsertVote(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.handleMessage(ctx, &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: -7, Type: "supergroup"}, Text: "/stats"}); err != nil {
		t.Fatal(err)
	}
	text := telegram.messages[0]
	if telegram.destinations[0] != "-7" || !strings.Contains(text, "Опросов: 2") || !strings.Contains(text, "день: 2 чел.") || !strings.Contains(text, "воскресенье — 1 из 2") {
		t.Fatal(text)
	}
}

func TestEmptyPreviewKeepsLegacyDuty(t *testing.T) {
	a, _ := testApp(t)
	seedPoll(t, a, "2")
	ctx := context.Background()
	if err := a.store.SaveDuty(ctx, store.DutyAssignment{PollID: "p", UserID: 10, DutyDate: "2026-11-28", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := a.publishTestSchedule(ctx); err != nil {
		t.Fatal(err)
	}
	item, found, err := a.store.DutyByPoll(ctx, "p")
	if err != nil || !found || item.UserID != 10 {
		t.Fatalf("preview removed legacy assignment: %v %v", item, err)
	}
}
