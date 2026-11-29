package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"

	"algobot/internal/store/sqlcgen"
)

// timeLayout is fixed-width so lexicographic order matches chronological order.
const timeLayout = "2006-01-02T15:04:05.000000000Z"

type Store struct {
	db      *sqlx.DB
	queries *sqlcgen.Queries
}

//go:embed schema.sql
var schema string

func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("sqlite path is empty")
	}
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}
	db, err := sqlx.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys = ON; PRAGMA journal_mode = WAL;`); err != nil {
		return nil, closeAfterFailure(db, fmt.Errorf("configure database: %w", err))
	}
	if err := migrate(context.Background(), db); err != nil {
		return nil, closeAfterFailure(db, err)
	}
	return &Store{db: db, queries: sqlcgen.New(db)}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func closeAfterFailure(db *sqlx.DB, cause error) error {
	if err := db.Close(); err != nil {
		return errors.Join(cause, fmt.Errorf("close database: %w", err))
	}
	return cause
}

func migrate(ctx context.Context, db *sqlx.DB) error {
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return ensureDutyColumns(ctx, db)
}

// ensureDutyColumns upgrades a duty_history table created before poll_id or vote_state existed.
func ensureDutyColumns(ctx context.Context, db *sqlx.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(duty_history)`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	hasPoll := false
	hasVoteState := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			return err
		}
		switch name {
		case "poll_id":
			hasPoll = true
		case "vote_state":
			hasVoteState = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !hasPoll {
		if _, err := db.ExecContext(ctx, `ALTER TABLE duty_history ADD COLUMN poll_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add duty_history.poll_id: %w", err)
		}
		if _, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS duty_history_poll_id_idx ON duty_history(poll_id)`); err != nil {
			return fmt.Errorf("index duty_history.poll_id: %w", err)
		}
	}
	if !hasVoteState {
		if _, err := db.ExecContext(ctx, `ALTER TABLE duty_history ADD COLUMN vote_state TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add duty_history.vote_state: %w", err)
		}
	}
	return nil
}

func (s *Store) ChatID(ctx context.Context) (int64, error) {
	raw, err := s.queries.GetSetting(ctx, "chat_id")
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var id int64
	_, err = fmt.Sscan(raw, &id)
	return id, err
}

func (s *Store) SetChatID(ctx context.Context, id int64) error {
	return s.queries.SetSetting(ctx, sqlcgen.SetSettingParams{Key: "chat_id", Value: fmt.Sprint(id)})
}

type Poll struct {
	ID        string
	ChatID    int64
	MessageID int64
	CreatedAt time.Time
	Closed    bool
}

type Vote struct {
	PollID    string
	UserID    int64
	Username  string
	OptionIDs string
	UpdatedAt time.Time
}

type KnownVoter struct {
	ChatID    int64
	UserID    int64
	Username  string
	FirstSeen time.Time
	LastSeen  time.Time
}

type DutyAssignment struct {
	ID        int64
	DutyDate  string
	PollID    string
	UserID    int64
	Username  string
	VoteState string
	CreatedAt time.Time
}

var ErrPollExists = errors.New("poll already exists")

func (s *Store) SavePoll(ctx context.Context, poll Poll) error {
	_, found, err := s.Poll(ctx, poll.ID)
	if err != nil {
		return err
	}
	if found {
		return ErrPollExists
	}
	if !poll.Closed {
		return s.CreatePoll(ctx, poll)
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.queries.WithTx(tx.Tx)
	created := formatTime(poll.CreatedAt)
	if err := q.InsertPoll(ctx, sqlcgen.InsertPollParams{
		PollID:    poll.ID,
		ChatID:    poll.ChatID,
		MessageID: poll.MessageID,
		CreatedAt: created,
	}); err != nil {
		return err
	}
	if err := q.ClosePoll(ctx, sqlcgen.ClosePollParams{ClosedAt: created, PollID: poll.ID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreatePoll(ctx context.Context, poll Poll) error {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.queries.WithTx(tx.Tx)
	created := formatTime(poll.CreatedAt)
	if err := q.CloseOpenPolls(ctx, sqlcgen.CloseOpenPollsParams{ClosedAt: created, ChatID: poll.ChatID}); err != nil {
		return err
	}
	if err := q.InsertPoll(ctx, sqlcgen.InsertPollParams{
		PollID:    poll.ID,
		ChatID:    poll.ChatID,
		MessageID: poll.MessageID,
		CreatedAt: created,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Poll(ctx context.Context, pollID string) (Poll, bool, error) {
	row, err := s.queries.GetPoll(ctx, pollID)
	return onePoll(row, err)
}

func (s *Store) LatestOpenPoll(ctx context.Context, chatID int64) (Poll, bool, error) {
	row, err := s.queries.GetLatestOpenPoll(ctx, chatID)
	return onePoll(row, err)
}

func (s *Store) LatestPoll(ctx context.Context, chatID int64) (Poll, bool, error) {
	row, err := s.queries.GetLatestPoll(ctx, chatID)
	return onePoll(row, err)
}

func (s *Store) ClosePoll(ctx context.Context, pollID string, closedAt time.Time) error {
	return s.queries.ClosePoll(ctx, sqlcgen.ClosePollParams{ClosedAt: formatTime(closedAt), PollID: pollID})
}

func (s *Store) UpsertVote(ctx context.Context, vote Vote) error {
	return s.queries.UpsertVote(ctx, sqlcgen.UpsertVoteParams{
		PollID:    vote.PollID,
		UserID:    vote.UserID,
		Username:  vote.Username,
		OptionIDs: vote.OptionIDs,
		UpdatedAt: formatTime(vote.UpdatedAt),
	})
}

func (s *Store) DeleteVote(ctx context.Context, pollID string, userID int64) error {
	return s.queries.DeleteVote(ctx, sqlcgen.DeleteVoteParams{PollID: pollID, UserID: userID})
}

func (s *Store) ListVotes(ctx context.Context, pollID string) ([]Vote, error) {
	rows, err := s.queries.ListVotesByPoll(ctx, pollID)
	if err != nil {
		return nil, err
	}
	votes := make([]Vote, 0, len(rows))
	for _, row := range rows {
		updated, err := parseTime(row.UpdatedAt)
		if err != nil {
			return nil, err
		}
		votes = append(votes, Vote{
			PollID:    row.PollID,
			UserID:    row.UserID,
			Username:  row.Username,
			OptionIDs: row.OptionIDs,
			UpdatedAt: updated,
		})
	}
	return votes, nil
}

func (s *Store) RememberVoter(ctx context.Context, voter KnownVoter) error {
	seen := formatTime(voter.LastSeen)
	return s.queries.UpsertKnownVoter(ctx, sqlcgen.UpsertKnownVoterParams{
		ChatID:      voter.ChatID,
		UserID:      voter.UserID,
		Username:    voter.Username,
		FirstSeenAt: seen,
		LastSeenAt:  seen,
	})
}

func (s *Store) ForgetVoter(ctx context.Context, chatID, userID int64) error {
	return s.queries.DeleteKnownVoter(ctx, sqlcgen.DeleteKnownVoterParams{ChatID: chatID, UserID: userID})
}

func (s *Store) ListKnownVoters(ctx context.Context, chatID int64) ([]KnownVoter, error) {
	rows, err := s.queries.ListKnownVoters(ctx, chatID)
	if err != nil {
		return nil, err
	}
	voters := make([]KnownVoter, 0, len(rows))
	for _, row := range rows {
		first, err := parseTime(row.FirstSeenAt)
		if err != nil {
			return nil, err
		}
		last, err := parseTime(row.LastSeenAt)
		if err != nil {
			return nil, err
		}
		voters = append(voters, KnownVoter{
			ChatID:    row.ChatID,
			UserID:    row.UserID,
			Username:  row.Username,
			FirstSeen: first,
			LastSeen:  last,
		})
	}
	return voters, nil
}

func (s *Store) ListDuty(ctx context.Context) ([]DutyAssignment, error) {
	rows, err := s.queries.ListDutyHistory(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]DutyAssignment, 0, len(rows))
	for _, row := range rows {
		item, err := dutyFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Store) DutyByPoll(ctx context.Context, pollID string) (DutyAssignment, bool, error) {
	row, err := s.queries.GetDutyByPoll(ctx, pollID)
	if errors.Is(err, sql.ErrNoRows) {
		return DutyAssignment{}, false, nil
	}
	if err != nil {
		return DutyAssignment{}, false, err
	}
	item, err := dutyFromRow(row)
	if err != nil {
		return DutyAssignment{}, false, err
	}
	return item, true, nil
}

func (s *Store) SaveDuty(ctx context.Context, item DutyAssignment) error {
	return s.queries.InsertDuty(ctx, dutyParams(item))
}

func dutyParams(item DutyAssignment) sqlcgen.InsertDutyParams {
	return sqlcgen.InsertDutyParams{
		DutyDate:  item.DutyDate,
		PollID:    item.PollID,
		UserID:    item.UserID,
		Username:  item.Username,
		VoteState: item.VoteState,
		CreatedAt: formatTime(item.CreatedAt),
	}
}

func (s *Store) DeleteDuty(ctx context.Context, pollID string) error {
	return s.queries.DeleteDutyByPoll(ctx, pollID)
}

func onePoll(row sqlcgen.Poll, err error) (Poll, bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return Poll{}, false, nil
	}
	if err != nil {
		return Poll{}, false, err
	}
	created, err := parseTime(row.CreatedAt)
	if err != nil {
		return Poll{}, false, err
	}
	return Poll{
		ID:        row.PollID,
		ChatID:    row.ChatID,
		MessageID: row.MessageID,
		CreatedAt: created,
		Closed:    row.ClosedAt != "",
	}, true, nil
}

func dutyFromRow(row sqlcgen.DutyHistory) (DutyAssignment, error) {
	created, err := parseTime(row.CreatedAt)
	if err != nil {
		return DutyAssignment{}, err
	}
	return DutyAssignment{
		ID:        row.ID,
		DutyDate:  row.DutyDate,
		PollID:    row.PollID,
		UserID:    row.UserID,
		Username:  row.Username,
		VoteState: row.VoteState,
		CreatedAt: created,
	}, nil
}

func formatTime(value time.Time) string {
	return value.UTC().Format(timeLayout)
}

func parseTime(value string) (time.Time, error) {
	parsed, err := time.Parse(timeLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse time %q: %w", value, err)
	}
	return parsed, nil
}
