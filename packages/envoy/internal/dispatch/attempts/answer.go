package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Accept stores that the session took the post of the attempt as. It answers pgx.ErrNoRows, and stores nothing, where
// the attempt is gone, or where the session received the post more than a minute ago, at receivedAt. That is nil for a
// session that says nothing of it.
func Accept(ctx context.Context, tx pgx.Tx, attempt Key, sessionID, as string, receivedAt *time.Time) (model.CommentDelivery, error) {
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries set accepted_at = now(), accepted_as = $4, session_id = $5
		where `+thisAttempt+`
		  and ($6::timestamptz is null or $6::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+Columns, as, sessionID, receivedAt)
}

// LockReceipt locks and answers the attempt number of the post that a write receipt of session is for: the one that it
// took, else the one that goes to it, else the first by target. It answers pgx.ErrNoRows where the post has none.
func LockReceipt(ctx context.Context, tx pgx.Tx, postID string, number int, session string) (model.CommentDelivery, error) {
	return Scan(tx.QueryRow(ctx, `
		select `+Columns+`
		from comment_deliveries
		where comment_id = $1 and attempt = $2
		order by accepted_at is not null and session_id = $3 desc, target = 'session:' || $3::text desc, target
		limit 1
		for update`, postID, number, session))
}

// StepReceipt moves the write receipt of an attempt that session took to proposed (model.WriteReceiptStepSQL). It answers
// pgx.ErrNoRows, and stores nothing, where session did not take the attempt, or where from names another receipt than
// the one it has.
func StepReceipt(ctx context.Context, tx pgx.Tx, attempt Key, session, proposed string, from *string) (model.CommentDelivery, error) {
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries set `+model.WriteReceiptStepSQL("$5::text")+`
		where `+thisAttempt+` and accepted_at is not null and session_id = $4
		  and ($6::text is null or write_receipt = $6::text)
		returning `+Columns, session, proposed, from)
}

// Withdraw stores on each of attempts that a Stop of its session had the session drop the post.
func Withdraw(ctx context.Context, tx pgx.Tx, attempts []Key) error {
	if err := lockAll(ctx, tx, attempts); err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, attempt := range attempts {
			b.Queue("withdraw the attempt", `
				update comment_deliveries set withdrawn_at = now() where `+thisAttempt+` and withdrawn_at is null`,
				attempt.PostID, attempt.Target, attempt.Number,
			).Exec(func(tag pgconn.CommandTag) error {
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("attempt %d of post %s to %s is gone or withdrawn already", attempt.Number, attempt.PostID, attempt.Target)
				}
				return nil
			})
		}
		return nil
	})
}

// PinKeptCopy has an attempt that waits on a role's lane name session, which answered it. pinned is false, and nothing
// is stored, where the attempt names a session already or waits no more.
func PinKeptCopy(ctx context.Context, tx pgx.Tx, attempt Key, session string) (pinned model.CommentDelivery, ok bool, err error) {
	pinned, err = writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries set session_id = $4
		where `+thisAttempt+` and session_id is null and state = 'queued'
		returning `+Columns, session)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{}, false, nil
	}
	return pinned, err == nil, err
}

// AnswerError fails the attempt with what author answered instead of taking the post. An empty session names nobody.
func AnswerError(ctx context.Context, tx pgx.Tx, attempt Key, author model.Actor, session, message string) (model.CommentDelivery, error) {
	encoded, err := json.Marshal(author)
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries
		set state = 'failed', error = $4, error_author = $5, session_id = nullif($6, '')
		where `+thisAttempt+`
		returning `+Columns, message, encoded, session)
}

// Answer stores that the reply replyID answered the attempt, which session has. An empty session names nobody.
// receipted is whether the caller stores the receipt of this answer, which the relay then leaves out.
func Answer(ctx context.Context, tx pgx.Tx, attempt Key, replyID, session string, receipted bool) error {
	return write(ctx, tx, attempt, `
		update comment_deliveries
		set reply_id = $4, state = 'sent', error = null, session_id = nullif($5, ''), claimed_at = case when $6 then null else claimed_at end
		where `+thisAttempt, replyID, session, receipted)
}

// OwesReceiptSQL is whether the relay stores the receipt of the attempt in row, where a reply answered it before its
// sending ended: nobody else did (Answer, QueueReceipt).
func OwesReceiptSQL(row string) string {
	return `(` + WaitsSQL(row) + ` and ` + row + `.send_receipt_event_id is null and ` + row + `.claimed_at is not null)`
}

// QueueReceipt names the event that b's transaction stored last as the receipt of the attempt, while its sending goes on
// and it has none.
func QueueReceipt(b *store.WriteBatch, attempt Key) {
	queueWrite(b, attempt, "name the receipt on the attempt", `
		update comment_deliveries set send_receipt_event_id = `+store.LatestEventID+`
		where `+waitsHere+` and send_receipt_event_id is null`)
}

// CommandOutcome stores what came of the command that the post held, unless the attempt has such an outcome.
func CommandOutcome(ctx context.Context, tx pgx.Tx, attempt Key, outcome model.SessionAnswerCommandOutcome) error {
	return write(ctx, tx, attempt, `
		update comment_deliveries set command_outcome = $4, command_outcome_at = now()
		where `+thisAttempt+` and command_outcome is null`, outcome)
}

// Supersede fails an attempt that the sweep finds replaced: a later one delivered the post, and no sender holds this one.
// Its error is untried where no try of it began, and else tried. It answers pgx.ErrNoRows, and stores nothing, where
// that does not hold.
func Supersede(ctx context.Context, tx pgx.Tx, attempt Key, untried, tried string) (model.CommentDelivery, error) {
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries
		set state = 'failed', claimed_at = null,
		    session_id = `+failedSessionSQL("comment_deliveries", "comment_deliveries.session_id")+`,
		    error = case when `+UntriedSQL("comment_deliveries")+` then $4 else $5 end
		where `+thisAttempt+` and state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+`
		returning `+Columns, untried, tried)
}

// FailUndeliverable fails an attempt that no sender holds with cause, while undeliverable, a condition over the attempt
// in the row d, holds. It answers pgx.ErrNoRows, and stores nothing, where that does not hold.
func FailUndeliverable(ctx context.Context, tx pgx.Tx, attempt Key, cause, undeliverable string) (model.CommentDelivery, error) {
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries d set state = 'failed', error = $4, claimed_at = now()
		where `+thisAttempt+` and state = 'pending' and `+model.DeliveryClaimFreeSQL+` and (`+undeliverable+`)
		returning `+Columns, cause)
}

// QueueFailDeleted ends with failure each attempt of a deleted post that is still pending, behind the locks of them all.
// pending are those attempts as the deletion read them. b ends with changed where that is no longer so: there is one
// more or one less, or one has another delivery, session or resolve error.
func QueueFailDeleted(b *store.WriteBatch, postID string, pending []model.CommentDelivery, failure string, changed error) {
	targets, numbers := make([]string, len(pending)), make([]int, len(pending))
	modes := make([]string, len(pending))
	sessions, resolveErrors := make([]*string, len(pending)), make([]*string, len(pending))
	for i, attempt := range pending {
		targets[i], numbers[i], modes[i] = attempt.Target, attempt.Attempt, attempt.Delivery
		sessions[i], resolveErrors[i] = attempt.SessionID, attempt.ResolveError
	}
	b.QueueLockWait("lock the pending attempts of the deleted post", `
		select 1 from comment_deliveries where comment_id = $1 and state = 'pending'
		order by target, attempt for update`, postID)
	b.Queue("", `
		update comment_deliveries d set state = 'failed', error = $2, claimed_at = now()
		where d.comment_id = $1 and d.state = 'pending'
		returning exists (
			select from unnest($3::text[], $4::int[], $5::text[], $6::text[], $7::text[])
				as seen(target, attempt, delivery, session_id, resolve_error)
			where (seen.target, seen.attempt, seen.delivery, seen.session_id, seen.resolve_error)
				is not distinct from (d.target, d.attempt, d.delivery, d.session_id, d.resolve_error)
		)`, postID, failure, targets, numbers, modes, sessions, resolveErrors,
	).Query(func(rows pgx.Rows) error {
		asRead, err := pgx.CollectRows(rows, pgx.RowTo[bool])
		if err != nil {
			return err
		}
		if len(asRead) != len(pending) || slices.Contains(asRead, false) {
			return changed
		}
		return nil
	})
}
