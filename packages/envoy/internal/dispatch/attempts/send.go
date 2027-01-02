package attempts

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	thisAttempt = `comment_id = $1 and target = $2 and attempt = $3`
	// openHere is an attempt with no outcome whose sending goes on. Only the holder of the right to send acts on one,
	// so a claim's time tells nobody apart.
	openHere = waitsHere + ` and state = 'pending'`
	// waitsHere is an attempt whose sending goes on, also one that has its outcome from a session already.
	waitsHere = thisAttempt + ` and send_key is not null and send_ended_at is null`
)

// Tried is what an attempt keeps of the tries to send it.
type Tried struct {
	// FirstTriedAt is the time right before the first send, and nil while none began.
	FirstTriedAt *time.Time
	LastError    *string
	// Holder and HolderEpoch tell who held the role of the post at the last try (model.DeliveryIntent.HolderAtSend).
	Holder      *string
	HolderEpoch *int64
}

// Claimed is an attempt as the relay that sends it found it.
type Claimed struct {
	// Found is whether the attempt exists.
	Found   bool
	Attempt model.CommentDelivery
	// Waits is whether the relay may send the attempt: it has no outcome, and its sending has not ended. Only then is
	// it claimed.
	Waits     bool
	ClaimedAt time.Time
	Tried     Tried
}

// Claim locks the attempt and claims it for a relay that holds the right to send.
func Claim(ctx context.Context, tx pgx.Tx, attempt Key) (Claimed, error) {
	var claimed Claimed
	var err error
	claimed.Attempt, err = writeAttempt(ctx, tx, attempt, []any{
		&claimed.ClaimedAt, &claimed.Tried.FirstTriedAt, &claimed.Tried.LastError, &claimed.Tried.Holder, &claimed.Tried.HolderEpoch,
	}, `
		update comment_deliveries set claimed_at = now()
		where `+openHere+`
		returning `+Columns+`, claimed_at, send_first_tried_at, send_last_error, send_holder, send_holder_epoch`)
	if err == nil {
		claimed.Found, claimed.Waits = true, true
		return claimed, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, err
	}
	claimed = Claimed{}
	claimed.Attempt, err = Scan(tx.QueryRow(ctx, `select `+Columns+` from comment_deliveries where `+thisAttempt,
		attempt.PostID, attempt.Target, attempt.Number))
	if errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, nil
	}
	claimed.Found = err == nil
	return claimed, err
}

// Renew renews the claim of claimedAt, while hold stands and the attempt has no outcome.
func Renew(ctx context.Context, pool *store.Pool, hold Hold, attempt Key, claimedAt time.Time) error {
	_, err := pool.Exec(ctx, `
		update comment_deliveries set claimed_at = now()
		where `+openHere+` and claimed_at = $4
		  and exists (select 1 from duty_holds where name = $5 and holder = $6 and expires_at > now())`,
		attempt.PostID, attempt.Target, attempt.Number, claimedAt, hold.Name, hold.Holder)
	return err
}

// Resolution is the session that an attempt goes to, as the relay read it right before a try.
type Resolution struct {
	Delivery     string
	SessionID    *string
	ResolveError *string
	// NamesExactly has the attempt name SessionID also in place of another session, and nobody where it is nil.
	NamesExactly bool
}

// Resolve claims the attempt again and stores to on it. The attempt is not held, and nothing is stored, where it has an
// outcome, its sending ended or its post is deleted.
func Resolve(ctx context.Context, tx pgx.Tx, attempt Key, to Resolution) (resolved model.CommentDelivery, claimedAt time.Time, held bool, err error) {
	resolved, err = writeAttempt(ctx, tx, attempt, []any{&claimedAt}, `
		update comment_deliveries
		set claimed_at = now(), delivery = $4, session_id = case when $7 then $5 else coalesce(session_id, $5) end, resolve_error = $6
		where `+openHere+`
		  and exists (select 1 from comments post where post.id = $1 and post.deleted_at is null)
		returning `+Columns+`, claimed_at`, to.Delivery, to.SessionID, to.ResolveError, to.NamesExactly)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{}, time.Time{}, false, nil
	}
	return resolved, claimedAt, err == nil, err
}

// UndoResolution puts back the resolution that the attempt had in before, where it still has the one of resolved and no
// session accepted it meanwhile.
func UndoResolution(ctx context.Context, tx pgx.Tx, attempt Key, resolved, before model.CommentDelivery) error {
	return write(ctx, tx, attempt, `
		update comment_deliveries
		set delivery = $4, session_id = $5, resolve_error = $6
		where `+openHere+` and accepted_at is null
		  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9`,
		before.Delivery, before.SessionID, before.ResolveError, resolved.Delivery, resolved.SessionID, resolved.ResolveError)
}

// Try is one try to send an attempt, from its mark on the attempt to what came of it.
type Try struct {
	// FirstTriedAt is the time of the attempt's first try, which can be this one.
	FirstTriedAt time.Time
	// Changed is whether the mark of this try changed what the attempt kept of the tries before.
	Changed bool
	before  Tried
}

// BeginTry marks the attempt right before a send, so that a relay after this one knows that the send may have begun.
// before is what the attempt kept when the relay claimed it. The mark has its cause, its holder and its holder's epoch
// from during, whose time is the database's. ok is false, and the relay sends nothing, where the attempt has an outcome,
// its sending ended, or another relay tried it first since.
func BeginTry(ctx context.Context, tx pgx.Tx, attempt Key, before, during Tried) (try Try, ok bool, err error) {
	try = Try{before: before, Changed: before.FirstTriedAt == nil || !same(before.LastError, during.LastError) ||
		!same(before.Holder, during.Holder) || !same(before.HolderEpoch, during.HolderEpoch)}
	err = writeRow(ctx, tx, attempt, func(row pgx.Row) error { return row.Scan(&try.FirstTriedAt) }, `
		update comment_deliveries
		set send_first_tried_at = coalesce(send_first_tried_at, now()), send_last_error = $5, send_holder = $6, send_holder_epoch = $7
		where `+openHere+` and send_first_tried_at is not distinct from $4::timestamptz
		returning send_first_tried_at`,
		before.FirstTriedAt, during.LastError, during.Holder, during.HolderEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return Try{}, false, nil
	}
	if err != nil {
		return Try{}, false, err
	}
	return try, true, nil
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// SentNothing takes the mark of try back, for a try that made no send: the attempt keeps what it kept before. It changes
// nothing where the sending ended, or where the first try is another one by now.
func SentNothing(ctx context.Context, tx pgx.Tx, attempt Key, try Try) error {
	if !try.Changed {
		return nil
	}
	return write(ctx, tx, attempt, `
		update comment_deliveries
		set send_first_tried_at = $5, send_last_error = $6, send_holder = $7, send_holder_epoch = $8
		where `+waitsHere+` and send_first_tried_at = $4`,
		try.FirstTriedAt, try.before.FirstTriedAt, try.before.LastError, try.before.Holder, try.before.HolderEpoch)
}

// NameHolder has an attempt that names nobody name session, which held the role right before a send whose answer was
// lost. An empty session names nobody.
func NameHolder(ctx context.Context, tx pgx.Tx, attempt Key, session string) error {
	return write(ctx, tx, attempt, `
		update comment_deliveries set session_id = nullif($4, '') where `+openHere+` and session_id is null`, session)
}

// NextTry counts a try that failed with lastError, and leaves the attempt alone for delay.
func NextTry(ctx context.Context, tx pgx.Tx, attempt Key, lastError string, delay time.Duration) error {
	return write(ctx, tx, attempt, `
		update comment_deliveries
		set send_tries = send_tries + 1, send_last_error = $4, send_next_try_at = now() + make_interval(secs => $5)
		where `+waitsHere,
		lastError, delay.Seconds())
}

// Outcome is what the relay learned of an attempt from the listener.
type Outcome struct {
	// State is the attempt's from now on: model.DeliveryStateSent, model.DeliveryStateQueued or model.DeliveryStateFailed.
	State      string
	Error      *string
	EnvelopeID *string
	Duplicate  bool
	// Session is who the listener said has the post, and nil where the listener said nothing of it.
	Session *OutcomeSession
	// DeferredBy is who keeps the post for the next holder of its role, model.DeferredByListener or
	// model.DeferredByRoleService, and nil where nobody does.
	DeferredBy *string
	// ForwardedTo is the session that the kept copy of the post reached before this outcome (CopyRecord.Session), and
	// empty where it reached none.
	ForwardedTo string
	// EndedEnvelopeID is the envelope of the kept copy whose end fails the attempt (CopyRecord.End), and nil for every
	// other outcome.
	EndedEnvelopeID *string
}

// OutcomeSession is the session and the resolve error that an attempt gets from the listener's answer.
type OutcomeSession struct {
	SessionID    *string
	ResolveError *string
}

// Store gives the attempt its outcome. It answers pgx.ErrNoRows, and stores nothing, where the attempt has one already
// or its sending ended.
func (o Outcome) Store(ctx context.Context, tx pgx.Tx, attempt Key) (model.CommentDelivery, error) {
	session := OutcomeSession{}
	if o.Session != nil {
		session = *o.Session
	}
	const recorded = `(case when $8::boolean then $9::text else session_id end)`
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries
		set envelope_id = $4, state = $5, error = $6, duplicate = $7,
		    session_id = coalesce(nullif($11::text, ''),
		        case when $5 = 'failed' then `+failedSessionSQL("comment_deliveries", recorded)+` else `+recorded+` end),
		    resolve_error = case when $8::boolean then $10::text else resolve_error end,
		    deferred_by = $12, kept_expiry_envelope_id = $13
		where `+openHere+`
		returning `+Columns,
		o.EnvelopeID, o.State, o.Error, o.Duplicate, o.Session != nil, session.SessionID, session.ResolveError,
		o.ForwardedTo, o.DeferredBy, o.EndedEnvelopeID)
}

// FailReplaced fails an attempt that the relay does not send, since a later one delivered the post. Its errors are
// Outcome.Store's.
func FailReplaced(ctx context.Context, tx pgx.Tx, attempt Key, failure *string) (model.CommentDelivery, error) {
	return writeAttempt(ctx, tx, attempt, nil, `
		update comment_deliveries
		set state = 'failed', error = $4, claimed_at = null, session_id = `+model.MentionSessionSQL("comment_deliveries")+`
		where `+openHere+`
		returning `+Columns, failure)
}

// FailUnreadable fails an attempt whose stored values the relay cannot read, without reading them, and answers the state
// and the error that the attempt has now. It answers pgx.ErrNoRows where the attempt is gone.
func FailUnreadable(ctx context.Context, tx pgx.Tx, attempt Key, failure string) (state string, lastError *string, err error) {
	err = writeRow(ctx, tx, attempt, func(row pgx.Row) error { return row.Scan(&state, &lastError) }, `
		update comment_deliveries
		set state = 'failed', error = $4, claimed_at = null,
		    session_id = `+failedSessionSQL("comment_deliveries", "comment_deliveries.session_id")+`
		where `+openHere+`
		returning state, error`, failure)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select state, error from comment_deliveries where `+thisAttempt,
			attempt.PostID, attempt.Target, attempt.Number).Scan(&state, &lastError)
	}
	return state, lastError, err
}

// failedSessionSQL is the session that the attempt in row names once it failed: recorded, and for a post straight to a
// session also the session that it was for.
func failedSessionSQL(row, recorded string) string {
	return `(case when exists (
			select from comments direct where direct.id = ` + row + `.comment_id and direct.direct_session_id is not null)
		then coalesce(` + recorded + `, ` + model.MentionSessionSQL(row) + `) else ` + recorded + ` end)`
}

// Ending is the end of an attempt's sending.
type Ending struct {
	// Outcome is one of model.IntentSent, model.IntentQueued, model.IntentKept, model.IntentFailed and model.IntentRefused.
	Outcome   string
	LastError *string
	// ReceiptID is the event that tells the post's readers of the outcome, and nil where this end stores none.
	ReceiptID *int64
	// EndedBefore is whether the attempt had its outcome before its sending ended. A failed one then marks its post in
	// the lists of the people who sent it, since the outcome alone could not.
	EndedBefore bool
}

// QueueEnd ends the attempt's sending, tells the requests that wait for it, and has ended say whether this end was the
// one. An attempt that is not in the queue, or whose sending ended before, keeps what it has.
func QueueEnd(b *store.WriteBatch, attempt Key, end Ending, ended *bool) {
	queueWrite(b, attempt, "end the sending of the attempt", `
		update comment_deliveries
		set send_ended_at = now(), send_outcome = $4, send_last_error = $5, send_next_try_at = null,
		    send_receipt_event_id = coalesce($6, send_receipt_event_id)
		where `+waitsHere, end.Outcome, end.LastError, end.ReceiptID,
	).Exec(func(tag pgconn.CommandTag) error {
		*ended = tag.RowsAffected() > 0
		return nil
	})
	b.Queue("tell the requests that wait for the attempt's sending", `select pg_notify($1, $2)`, model.DeliverySettledChannel, attempt.Wait())
	if end.EndedBefore && end.Outcome == model.IntentFailed {
		b.Queue("mark the post whose attempt failed before its sending ended", `
			select comment_list_mark(post.issue_key, post.artifact_id, post.id) from comments post
			where post.id = $1 and exists (
			    select 1 from comment_deliveries where `+thisAttempt+` and send_ended_at = now())`,
			attempt.PostID, attempt.Target, attempt.Number)
	}
}

// End is QueueEnd in a trip of its own.
func End(ctx context.Context, tx pgx.Tx, attempt Key, end Ending) (ended bool, err error) {
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueEnd(b, attempt, end, &ended)
		return nil
	})
	return ended, err
}
