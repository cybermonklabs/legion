package model

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// DeliveryIntent is one row of delivery_intents: one delivery of one post to one addressee, which
// the write that makes the delivery commits in its own transaction and the outbox's relay sends
// after the commit (dispatch://INFRA-7343). It settles one attempt row - comment_deliveries keyed
// by (comment, target, attempt), message_deliveries by (message, attempt) - and its post, target
// and attempt are that row's.
type DeliveryIntent struct {
	// ID is the intent's own id, which names it in every reading and notice of it.
	ID string
	// PostKind is what the post is (IntentPostComment, IntentPostMessage, IntentPostBroadcast),
	// and PostID the post: the comment, the message, or the broadcast's copy for one recipient.
	PostKind string
	PostID   string
	// Target is the route as the attempt row names it, session:<id> or role:<name>, and Attempt
	// the number of the attempt row the intent settles.
	Target  string
	Attempt int
	// EventID is the post's event the intent is a destination of: the comment.created or the
	// comment.edited that added the mention, or the message.created; nil only for an attempt an
	// older build left whose event the relay found none of. EventOwner and EventSeq are that
	// event's ordering key: the owner key events.Broker locks, and the event's seq in that owner
	// (0 for an ownerless message's event, which its id orders).
	EventID    *int64
	EventOwner string
	EventSeq   int64
	// Addressee is who the intent is for: a session id, or a role's token for a role: target.
	Addressee string
	// Reason is why the post goes to the addressee (IntentReasonMention, IntentReasonDirect,
	// IntentReasonBroadcast).
	Reason string
	// Delivery is the mode the attempt goes in, and ConnectedOnly the attempt's own ask that only a
	// running session take it.
	Delivery      string
	ConnectedOnly bool
	// DedupeID is the idempotency key the send carries, the one every sender of the intent's
	// attempt row sends it under: CommentMentionIdempotencyKey for a mention, and the message's id
	// and mode for a message or a broadcast's copy. A Retry's attempt repeats the key of the
	// attempt before it, so two intents can carry one.
	DedupeID string
	// State is where the relay has the intent (IntentPending and the settled states).
	State string
	// AttemptCount is how many times the relay has tried the intent, and NextAttemptAt when it
	// tries it next; nil is as soon as it can.
	AttemptCount  int
	NextAttemptAt *time.Time
	// ClaimedAt is the claim on the attempt row that the relay keeps while it holds the intent:
	// the same value the attempt row's claimed_at carries.
	ClaimedAt *time.Time
	// FirstTriedAt is when the relay first tried the intent, written by the try that finds it
	// null and never again, and nil while no try has run. The listener take-over window is
	// counted from it (dispatch://INFRA-7343, plan v9's outcome table: "counted from the intent's
	// first try"), which an intent held behind an earlier event of its owner reaches long after
	// its creation.
	FirstTriedAt *time.Time
	// LastError is the text of the relay's last failed try, nil while none failed.
	LastError *string
	// CreatedAt is when the write committed the intent, and SettledAt when the relay settled it.
	CreatedAt time.Time
	SettledAt *time.Time
	// PastBound is no column of delivery_intents: it is whether the intent's commit lies
	// IntentMaxRetryAge or more behind the database's clock, which the outbox's intent pass reads
	// beside the row (loadDuePassIntents in internal/dispatch/outbox). Every other reader of an
	// intent leaves it false.
	PastBound bool
}

// GivesUpUntried is whether the relay settles intent failed at once, with no send: it is past its
// bound (PastBound) and the relay never tried it (FirstTriedAt null) - one whose event the outbox
// did not publish, or one held behind such an intent of its lane. A try's claim stamps
// FirstTriedAt before its send, so a try that sent and then died before its settle, which leaves
// AttemptCount at 0, counts as tried. An intent past its bound that the relay did try is tried
// once more instead, under the same key, and that try's answer settles it as any try's does: a
// transport failure is not tried again past the bound (intentShouldRetry in
// internal/dispatch/api), so it settles failed with the listener's answer and the receipt that
// answer's resolution names, as the relay's give-up always did.
func (intent DeliveryIntent) GivesUpUntried() bool {
	return intent.PastBound && intent.FirstTriedAt == nil
}

// IntentMaxRetryAge is the relay's bound on one delivery intent, counted from the intent's commit
// (DeliveryIntent.CreatedAt) whether or not the relay ever tried it (dispatch://INFRA-7343, R2's
// Design: "The relay tries one intent for at most 24 hours"). A transport failure is tried again
// only while the next try starts inside it, and an intent never tried within it settles failed
// with no send (DeliveryIntent.GivesUpUntried): the relay's give-up and the intent pass's read of
// a past-bound intent both read it here, so the two cannot differ. It lies inside the stream's
// 72-hour duplicate window, so a send made after it stores no second copy of one made inside it.
const IntentMaxRetryAge = 24 * time.Hour

// The kinds of post a delivery intent delivers (DeliveryIntent.PostKind).
const (
	IntentPostComment   = "comment"
	IntentPostMessage   = "message"
	IntentPostBroadcast = "broadcast"
)

// Why a delivery intent's post goes to its addressee (DeliveryIntent.Reason): a comment's mention,
// a direct message to a session or a role, and one recipient's copy of a broadcast.
const (
	IntentReasonMention   = "mention"
	IntentReasonDirect    = "direct"
	IntentReasonBroadcast = "broadcast"
)

// The states of a delivery intent (DeliveryIntent.State). IntentPending is every intent the relay
// has not settled; the others are the outcome it settled on: sent, queued for a session that is
// not running, kept on a role's lane, failed, or refused with no send (a post deleted, a mention
// removed, an attempt a later one delivered in its place).
const (
	IntentPending = "pending"
	IntentSent    = "sent"
	IntentQueued  = "queued"
	IntentKept    = "kept"
	IntentFailed  = "failed"
	IntentRefused = "refused"
)

// IntentPostKinds, IntentReasons and IntentStates are every value the post_kind, reason and state
// checks of delivery_intents allow (migration 20261218032553_delivery_intents), which store's
// TestEveryEnumerationCheckMatchesItsGoSet holds to these sets.
var (
	IntentPostKinds = []string{IntentPostComment, IntentPostMessage, IntentPostBroadcast}
	IntentReasons   = []string{IntentReasonMention, IntentReasonDirect, IntentReasonBroadcast}
	IntentStates    = []string{IntentPending, IntentSent, IntentQueued, IntentKept, IntentFailed, IntentRefused}
)

// DeliveryIntentInsertColumns is the delivery_intents column list every writer of an intent
// inserts: the six delivery writers of internal/dispatch/api and the outbox's adoption of an
// attempt a build before the delivery intents left. The remaining columns take their defaults -
// the row's id, its pending state, no try counted, no next attempt, no first try, no error and
// the transaction's now() as its creation (dispatch://INFRA-7343, plan v9 W2).
const DeliveryIntentInsertColumns = `post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at`

// DeliverySettledChannel is the Postgres LISTEN/NOTIFY channel the relay notifies at the end of
// its settle transaction with the settled intent's id, so requests waiting for a message create or
// a Retry to settle wake at once (dispatch://INFRA-7343, Decision 4).
const DeliverySettledChannel = "dispatch_delivery_settled"

// IntentOutcome is what one relay of one delivery intent ended in: the intent's state when the
// relay settled it (Settled true, State one of the settled Intent* constants), or a retryable
// failure (Retry true, Error the last error text) that the outbox backs the intent off for and
// tries again. When Settled and Retry are both false, the intent is waiting on another sender
// (for example, an attempt another sender claimed after a lapse) and left pending without
// counting a failure.
type IntentOutcome struct {
	Settled bool
	State   string
	Retry   bool
	Error   string
}

// RelayFunc relays one delivery intent: it sends the intent's post to its addressee through the
// Envoy listener and settles the intent and its attempt row on the answer (dispatch://INFRA-7343).
// The outbox calls it for each intent it relays (Deps.Intents in internal/dispatch/outbox), and
// the API server's relay is the one implementation (api.Background.RelayIntent), which
// cmd/dispatch hands the outbox.
//
// turn is the intent's turn on its chain or lane, which the relay waits for right before its
// listener send and hands on once the listener answered a send it will not try again; nil where
// no turn applies, a relay with no intent before it. fence is the outbox's hold on the relay's
// writes. Both are parameters, so no call can omit them.
type RelayFunc func(ctx context.Context, intent DeliveryIntent, turn *SendTurn, fence Fence) (IntentOutcome, error)

// Fence is the outbox's hold on one relay's writes (RelayFunc). Hold locks the outbox's
// publisher hold inside a transaction of the relay, as that transaction's last statement before
// its commit, and refuses once the process lost the hold, so a process past its hold writes
// nothing; nil holds nothing, a relay a test runs with no outbox. OnAnswered is the outbox's kill
// point after a send (dispatch://INFRA-7343, plan v9 Decision 2's kill points): the relay calls
// it once the listener has answered its send and before any write that records the answer, and
// never for a relay that settles with no send - a deleted post, a mention an edit removed, an
// attempt another sender finished. Nil does nothing, as in production.
type Fence struct {
	Hold       func(ctx context.Context, tx pgx.Tx) error
	OnAnswered func()
}

// Lock runs f.Hold in tx, nil where f holds nothing.
func (f Fence) Lock(ctx context.Context, tx pgx.Tx) error {
	if f.Hold == nil {
		return nil
	}
	return f.Hold(ctx, tx)
}

// Answered calls f.OnAnswered, where it is set.
func (f Fence) Answered() {
	if f.OnAnswered != nil {
		f.OnAnswered()
	}
}

// SendTurn orders the listener sends of the delivery intents one chain relays side by side: a
// batch's chain of one (owner, destination key) and the intent pass's lane of one
// (dispatch://INFRA-7343, spec v8 R5). The owner's order holds for the listener sends alone, so
// each intent's claim, its post's load, its resolve and its prepare before its turn, and its
// settle after it, may overlap the sends of the intents beside it: the outbox relays several
// intents of one chain at once, each with its turn (RelayFunc), and each relay waits for its turn
// (Await) right before its send, so the sends still go one after another, in the chain's order. A
// relay its turn stops takes back the session its prepare pinned or the resolution it recorded on
// its attempt, and keeps its claim and the intent's first-try stamp, so its next try reaches whom
// it would have reached had it never started. A relay hands its turn on (Release) as soon as the
// listener answered a send it will not try again, before its settle, and in any case as it
// returns: as sent when it settled the intent, and as not sent when it will try again, failed, or
// left the attempt to another sender, which stops every turn behind it, as the outbox holds the
// rest of a chain behind a send that did not settle.
type SendTurn struct {
	after    *SendTurn
	released chan struct{}
	once     sync.Once
	sent     bool
}

// ErrSendTurnStopped is what Await answers once an earlier turn of its chain was released as not
// sent: the relay behind it makes no send.
var ErrSendTurnStopped = errors.New("delivery intent relay: an earlier intent on its chain did not send, so this one did not either")

// NewSendTurn is the turn of an intent whose chain relays after as the turn of the intent before
// it, nil for the first intent of the chain.
func NewSendTurn(after *SendTurn) *SendTurn {
	return &SendTurn{after: after, released: make(chan struct{})}
}

// Await waits for t's turn: it answers nil at once for a nil turn or the first of its chain, nil
// once every turn before t was released as sent, ErrSendTurnStopped once one of them was released
// as not sent, and ctx's error if ctx ends first. It asks every earlier turn of the chain, not only
// the one before t: a relay that settled its intent with no send of its own - a deleted post, an
// attempt already settled - releases its turn as sent without waiting for the one before it, so
// that turn alone does not say the sends before it went.
func (t *SendTurn) Await(ctx context.Context) error {
	if t == nil {
		return nil
	}
	for before := t.after; before != nil; before = before.after {
		select {
		case <-before.released:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !before.sent {
			return ErrSendTurnStopped
		}
	}
	return nil
}

// Release releases t, as sent or not: the first call decides, and later calls do nothing, as does
// a call on a nil turn.
func (t *SendTurn) Release(sent bool) {
	if t == nil {
		return
	}
	t.once.Do(func() {
		t.sent = sent
		close(t.released)
	})
}
