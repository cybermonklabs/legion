// Package attempts writes each attempt to deliver a post. An attempt is one row of comment_deliveries: what its
// addressee did with the post, its place in the queue that the outbox sends from, and the copies kept for a role whose
// wait ended. No other package writes that row; TestOnlyAttemptsWritesItsTables names the passes that may.
//
// The callers decide who gets a post, when it goes and in which order. This package knows what a write of an attempt
// has to hold true, and in which order it takes its locks:
//
//  1. the issue or document of the post
//  2. the post
//  3. the attempt, and where a write takes several, in the order of post, target and number
//  4. the right to send (duty_holds)
//
// The caller takes the first two before it calls this package, and the last one right before its commit. Each write
// locks its attempts first, in a statement of its own, so that it reads what the holder before it left. Only Renew locks
// by its own update. A write of several attempts locks them all and then writes those of one post in one statement, and
// those of several posts each in its own: at the commit an attempt's write also writes its issue's row of
// comment_watermarks, and one statement over two issues can wait in a circle with another.
//
// The columns whose names start with send_ are the queue's. An attempt is in the queue once send_key is set, and waits
// there until send_ended_at is. The sending and the attempt end apart: a session can answer before the relay has
// stored what the listener said.
package attempts

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Columns is the select list of an attempt, in the order in which Scan reads it. inboxsql.CommentMentionColumns and the scope
// arm of conversationkit's scopedCommentSideTablesQuery stand in one union with it, so they list the same columns.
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

// KeyOf is the attempt that intent sends.
func KeyOf(intent model.DeliveryIntent) Key {
	return Key{PostID: intent.PostID, Target: intent.Target, Number: intent.Attempt}
}

// Wait is the attempt in one text, for the requests that wait for the end of its sending and for the log. The function
// delivery_attempt_wait_key of the database gives the same.
func (k Key) Wait() string {
	return k.PostID + ":" + strconv.Itoa(k.Number) + ":" + hash(k.Target)
}

// Notice is what model.DeliverySettledChannel says of the attempt that wait names. Every login of the database can listen
// there, so it is a hash, which names neither the post nor how often it was sent.
func Notice(wait string) string {
	return hash(wait)
}

func hash(text string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(text)))
}

// Hold is the right to send: the row of duty_holds called Name, while Holder holds it.
type Hold struct {
	Name   string
	Holder uuid.UUID
}

const lockSQL = `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`

// Lock locks the attempt until tx ends. It answers no error where the attempt is gone. In the opening of a write that
// takes its turn it only tries (store.LockRows), so that the write holds no issue while it waits.
func Lock(ctx context.Context, tx pgx.Tx, attempt Key) error {
	_, err := store.LockRows(ctx, tx, lockSQL, attempt.PostID, attempt.Target, attempt.Number)
	return err
}

// LockRole locks each attempt to deliver the post to the role, in the order of their numbers, as Lock does.
func LockRole(ctx context.Context, tx pgx.Tx, postID, role string) error {
	_, err := store.LockRows(ctx, tx, `
		select 1 from comment_deliveries where comment_id = $1 and target = 'role:' || $2
		order by attempt for update`, postID, role)
	return err
}

func lockAll(ctx context.Context, tx pgx.Tx, attempts []Key) error {
	posts, targets, numbers := columnsOf(attempts)
	_, err := store.LockRows(ctx, tx, `
		select 1 from comment_deliveries d
		join unnest($1::uuid[], $2::text[], $3::int[]) as wanted(post, target, number)
		  on d.comment_id = wanted.post and d.target = wanted.target and d.attempt = wanted.number
		order by d.comment_id, d.target, d.attempt for update of d`, posts, targets, numbers)
	return err
}

func columnsOf(attempts []Key) (posts, targets []string, numbers []int) {
	for _, attempt := range attempts {
		posts, targets, numbers = append(posts, attempt.PostID), append(targets, attempt.Target), append(numbers, attempt.Number)
	}
	return posts, targets, numbers
}

// write sends sql, whose first three arguments are attempt, behind the lock of attempt, in one trip. The lock waits for
// as long as its holder needs, where a write by itself would give up after the connection's limit.
func write(ctx context.Context, tx pgx.Tx, attempt Key, sql string, args ...any) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueWrite(b, attempt, "", sql, args...)
		return nil
	})
}

// writeRow is write for a statement that answers at most one row. It answers pgx.ErrNoRows for none.
func writeRow(ctx context.Context, tx pgx.Tx, attempt Key, scan func(pgx.Row) error, sql string, args ...any) error {
	none := false
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueWrite(b, attempt, "", sql, args...).QueryRow(func(row pgx.Row) error {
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

// writeAttempt is writeRow for a statement that returns Columns, and after them the columns that extra points at.
func writeAttempt(ctx context.Context, tx pgx.Tx, attempt Key, extra []any, sql string, args ...any) (written model.CommentDelivery, err error) {
	err = writeRow(ctx, tx, attempt, func(row pgx.Row) (err error) {
		written, err = Scan(row, extra...)
		return err
	}, sql, args...)
	return written, err
}

func queueWrite(b *store.WriteBatch, attempt Key, what, sql string, args ...any) store.Queued {
	b.QueueLockWait("lock the attempt", lockSQL, attempt.PostID, attempt.Target, attempt.Number)
	return b.Queue(what, sql, append([]any{attempt.PostID, attempt.Target, attempt.Number}, args...)...)
}
