package model

import (
	"context"
	"time"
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
}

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
// tries again. When Settled and Retry are both false, the intent is waiting on another sender
// (for example, an attempt another sender claimed after a lapse) and left pending without
// counting a failure.
type IntentOutcome struct {
	Settled bool
	State   string
	Retry   bool
	Error   string
}

// intentSendAnsweredKey marks the context of a relay whose listener call has been answered.
type intentSendAnsweredKey struct{}

// WithIntentSendAnswered marks ctx as a relay's context after the listener has answered its send
// and before the transaction that records the answer runs. The relay (api) marks it; the outbox's
// fence, which that transaction calls, reads it with IntentSendAnswered and fires its
// afterIntentSend seam only then, so a settle with no send - a deleted post, a mention an edit
// removed, an attempt another sender finished - fires nothing (dispatch://INFRA-7343, Decision
// 2's kill points). It is a mark on the context because the fence is the one thing the relay and
// the outbox share while the relay runs.
func WithIntentSendAnswered(ctx context.Context) context.Context {
	return context.WithValue(ctx, intentSendAnsweredKey{}, true)
}

// IntentSendAnswered reports whether ctx carries WithIntentSendAnswered's mark.
func IntentSendAnswered(ctx context.Context) bool {
	answered, _ := ctx.Value(intentSendAnsweredKey{}).(bool)
	return answered
}
