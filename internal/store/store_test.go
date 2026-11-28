package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSavePollKeepsAnotherOpenPoll(t *testing.T) {
	ctx := context.Background()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	if err := db.CreatePoll(ctx, Poll{ID: "open", ChatID: 7, MessageID: 1, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	closedAt := now.Add(-time.Hour)
	if err := db.SavePoll(ctx, Poll{ID: "old", ChatID: 7, MessageID: 9, CreatedAt: closedAt, Closed: true}); err != nil {
		t.Fatal(err)
	}
	open, found, err := db.LatestOpenPoll(ctx, 7)
	if err != nil || !found || open.ID != "open" {
		t.Fatalf("open poll: %+v found=%t err=%v", open, found, err)
	}
	saved, found, err := db.Poll(ctx, "old")
	if err != nil || !found || !saved.Closed || saved.MessageID != 9 {
		t.Fatalf("saved poll: %+v found=%t err=%v", saved, found, err)
	}
	if err := db.SavePoll(ctx, Poll{ID: "old", ChatID: 7, MessageID: 9, CreatedAt: closedAt, Closed: true}); !errors.Is(err, ErrPollExists) {
		t.Fatalf("duplicate save: %v", err)
	}
}

func TestPollVotesAndDutyHistory(t *testing.T) {
	ctx := context.Background()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	if err := db.CreatePoll(ctx, Poll{ID: "poll-1", ChatID: 7, MessageID: 1, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreatePoll(ctx, Poll{ID: "poll-2", ChatID: 7, MessageID: 2, CreatedAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	open, found, err := db.LatestOpenPoll(ctx, 7)
	if err != nil || !found || open.ID != "poll-2" || open.Closed {
		t.Fatalf("open poll: %+v found=%t err=%v", open, found, err)
	}
	first, found, err := db.Poll(ctx, "poll-1")
	if err != nil || !found || !first.Closed {
		t.Fatalf("previous poll was not closed: %+v found=%t err=%v", first, found, err)
	}

	vote := Vote{PollID: "poll-2", UserID: 10, Username: "alice", OptionIDs: "0,2", UpdatedAt: now}
	if err := db.UpsertVote(ctx, vote); err != nil {
		t.Fatal(err)
	}
	vote.OptionIDs = "1"
	vote.Username = "alice2"
	if err := db.UpsertVote(ctx, vote); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertVote(ctx, Vote{PollID: "poll-2", UserID: 11, Username: "bob", OptionIDs: "0", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteVote(ctx, "poll-2", 11); err != nil {
		t.Fatal(err)
	}
	votes, err := db.ListVotes(ctx, "poll-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(votes) != 1 || votes[0].UserID != 10 || votes[0].OptionIDs != "1" || votes[0].Username != "alice2" {
		t.Fatalf("votes: %+v", votes)
	}

	if err := db.SaveDuty(ctx, DutyAssignment{
		DutyDate:  "2026-11-29",
		PollID:    "poll-2",
		UserID:    10,
		Username:  "alice2",
		VoteState: "10=0",
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDuty(ctx, DutyAssignment{
		DutyDate:  "2026-11-29",
		PollID:    "poll-2",
		UserID:    99,
		Username:  "other",
		VoteState: "10=0;99=1",
		CreatedAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	history, err := db.ListDuty(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].UserID != 99 || history[0].PollID != "poll-2" || history[0].VoteState != "10=0;99=1" {
		t.Fatalf("history: %+v", history)
	}
	got, found, err := db.DutyByPoll(ctx, "poll-2")
	if err != nil || !found || got.UserID != 99 || got.VoteState != "10=0;99=1" {
		t.Fatalf("duty: %+v found=%t err=%v", got, found, err)
	}
	if err := db.DeleteDuty(ctx, "poll-2"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.DutyByPoll(ctx, "poll-2"); err != nil || found {
		t.Fatalf("deleted duty: found=%t err=%v", found, err)
	}
	if err := db.RememberVoter(ctx, KnownVoter{ChatID: 7, UserID: 11, Username: "bob", LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.RememberVoter(ctx, KnownVoter{ChatID: 7, UserID: 10, Username: "", LastSeen: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := db.RememberVoter(ctx, KnownVoter{ChatID: 7, UserID: 10, Username: "alice2", LastSeen: now.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	voters, err := db.ListKnownVoters(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(voters) != 2 || voters[0].UserID != 10 || voters[0].Username != "alice2" || voters[1].UserID != 11 {
		t.Fatalf("voters: %+v", voters)
	}
	if err := db.ForgetVoter(ctx, 7, 11); err != nil {
		t.Fatal(err)
	}
	voters, err = db.ListKnownVoters(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(voters) != 1 || voters[0].UserID != 10 {
		t.Fatalf("voters after forget: %+v", voters)
	}
	if !voters[0].FirstSeen.Equal(now.Add(time.Minute)) || !voters[0].LastSeen.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("voter times: first=%s last=%s", voters[0].FirstSeen, voters[0].LastSeen)
	}

	if err := db.ClosePoll(ctx, "poll-2", now); err != nil {
		t.Fatal(err)
	}
	closed, found, err := db.Poll(ctx, "poll-2")
	if err != nil || !found || !closed.Closed {
		t.Fatalf("closed poll: %+v found=%t err=%v", closed, found, err)
	}
}
