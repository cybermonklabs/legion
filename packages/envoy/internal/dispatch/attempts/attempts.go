// Package attempts writes each attempt to deliver a post, its row in the queue that the outbox sends from, and the
// notice that a copy kept for a role ran out. No other package writes comment_deliveries, delivery_intents or
// kept_delivery_expiries; TestOnlyAttemptsWritesItsTables names the two passes of store that may.
//
// The callers decide who gets a post, when it goes and in which order. This package knows what a write of an attempt
// has to hold true, and in which order it takes its locks:
//
//  1. the issue or document of the post
//  2. the post
//  3. the attempt, and where a write takes several, in the order of post, target and number
//  4. the attempt's row in the queue, and the notice of its kept copy
//  5. the right to send (duty_holds)
//
// The caller takes the first two before it calls this package, and the last one right before its commit. Each write
// of a row in the queue locks the row's attempt first, in a statement of its own, so that the write reads what the
// holder before it left. That holds for an attempt that ended too. A row whose attempt is gone is written without a lock.
package attempts

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Columns is the select list of an attempt, in the order in which Scan reads it.
const Columns = `comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, ` +
	`resolve_error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, withdrawn_at, urgency, ` +
	`connected_only is not null, command_outcome, queues_unknown_session`

// ColumnsOf is Columns over the attempt that a statement names row, for a statement whose other tables share a column
// name with it.
func ColumnsOf(row string) string {
	return row + `.comment_id::text, ` + row + `.target, ` + row + `.attempt, ` + row + `.delivery, ` + row + `.session_id, ` +
		row + `.envelope_id, ` + row + `.duplicate, ` + row + `.state, ` + row + `.error, ` + row + `.resolve_error, ` +
		row + `.reply_id::text, ` + row + `.created_at, ` + row + `.requested_by, ` + row + `.accepted_at, ` +
		row + `.accepted_as, ` + row + `.withdrawn_at, ` + row + `.urgency, ` + row + `.connected_only is not null, ` +
		row + `.command_outcome, ` + row + `.queues_unknown_session`
}

// Scan reads an attempt that a statement selected by Columns, and after it the columns that extra points at.
func Scan(row pgx.Row, extra ...any) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	fields := []any{
		&attempt.CommentID, &attempt.Target, &attempt.Attempt, &attempt.Delivery, &attempt.SessionID,
		&attempt.EnvelopeID, &attempt.Duplicate, &attempt.State, &attempt.Error, &attempt.ResolveError,
		&attempt.ReplyID, &attempt.CreatedAt, &attempt.RequestedBy, &attempt.AcceptedAt, &attempt.AcceptedAs,
		&attempt.WithdrawnAt, &attempt.Urgency, &attempt.ConnectedOnly, &attempt.CommandOutcome,
		&attempt.QueuesUnknownSession,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	return attempt, nil
}

// Key names one attempt: the post, whom it goes to, and the number of the attempt.
type Key struct {
	PostID string
	Target string
	Number int
}

// KeyOf is the attempt that intent, a row in the queue, sends.
func KeyOf(intent model.DeliveryIntent) Key {
	return Key{PostID: intent.PostID, Target: intent.Target, Number: intent.Attempt}
}

// Hold is the right to send: the row of duty_holds called Name, while Holder holds it.
type Hold struct {
	Name   string
	Holder uuid.UUID
}

const lockSQL = `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`

// Lock locks the attempt until tx ends. It answers no error where the attempt is gone.
func Lock(ctx context.Context, tx pgx.Tx, attempt Key) error {
	return store.ExecLockWait(ctx, tx, lockSQL, attempt.PostID, attempt.Target, attempt.Number)
}

func lockAllTo(ctx context.Context, tx pgx.Tx, postID, target string) error {
	return store.ExecLockWait(ctx, tx, `
		select 1 from comment_deliveries where comment_id = $1 and target = $2
		order by comment_id, target, attempt for update`, postID, target)
}

func lockAll(ctx context.Context, tx pgx.Tx, attempts []Key) error {
	posts, targets, numbers := columnsOf(attempts)
	return store.ExecLockWait(ctx, tx, `
		select 1 from comment_deliveries d
		join unnest($1::uuid[], $2::text[], $3::int[]) as wanted(post, target, number)
		  on d.comment_id = wanted.post and d.target = wanted.target and d.attempt = wanted.number
		order by d.comment_id, d.target, d.attempt for update of d`, posts, targets, numbers)
}

func columnsOf(attempts []Key) (posts, targets []string, numbers []int) {
	for _, attempt := range attempts {
		posts, targets, numbers = append(posts, attempt.PostID), append(targets, attempt.Target), append(numbers, attempt.Number)
	}
	return posts, targets, numbers
}

// writeLocked sends sql behind the lock of intent's attempt, in one trip.
func writeLocked(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, sql string, args ...any) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueLock(b, KeyOf(intent))
		b.Queue("", sql, args...)
		return nil
	})
}

// readLocked is writeLocked for a statement that answers at most one row. It answers pgx.ErrNoRows for none.
func readLocked(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, scan func(pgx.Row) error, sql string, args ...any) error {
	none := false
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueLock(b, KeyOf(intent))
		b.Queue("", sql, args...).QueryRow(func(row pgx.Row) error {
			err := scan(row)
			if none = errors.Is(err, pgx.ErrNoRows); none {
				return nil
			}
			return err
		})
		return nil
	}); err != nil {
		return err
	}
	if none {
		return pgx.ErrNoRows
	}
	return nil
}

func queueLock(b *store.WriteBatch, attempt Key) {
	b.QueueLockWait("lock the attempt", lockSQL, attempt.PostID, attempt.Target, attempt.Number)
}
