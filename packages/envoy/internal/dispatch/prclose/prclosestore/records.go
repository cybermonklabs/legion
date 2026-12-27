package prclosestore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestClosedEventType is the event of a close Dispatch made.
const PullRequestClosedEventType = "issue.pull_request_closed"

// IssuePullRequestClosedEventPayload is that event's payload.
type IssuePullRequestClosedEventPayload struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	URL        string    `json:"url"`
	Rule       string    `json:"rule"`
	Status     string    `json:"status"`
	Since      time.Time `json:"since"`
	CommentID  int64     `json:"comment_id"`
	CommentURL string    `json:"comment_url"`
}

// Attempt is what the database holds of a close, ID 0 where none is recorded.
type Attempt struct {
	ID          int64
	AttemptedAt time.Time
	CommentID   *int64
	CommentedAt *time.Time
	Status      string
	CloseSent   bool
}

// AttemptStart is the state an attempt is recorded in.
type AttemptStart string

const (
	// StartReady is an attempt the pass goes on with.
	StartReady AttemptStart = ""
	// StartRefused is an attempt a later pass takes up again.
	StartRefused AttemptStart = "refused"
	// StartDropped is an attempt no pass takes up again.
	StartDropped AttemptStart = "dropped"
)

func (s *Store) insertAttempt(ctx context.Context, row *Candidate, start AttemptStart) error {
	err := s.pool.QueryRow(ctx, `
		insert into pull_request_closes (repo, number, issue_key, rule, entry_event, idle_since, entered_at, status, refused_at, dropped_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, case when $9 = 'refused' then now() end, case when $9 = 'dropped' then now() end)
		on conflict (repo, number, issue_key, rule, entry_event, idle_since) do nothing
		returning id, attempted_at`,
		row.Repo, row.Number, row.Issue, row.Rule, row.EntryEvent, row.IdleSince, row.EnteredAt, row.Status, string(start),
	).Scan(&row.Attempt.ID, &row.Attempt.AttemptedAt)
	if err == nil {
		row.Attempt.Status = row.Status
	}
	return err
}

// RecordUnwritable records an attempt GitHub cannot take now, once.
func (s *Store) RecordUnwritable(ctx context.Context, row *Candidate, start AttemptStart) error {
	err := s.insertAttempt(ctx, row, start)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// RecordAttempt records an attempt, or reads the one recorded before into row. eligible is false for a
// finished one.
func (s *Store) RecordAttempt(ctx context.Context, row *Candidate) (eligible, inserted bool, err error) {
	err = s.insertAttempt(ctx, row, StartReady)
	if err == nil {
		return true, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, false, err
	}
	var finished bool
	err = s.pool.QueryRow(ctx, `
		select id, status, entered_at, attempted_at, comment_id, commented_at, closed_at is not null or dropped_at is not null
		from pull_request_closes where repo = $1 and number = $2 and issue_key = $3 and rule = $4
			and entry_event is not distinct from $5 and idle_since is not distinct from $6`,
		row.Repo, row.Number, row.Issue, row.Rule, row.EntryEvent, row.IdleSince,
	).Scan(&row.Attempt.ID, &row.Attempt.Status, &row.EnteredAt, &row.Attempt.AttemptedAt, &row.Attempt.CommentID, &row.Attempt.CommentedAt, &finished)
	return err == nil && !finished, false, err
}

// AbandonAttempt drops a commented attempt and forgets one with no comment.
func (s *Store) AbandonAttempt(ctx context.Context, row Candidate) error {
	if row.Attempt.ID == 0 {
		return nil
	}
	if row.Attempt.CommentID != nil {
		return s.DropAttempt(ctx, row.Attempt.ID)
	}
	_, err := s.pool.Exec(ctx, `delete from pull_request_closes where id = $1 and comment_id is null and closed_at is null`, row.Attempt.ID)
	return err
}

// DropAttempt ends an attempt that closed nothing.
func (s *Store) DropAttempt(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `
		update pull_request_closes set dropped_at = now() where id = $1 and closed_at is null and dropped_at is null`, id)
	return err
}

// MarkCloseSent records that the close goes to GitHub next, for the status row holds.
func (s *Store) MarkCloseSent(ctx context.Context, row *Candidate) error {
	_, err := s.pool.Exec(ctx, `update pull_request_closes set close_sent_at = now(), status = $2 where id = $1`, row.Attempt.ID, row.Status)
	if err == nil {
		row.Attempt.Status = row.Status
	}
	return err
}

// ClearCloseSent takes that record back.
func (s *Store) ClearCloseSent(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `update pull_request_closes set close_sent_at = null where id = $1`, id)
	return err
}

// MarkRefused puts an attempt behind the others, and takes its sent close back where GitHub refused
// it.
func (s *Store) MarkRefused(ctx context.Context, id int64, closeRefused bool) error {
	_, err := s.pool.Exec(ctx, `
		update pull_request_closes set refused_at = now(), close_sent_at = case when $2 then null else close_sent_at end
		where id = $1`, id, closeRefused)
	return err
}

// RecordComment records the close comment in the database and in row.
func (s *Store) RecordComment(ctx context.Context, row *Candidate, id int64, createdAt time.Time) error {
	_, err := s.pool.Exec(ctx, `update pull_request_closes set comment_id = $2, commented_at = $3 where id = $1`,
		row.Attempt.ID, id, createdAt)
	if err != nil {
		return fmt.Errorf("record the close comment: %w", err)
	}
	row.Attempt.CommentID, row.Attempt.CommentedAt = &id, &createdAt
	return nil
}

// RecordClose finishes an attempt and publishes its event. It answers false for an attempt already
// finished.
func (s *Store) RecordClose(ctx context.Context, row Candidate, commentURL string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(row.Issue)); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update pull_request_closes set closed_at = now() where id = $1 and closed_at is null and dropped_at is null`, row.Attempt.ID)
	if err != nil {
		return false, fmt.Errorf("record the close: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	event, err := s.broker.Append(ctx, tx, model.Event{
		IssueKey: &row.Issue, Type: PullRequestClosedEventType,
		Actor: model.Actor{Kind: "system", ID: "pull-request-close"},
		Payload: IssuePullRequestClosedEventPayload{
			Repo: row.Repo, Number: row.Number, URL: row.URL, Rule: row.Rule, Status: row.Attempt.Status, Since: row.EnteredAt.UTC(),
			CommentID: *row.Attempt.CommentID, CommentURL: commentURL,
		},
	})
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.broker.Publish(event)
	return true, nil
}
