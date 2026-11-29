-- name: GetSetting :one
SELECT value
FROM settings
WHERE key = sqlc.arg(key)
LIMIT 1;

-- name: SetSetting :exec
INSERT INTO settings (key, value)
VALUES (sqlc.arg(key), sqlc.arg(value))
ON CONFLICT (key) DO UPDATE SET value = excluded.value;

-- name: CloseOpenPolls :exec
UPDATE polls
SET closed_at = sqlc.arg(closed_at)
WHERE chat_id = sqlc.arg(chat_id) AND closed_at = '';

-- name: InsertPoll :exec
INSERT INTO polls (poll_id, chat_id, message_id, created_at, closed_at)
VALUES (sqlc.arg(poll_id), sqlc.arg(chat_id), sqlc.arg(message_id), sqlc.arg(created_at), '');

-- name: GetPoll :one
SELECT poll_id, chat_id, message_id, created_at, closed_at
FROM polls
WHERE poll_id = sqlc.arg(poll_id)
LIMIT 1;

-- name: GetLatestOpenPoll :one
SELECT poll_id, chat_id, message_id, created_at, closed_at
FROM polls
WHERE chat_id = sqlc.arg(chat_id) AND closed_at = ''
ORDER BY created_at DESC, poll_id DESC
LIMIT 1;

-- name: GetLatestPoll :one
SELECT poll_id, chat_id, message_id, created_at, closed_at
FROM polls
WHERE chat_id = sqlc.arg(chat_id)
ORDER BY created_at DESC, poll_id DESC
LIMIT 1;

-- name: ClosePoll :exec
UPDATE polls
SET closed_at = sqlc.arg(closed_at)
WHERE poll_id = sqlc.arg(poll_id) AND closed_at = '';

-- name: UpsertVote :exec
INSERT INTO poll_votes (poll_id, user_id, username, option_ids, updated_at)
VALUES (sqlc.arg(poll_id), sqlc.arg(user_id), sqlc.arg(username), sqlc.arg(option_ids), sqlc.arg(updated_at))
ON CONFLICT (poll_id, user_id) DO UPDATE SET
    username = excluded.username,
    option_ids = excluded.option_ids,
    updated_at = excluded.updated_at;

-- name: DeleteVote :exec
DELETE FROM poll_votes
WHERE poll_id = sqlc.arg(poll_id) AND user_id = sqlc.arg(user_id);

-- name: ListVotesByPoll :many
SELECT poll_id, user_id, username, option_ids, updated_at
FROM poll_votes
WHERE poll_id = sqlc.arg(poll_id)
ORDER BY user_id ASC;

-- name: UpsertKnownVoter :exec
INSERT INTO known_voters (chat_id, user_id, username, first_seen_at, last_seen_at)
VALUES (sqlc.arg(chat_id), sqlc.arg(user_id), sqlc.arg(username), sqlc.arg(first_seen_at), sqlc.arg(last_seen_at))
ON CONFLICT (chat_id, user_id) DO UPDATE SET
    username = CASE WHEN excluded.username != '' THEN excluded.username ELSE known_voters.username END,
    last_seen_at = excluded.last_seen_at;

-- name: DeleteKnownVoter :exec
DELETE FROM known_voters
WHERE chat_id = sqlc.arg(chat_id) AND user_id = sqlc.arg(user_id);

-- name: ListKnownVoters :many
SELECT chat_id, user_id, username, first_seen_at, last_seen_at
FROM known_voters
WHERE chat_id = sqlc.arg(chat_id)
ORDER BY user_id ASC;

-- name: ListDutyHistory :many
SELECT id, duty_date, poll_id, user_id, username, vote_state, created_at
FROM duty_history
ORDER BY duty_date ASC, id ASC;

-- name: GetDutyByPoll :one
SELECT id, duty_date, poll_id, user_id, username, vote_state, created_at
FROM duty_history
WHERE poll_id = sqlc.arg(poll_id)
LIMIT 1;

-- name: InsertDuty :exec
INSERT INTO duty_history (duty_date, poll_id, user_id, username, vote_state, created_at)
VALUES (sqlc.arg(duty_date), sqlc.arg(poll_id), sqlc.arg(user_id), sqlc.arg(username), sqlc.arg(vote_state), sqlc.arg(created_at))
ON CONFLICT (poll_id) DO UPDATE SET
    duty_date = excluded.duty_date,
    user_id = excluded.user_id,
    username = excluded.username,
    vote_state = excluded.vote_state,
    created_at = excluded.created_at;

-- name: DeleteDutyByPoll :exec
DELETE FROM duty_history
WHERE poll_id = sqlc.arg(poll_id);

-- name: ListPeriodPolls :many
SELECT * FROM polls
WHERE chat_id = sqlc.arg(chat_id) AND created_at >= sqlc.arg(since) AND created_at < sqlc.arg(until)
ORDER BY created_at, poll_id;

-- name: GetSnapshot :one
SELECT snapshot FROM schedules WHERE poll_id = ?;

-- name: FreezeSnapshot :exec
INSERT INTO schedules (poll_id, snapshot) VALUES (?, ?);

-- name: MarkPublished :exec
UPDATE schedules SET published = 1 WHERE poll_id = ?;

-- name: PublishedSnapshots :many
SELECT s.snapshot FROM schedules s JOIN polls p USING (poll_id)
WHERE p.chat_id = sqlc.arg(chat_id) AND s.published = 1 AND p.poll_id != sqlc.arg(exclude_poll)
ORDER BY p.created_at, p.poll_id;

-- name: ClaimReminder :execrows
INSERT OR IGNORE INTO poll_reminders (poll_id)
SELECT p.poll_id FROM polls p WHERE p.poll_id = sqlc.arg(poll_id) AND p.closed_at = '';

-- name: ReleaseReminder :exec
DELETE FROM poll_reminders WHERE poll_id = ?;
