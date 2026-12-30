package model

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
	EventID        *int64
	EventOwner     string
	EventSeq       int64
	EventCreatedAt *time.Time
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
	// and mode for a message or a broadcast's copy. A message's Retry in the mode of an earlier
	// attempt repeats that attempt's key, so two intents of a message can carry one.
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
	// FirstTriedAt is when the relay first tried the intent: the try that finds it null writes it
	// right before its send. An unsent try clears only the time it wrote while its publisher hold
	// still stands. A try includes looking up the session, so one that the look-up's answer ends has
	// a first try and no send. The listener take-over window is counted from it, which an intent
	// held behind an earlier event of its owner reaches long after its creation.
	FirstTriedAt *time.Time
	// LastError is the text of the relay's last failed try, nil while none failed.
	LastError *string
	// CreatedAt is when the write committed the intent, and SettledAt when the relay settled it.
	CreatedAt time.Time
	SettledAt *time.Time
	// UnansweredSince is when the listener's present wait for a missing answer began, for this
	// intent or for one before it in its lane, and nil while there is none. RetryFrom is CreatedAt
	// moved on by the length of every such wait that has ended, and nil before the first one ends.
	UnansweredSince *time.Time
	RetryFrom       *time.Time
	// Undecided is whether nobody can say yet if this post's addressee may have it
	// (envoybus.ErrItemUndecided), so that its wait is its own and holds back no intent of its lane.
	Undecided bool
	// PastBound is no column of delivery_intents: the outbox reads it from the database's clock
	// when it selects an intent. The relay decides expiry from the first-try time its claim returns,
	// since an unsent try may have cleared the time the selection read. The relay also sets it when
	// it cannot decode the intent's post, attempt or event IntentMaxRetryAge after its commit, less
	// what it waited (Waited).
	PastBound bool
}

// GivesUp reports PastBound; the relay confirms the bound against its claim before ending the intent.
func (intent DeliveryIntent) GivesUp() bool {
	return intent.PastBound
}

// Waited is how long the intent has waited for a missing answer by now. Nobody could have judged the
// post in that time, so each of the intent's bounds ends that much later.
func (intent DeliveryIntent) Waited(now time.Time) time.Duration {
	var waited time.Duration
	if intent.RetryFrom != nil {
		waited = intent.RetryFrom.Sub(intent.CreatedAt)
	}
	if intent.UnansweredSince != nil {
		waited += max(now.Sub(*intent.UnansweredSince), 0)
	}
	return waited
}

// PausesLane is whether the intents behind this one wait with it for a missing answer.
func (intent DeliveryIntent) PausesLane() bool {
	return intent.UnansweredSince != nil && !intent.Undecided
}

// WindowBound is the end of the window in which intent may be sent at all, with attemptCreatedAt
// its attempt row's creation: IntentSendWindow after the earlier of its commit and its attempt's
// creation. An adopted intent's commit is its adoption, so its window runs from its attempt's. What
// the intent waited (Waited) is not in it.
func (intent DeliveryIntent) WindowBound(attemptCreatedAt time.Time) time.Time {
	from := intent.CreatedAt
	if !attemptCreatedAt.IsZero() && attemptCreatedAt.Before(from) {
		from = attemptCreatedAt
	}
	return from.Add(IntentSendWindow)
}

// DayEnd is the end of intent's first day, which bounds an intent first tried inside it
// (RetryDeadline), one of a message meant only for a session running now, and one whose rows this
// build cannot decode. What the intent waited (Waited) is not in it.
func (intent DeliveryIntent) DayEnd() time.Time {
	return intent.CreatedAt.Add(IntentMaxRetryAge)
}

// RetryDeadline is intent's bound, with attemptCreatedAt its attempt row's creation and now the
// database's clock as a try reads it: the end of its first day (DayEnd) for an intent a relay
// first tried inside that day, where that comes before its window bound, and its window bound
// (WindowBound) for any other - a try of an intent whose FirstTriedAt is nil being its first, made
// now. The relay of a message meant only for a session running now ends it at the
// end of that day, tried or not (relayAttemptState.deadline in internal/dispatch/api): the longer
// window would send it to a session it no longer concerns. Pending at its bound, an intent settles
// failed without another send, tried or not. The intent pass's read of a past-bound intent spells
// this rule in SQL (intentPastBoundOf in internal/dispatch/outbox), without the earlier end of a
// message for a running session, which the relay alone knows. Either bound ends later by what the
// intent waited for a missing answer (Waited), and a wait does not change which of the two it is.
func (intent DeliveryIntent) RetryDeadline(attemptCreatedAt, now time.Time) time.Time {
	window := intent.WindowBound(attemptCreatedAt)
	firstTried := now
	if intent.FirstTriedAt != nil {
		firstTried = *intent.FirstTriedAt
	}
	day := intent.DayEnd()
	if firstTried.Before(day) && day.Before(window) {
		return day.Add(intent.Waited(now))
	}
	return window.Add(intent.Waited(now))
}

// DeliveryFrame is the frame a direct message or a mention goes to its session as: the post's event,
// and the delivery attempt that carries it, which tells the session how the post reached it.
type DeliveryFrame struct {
	Event    Event         `json:"event"`
	Delivery FrameDelivery `json:"delivery"`
}

// FrameDelivery is the delivery attempt a DeliveryFrame carries. CommentID and Target are of a
// mention alone, since a message's event names the message and its target. The members stand in
// the order of their JSON names, which keeps a frame the same bytes in every release that sends it.
type FrameDelivery struct {
	Attempt   int    `json:"attempt"`
	CommentID string `json:"comment_id,omitempty"`
	Mode      string `json:"mode"`
	Target    string `json:"target,omitempty"`
}

// IntentMaxRetryAge is the bound, from its commit, of an intent a relay first tried inside it
// (RetryDeadline).
const IntentMaxRetryAge = 24 * time.Hour

// IntentSendWindow is how long after the earlier of an intent's commit and its attempt's creation
// the relay may send it (WindowBound), what the intent waited (Waited) aside: the stream's
// duplicate window, inside which the listener drops a repeat of the key. An intent a relay did not
// try within its first IntentMaxRetryAge stays in the ordinary due read until then, because a send
// of a later release can wait untried for longer than that, while a process of this build relays or
// after a rollback to it, and that release bounds its own sends by this rule.
const IntentSendWindow = contracts.DeliveryDuplicateWindow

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
// tries again. When Settled and Retry are both false, the intent is left pending without counting a
// failure: another sender holds its attempt, such as one that claimed it after a lapse.
// LeftToLaterRelease means that a later release took the attempt, or it changed hands before the
// send, whoever took it.
//
// AwaitsRoleService says of a retry that no message left: the role service did not take it, or the
// send window passed before publication. The carrying event backs off and counts another attempt.
//
// Undecided is true beside Retry where nobody can say yet whether the addressee may have the post
// (envoybus.ErrItemUndecided): that intent holds back none behind it.
type IntentOutcome struct {
	LeftToLaterRelease bool

	Unsent bool

	Settled           bool
	State             string
	Retry             bool
	Error             string
	AwaitsRoleService bool
	Undecided         bool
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
// attempt another sender finished. Nil does nothing, as in production. Deadline is when the hold
// ends, nil for a relay that a test runs with no outbox: a send that waited before it left reads it,
// and the relay answers ErrFencePassed where it had passed.
type Fence struct {
	Hold        func(ctx context.Context, tx pgx.Tx) error
	OnAnswered  func()
	OnDelivered func(destination string)
	Deadline    func() time.Time
}

// ErrFencePassed is what a relay answers whose fence's Deadline passed before its send left. It sent
// nothing, and the intent stays as it was.
var ErrFencePassed = errors.New("delivery intent relay: the hold's deadline passed before the send left")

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

// Delivered calls f.OnDelivered, where it is set.
func (f Fence) Delivered(destination string) {
	if f.OnDelivered != nil {
		f.OnDelivered(destination)
	}
}

// SendTurn orders the listener sends of the delivery intents one chain relays side by side: a
// batch's chain of one (owner, destination key) and the intent pass's lane of one. The owner's
// order holds for the listener sends alone, so each intent's claim, its post's load, its resolve
// and its prepare before its turn, and its settle after it, may overlap the sends of the intents
// beside it: the outbox relays several intents of one chain at once, each with its turn
// (RelayFunc), and each relay waits for its turn (Await) right before its send, so the sends still
// go one after another, in the chain's order. A relay its turn stops takes back the session its
// prepare pinned or the resolution it recorded on its attempt, and keeps its claim, so its next
// try reaches whom it would have reached had it never started; the intent takes no first try from
// it, since it never reached its send. A relay hands its turn on (Release) as soon as the listener
// answered a send it will not try again, before its settle, and in any case as it returns: as sent
// when it settled the intent, and as not sent when it will try again, failed, or left the attempt
// to another sender, which stops every turn behind it, as the outbox holds the rest of a chain
// behind a send that did not settle.
type SendTurn struct {
	after    *SendTurn
	released chan struct{}
	once     sync.Once
	sent     bool
}

// ErrRelayUnsent marks an error a relay (RelayFunc) answers before it sent anything, to the
// listener or on Dispatch's own queue: the relay made no send.
var ErrRelayUnsent = errors.New("delivery intent relay: no send was made")

// RelayUnsent is err marked ErrRelayUnsent, the answer of a relay that made no send; an err that
// carries the mark already is returned as it is.
func RelayUnsent(err error) error {
	if errors.Is(err, ErrRelayUnsent) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrRelayUnsent, err)
}

// ErrSendTurnStopped is what Await answers once an earlier turn of its chain was released as not
// sent: the relay behind it makes no send (ErrRelayUnsent).
var ErrSendTurnStopped = RelayUnsent(errors.New("an earlier intent on its chain did not send, so this one did not either"))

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
