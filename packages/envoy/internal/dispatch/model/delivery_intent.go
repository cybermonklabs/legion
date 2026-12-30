package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	// FirstTriedAt is written immediately before the first send. A crash can leave it behind
	// before a request leaves Dispatch. A definite no-send clears only the stamp that try wrote,
	// while the publisher still holds its fence.
	FirstTriedAt *time.Time
	// LastError is the text of the relay's last failed try, nil while none failed.
	LastError *string
	// CreatedAt is when the write committed the intent, and SettledAt when the relay settled it.
	CreatedAt time.Time
	SettledAt *time.Time
	// PastBound is no column of delivery_intents: the outbox reads it from the database's clock
	// when it selects an intent. The relay decides expiry from the first-try time its claim returns,
	// since an unsent try may have cleared the time the selection read. The relay also sets it when
	// it cannot decode the intent's post, attempt or event IntentMaxRetryAge after its commit.
	PastBound bool
	// ControllerDelivery is the outbox's read-time class for ordering, empty if unclassified.
	ControllerDelivery string
	// ControllerDeliveryRead is true when the outbox selected a class, including an unknown class.
	ControllerDeliveryRead bool
	// OrderTurn identifies the predecessors already enforced by the outbox's send turn.
	OrderTurn *SendTurn
}

// GivesUp reports PastBound; the relay confirms the bound against its claim before ending the intent.
func (intent DeliveryIntent) GivesUp() bool {
	return intent.PastBound
}

// PastRetryBound applies the same expiration rule as IntentPastBoundSQL at send time.
func (intent DeliveryIntent) PastRetryBound(now time.Time, class string, attemptCreatedAt time.Time) bool {
	return !now.Before(intent.WindowBound(attemptCreatedAt)) ||
		(intent.RetryAgeApplies(class, attemptCreatedAt) && !now.Before(intent.DayEnd()))
}

// RetryAgeApplies reports whether commit age may end this delivery. An intent
// waiting for a role holder and a native deliberate intent first tried after
// its first day keep the original key window.
func (intent DeliveryIntent) RetryAgeApplies(class string, attemptCreatedAt time.Time) bool {
	if intent.WaitingForRole(class) {
		return false
	}
	return !intent.nativeDeliberate(class, attemptCreatedAt) ||
		(intent.hasRecordedFailure() && (intent.FirstTriedAt == nil || intent.FirstTriedAt.Before(intent.DayEnd())))
}

// MayWaitForRole reports whether a deliberate delivery can wait for the role's next holder.
func (intent DeliveryIntent) MayWaitForRole(class string) bool {
	return class == contracts.ControllerDeliveryDeliberate && !intent.ConnectedOnly && strings.HasPrefix(intent.Target, "role:")
}

// RoleVacancyRetryPrefix records a confirmed vacancy on a pending role intent.
const RoleVacancyRetryPrefix = "waiting for a role holder: "

const legacyRoleNotKept = "; nothing was kept, because the send names no source_session: "

// WaitingForRole reports whether a deliberate delivery has met a confirmed vacancy.
func (intent DeliveryIntent) WaitingForRole(class string) bool {
	if !intent.MayWaitForRole(class) || intent.LastError == nil {
		return false
	}
	failure := *intent.LastError
	return strings.HasPrefix(failure, RoleVacancyRetryPrefix) || strings.Contains(failure, legacyRoleNotKept)
}

// LastRetryFailure returns the delivery error without the pending vacancy marker.
func (intent DeliveryIntent) LastRetryFailure() string {
	if intent.LastError == nil {
		return ""
	}
	return strings.TrimPrefix(*intent.LastError, RoleVacancyRetryPrefix)
}

// HasUnconfirmedFirstTry reports a native deliberate intent with only a pre-send stamp.
func (intent DeliveryIntent) HasUnconfirmedFirstTry(attemptCreatedAt time.Time) bool {
	return intent.FirstTriedAt != nil && !intent.hasRecordedFailure() &&
		intent.nativeDeliberate(intent.ControllerDelivery, attemptCreatedAt)
}

func (intent DeliveryIntent) nativeDeliberate(class string, attemptCreatedAt time.Time) bool {
	return class == contracts.ControllerDeliveryDeliberate &&
		(attemptCreatedAt.IsZero() || !attemptCreatedAt.Before(intent.CreatedAt))
}

func (intent DeliveryIntent) hasRecordedFailure() bool {
	return intent.AttemptCount > 0 ||
		(intent.FirstTriedAt != nil && intent.LastError != nil && *intent.LastError != "")
}

// IntentPastBoundSQL tests whether a delivery_intents row has reached the relay's retry bound.
func IntentPastBoundSQL(row string) string {
	attemptCreated := fmt.Sprintf(`(case when %[1]s.post_kind = 'comment'
		then (select original.created_at from comment_deliveries original
			where original.comment_id = %[1]s.post_id and original.attempt = %[1]s.attempt
			  and original.target = %[1]s.target)
		else (select original.created_at from message_deliveries original
			where original.message_id = %[1]s.post_id and original.attempt = %[1]s.attempt) end)`, row)
	return fmt.Sprintf(`(
		least(%[1]s.created_at, %[5]s) <= now() - interval '%[6]d seconds'
		or (%[1]s.created_at <= now() - interval '%[2]d seconds'
		    and (%[3]s <> '%[4]s'
		         or ((%[1]s.connected_only or %[1]s.target not like 'role:%%'
		              or not coalesce(starts_with(%[1]s.last_error, '%[7]s') or strpos(%[1]s.last_error, '%[8]s') > 0, false))
		             and (coalesce(%[5]s < %[1]s.created_at, false)
		                  or ((%[1]s.attempt_count > 0
		                       or (%[1]s.first_tried_at is not null and nullif(%[1]s.last_error, '') is not null))
		                      and (%[1]s.first_tried_at is null
		                           or %[1]s.first_tried_at < %[1]s.created_at + interval '%[2]d seconds'))))))
	)`, row, IntentMaxRetryAge/time.Second, IntentDeliveryClassSQL(row), contracts.ControllerDeliveryDeliberate,
		attemptCreated, IntentSendWindow/time.Second, RoleVacancyRetryPrefix, legacyRoleNotKept)
}

// NewerPendingIntentSQL tests whether a newer pending attempt holds this exact delivery's key.
func NewerPendingIntentSQL(row string) string {
	return `exists (
		      select 1 from delivery_intents newer
		      where newer.post_kind = ` + row + `.post_kind
		        and newer.post_id = ` + row + `.post_id
		        and newer.target = ` + row + `.target
		        and (newer.post_kind = 'comment' or newer.dedupe_id = ` + row + `.dedupe_id)
		        and newer.state = 'pending'
		        and newer.attempt > ` + row + `.attempt
		  )`
}

// EarlierPendingIntentSQL reads earlier intents that can hold the row's ordering position.
// filter further selects which of the earlier rows the caller cannot already order.
func EarlierPendingIntentSQL(row, filter string) string {
	return fmt.Sprintf(`exists (
		      select 1 from delivery_intents earlier
		      where earlier.state = 'pending'
		        and %s
		        and not %s
		        and earlier.target = %s.target
		        and not %s
		        and not (earlier.post_kind = 'comment' and %s)
		        and %s = %s
		        and coalesce(earlier.event_owner, '') = coalesce(%s.event_owner, '')
		        and (coalesce(earlier.event_seq, 0), coalesce(earlier.event_id, 0), earlier.created_at, earlier.id)
		          < (coalesce(%s.event_seq, 0), coalesce(%s.event_id, 0), %s.created_at, %s.id)
		        and not %s
		  )`, filter, IntentPastBoundSQL("earlier"), row, LaterReleaseIntentSQL("earlier"),
		MentionDeliveredAfterSQL("earlier.post_id", "earlier.target", "earlier.attempt"),
		IntentDeliveryClassSQL("earlier"), IntentDeliveryClassSQL(row), row, row, row, row, row, NewerPendingIntentSQL("earlier"))
}

// WindowBound is the end of the window in which intent may be sent at all, with attemptCreatedAt
// its attempt row's creation: IntentSendWindow after the earlier of its commit and its attempt's
// creation. An adopted intent's commit is its adoption, so its window runs from its attempt's.
func (intent DeliveryIntent) WindowBound(attemptCreatedAt time.Time) time.Time {
	from := intent.CreatedAt
	if !attemptCreatedAt.IsZero() && attemptCreatedAt.Before(from) {
		from = attemptCreatedAt
	}
	return from.Add(IntentSendWindow)
}

// DayEnd is the end of intent's first day, which bounds an intent first tried inside it
// (RetryDeadline), one of a message meant only for a session running now, and one whose rows this
// build cannot decode.
func (intent DeliveryIntent) DayEnd() time.Time {
	return intent.CreatedAt.Add(IntentMaxRetryAge)
}

// RetryDeadline bounds a send at the database clock. A classified intent uses the earlier of
// its commit-age cutoff and key window where age applies. A native deliberate first try starting
// inside its first day uses that day's end, and starting afterward uses the original key window.
// An intent without a selected class uses the deadlines of older readers.
func (intent DeliveryIntent) RetryDeadline(attemptCreatedAt, now time.Time) time.Time {
	window := intent.WindowBound(attemptCreatedAt)
	day := intent.DayEnd()
	if intent.ControllerDelivery != "" {
		if (intent.RetryAgeApplies(intent.ControllerDelivery, attemptCreatedAt) ||
			(intent.FirstTriedAt == nil && !intent.hasRecordedFailure() && now.Before(day))) && day.Before(window) {
			return day
		}
		return window
	}
	firstTried := now
	if intent.FirstTriedAt != nil {
		firstTried = *intent.FirstTriedAt
	}
	if firstTried.Before(day) && day.Before(window) {
		return day
	}
	return window
}

// IntentMaxRetryAge bounds retries by the intent's commit.
const IntentMaxRetryAge = 24 * time.Hour

// IntentSendWindow limits retries of an identity that the listener may have already stored.
const IntentSendWindow = contracts.DeliveryDuplicateWindow

// The kinds of post a delivery intent delivers (DeliveryIntent.PostKind).
const (
	IntentPostComment   = "comment"
	IntentPostMessage   = "message"
	IntentPostBroadcast = "broadcast"
)

// Why a delivery intent's post goes to its addressee (DeliveryIntent.Reason): a comment's mention,
// a direct message to a session or a role, one recipient's copy of a broadcast, and the automatic
// first message of a Search capture, which the relay does not send to a controller.
const (
	IntentReasonMention      = "mention"
	IntentReasonDirect       = "direct"
	IntentReasonBroadcast    = "broadcast"
	IntentReasonSearchIntake = "search-intake"
)

type intentActorClass struct {
	kind  string
	class string
}

var addressedIntentActorClasses = []intentActorClass{
	{"user", contracts.ControllerDeliveryDeliberate},
	{"session", contracts.ControllerDeliveryDeliberate},
	{"system", contracts.ControllerDeliveryRoutine},
}

var intentDeliveryRules = [...]struct {
	postKind string
	reason   string
	class    string
	actors   []intentActorClass
}{
	{IntentPostMessage, IntentReasonSearchIntake, contracts.ControllerDeliverySearch, nil},
	{IntentPostMessage, IntentReasonDirect, "", addressedIntentActorClasses},
	{IntentPostComment, IntentReasonMention, "", addressedIntentActorClasses},
	{IntentPostBroadcast, IntentReasonBroadcast, "", []intentActorClass{
		{"user", contracts.ControllerDeliveryDeliberate},
		{"session", contracts.ControllerDeliveryDeliberate},
	}},
}

// ClassifyIntentDelivery returns the class the relay may send, or empty for an unknown combination.
func ClassifyIntentDelivery(intent DeliveryIntent, actor Actor) string {
	for _, rule := range intentDeliveryRules {
		if intent.PostKind != rule.postKind || intent.Reason != rule.reason {
			continue
		}
		if rule.class != "" {
			return rule.class
		}
		for _, allowed := range rule.actors {
			if actor.Kind == allowed.kind {
				return allowed.class
			}
		}
	}
	return ""
}

// IntentDeliveryClassSQL classifies a delivery_intents row for ordering using the relay's
// exact attempt requester when present and the post author otherwise. The relay checks its
// authoritative actor again at send time.
// The comment relay treats a JSON null requester as absent. The message relay does so only for SQL NULL.
func IntentDeliveryClassSQL(row string) string {
	var sql strings.Builder
	sql.WriteString("(case")
	for _, rule := range intentDeliveryRules {
		fmt.Fprintf(&sql, " when %s.post_kind = '%s' and %s.reason = '%s' then ", row, rule.postKind, row, rule.reason)
		if rule.class != "" {
			fmt.Fprintf(&sql, "'%s'", rule.class)
			continue
		}
		sql.WriteString("case ")
		sql.WriteString(intentActorKindSQL(row, rule.postKind))
		for _, actor := range rule.actors {
			fmt.Fprintf(&sql, " when '%s' then '%s'", actor.kind, actor.class)
		}
		sql.WriteString(" else '' end")
	}
	sql.WriteString(" else '' end)")
	return sql.String()
}

func intentActorKindSQL(row, postKind string) string {
	if postKind == IntentPostComment {
		return fmt.Sprintf(`(
			select coalesce(nullif(a.requested_by, 'null'::jsonb), p.author) ->> 'kind'
			from comment_deliveries a join comments p on p.id = a.comment_id
			where a.comment_id = %[1]s.post_id and a.target = %[1]s.target and a.attempt = %[1]s.attempt
		)`, row)
	}
	return fmt.Sprintf(`(
		select coalesce(a.requested_by, p.author) ->> 'kind'
		from message_deliveries a join messages p on p.id = a.message_id
		where a.message_id = %[1]s.post_id and a.attempt = %[1]s.attempt
	)`, row)
}

// SearchIntakeRelayTokenPrefix starts the outbox hold token of a relay that reads
// IntentReasonSearchIntake; the database refuses a search intake while no such relay holds the
// outbox, and an older relay's hold while one is pending.
const SearchIntakeRelayTokenPrefix = "search-intake-v1:"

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
// checks of delivery_intents allow (migration 20261222210717_delivery_intents), which store's
// TestEveryEnumerationCheckMatchesItsGoSet holds to these sets.
var (
	IntentPostKinds = []string{IntentPostComment, IntentPostMessage, IntentPostBroadcast}
	IntentReasons   = []string{IntentReasonMention, IntentReasonDirect, IntentReasonBroadcast, IntentReasonSearchIntake}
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
// tries again. When Settled and Retry are both false, the intent is left pending without counting a
// failure: another sender holds its attempt, such as one that claimed it after a lapse.
// LeftToLaterRelease means that a later release took the attempt, or it changed hands before the
// send, whoever took it.
// SendWindowClosed leaves the outcome unknown and allows subsequent sends to go ahead.
//
// AwaitsRoleService says of a retry that no message left: the role service did not take it, or the
// send window passed before publication. The carrying event backs off and counts another attempt.
type IntentOutcome struct {
	LeftToLaterRelease bool
	SendWindowClosed   bool

	Unsent bool

	Settled           bool
	State             string
	Retry             bool
	Error             string
	AwaitsRoleService bool
}

// IntentOrderChanged leaves the attempt pending for the outbox to select under Class.
// The relay made no send and its old ordering lane can continue.
type IntentOrderChanged struct {
	Class string
}

func (e *IntentOrderChanged) Error() string {
	return fmt.Sprintf("delivery intent now reads as class %q", e.Class)
}

// ErrEarlierDeliberateIntent leaves this intent pending behind a predecessor missing from its turn.
var ErrEarlierDeliberateIntent = errors.New("an earlier deliberate delivery intent still holds this recipient")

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
	intentID string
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

// NewIntentSendTurn associates a turn with the intent the outbox put in that lane.
func NewIntentSendTurn(after *SendTurn, intentID string) *SendTurn {
	turn := NewSendTurn(after)
	turn.intentID = intentID
	return turn
}

// EarlierIntentIDs returns the predecessors whose sends Await already orders before this turn.
func (t *SendTurn) EarlierIntentIDs() []string {
	if t == nil {
		return nil
	}
	var ids []string
	for before := t.after; before != nil; before = before.after {
		if before.intentID != "" {
			ids = append(ids, before.intentID)
		}
	}
	return ids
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
