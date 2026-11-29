package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"algobot/internal/store/sqlcgen"
)

func (s *Store) PeriodPolls(ctx context.Context, chatID int64, since, until time.Time) ([]Poll, error) {
	rows, err := s.queries.ListPeriodPolls(ctx, sqlcgen.ListPeriodPollsParams{ChatID: chatID, Since: formatTime(since), Until: formatTime(until)})
	if err != nil {
		return nil, err
	}
	var polls []Poll
	for _, row := range rows {
		p, _, err := onePoll(row, nil)
		if err != nil {
			return nil, err
		}
		polls = append(polls, p)
	}
	return polls, nil
}

func optionalText(value string, err error) (string, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) Snapshot(ctx context.Context, pollID string) (string, error) {
	return optionalText(s.queries.GetSnapshot(ctx, pollID))
}

// FreezeSchedule commits the exact schedule, duty assignment and poll closure together.
func (s *Store) FreezeSchedule(ctx context.Context, pollID, snapshot string, duty *DutyAssignment, now time.Time) error {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.queries.WithTx(tx.Tx)
	if err := q.FreezeSnapshot(ctx, sqlcgen.FreezeSnapshotParams{PollID: pollID, Snapshot: snapshot}); err != nil {
		return err
	}
	if duty == nil {
		err = q.DeleteDutyByPoll(ctx, pollID)
	} else {
		err = q.InsertDuty(ctx, dutyParams(*duty))
	}
	if err != nil {
		return err
	}
	if err := q.ClosePoll(ctx, sqlcgen.ClosePollParams{PollID: pollID, ClosedAt: formatTime(now)}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkPublished(ctx context.Context, pollID string) error {
	return s.queries.MarkPublished(ctx, pollID)
}

func (s *Store) PublishedSnapshots(ctx context.Context, chatID int64, excludePoll string) ([]string, error) {
	return s.queries.PublishedSnapshots(ctx, sqlcgen.PublishedSnapshotsParams{ChatID: chatID, ExcludePoll: excludePoll})
}

func (s *Store) ClaimReminder(ctx context.Context, pollID string) (bool, error) {
	count, err := s.queries.ClaimReminder(ctx, pollID)
	return count == 1, err
}

func (s *Store) ReleaseReminder(ctx context.Context, pollID string) error {
	return s.queries.ReleaseReminder(ctx, pollID)
}

func draftKey(chatID, adminID int64) string { return fmt.Sprintf("sandbox/%d/%d", chatID, adminID) }

func (s *Store) Draft(ctx context.Context, chatID, adminID int64) (string, error) {
	return optionalText(s.queries.GetSetting(ctx, draftKey(chatID, adminID)))
}

func (s *Store) SaveDraft(ctx context.Context, chatID, adminID int64, draft string) error {
	return s.queries.SetSetting(ctx, sqlcgen.SetSettingParams{Key: draftKey(chatID, adminID), Value: draft})
}
