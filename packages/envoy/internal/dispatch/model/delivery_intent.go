package model

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// DeliveryIntent is one row of delivery_intents: one delivery of one post to one addressee, which
// the write that makes the delivery commits in its own transaction and the outbox's relay sends
// after the commit. It settles one attempt row, the one its post, target and attempt name
// (IntentAttemptSQL).
//
// EventID is nil only for an attempt that an older build left and whose event the relay did not find.
// EventOwner and EventSeq are the event's ordering key: the owner key that events.Broker locks, and
// the event's seq in that owner, 0 for an ownerless post's event, which its id orders.
//
// DedupeID is the idempotency key that every sender of the attempt row sends it under.
//
// ClaimedAt has the value of the attempt row's claimed_at while the relay holds the intent.
//
// FirstTriedAt is when the relay first tried the intent: the try that finds it null writes it right
// before its send, and an unsent try clears only the time that it wrote, while its publisher hold
// still stands. A try includes looking up the session, so one that the look-up's answer ends has a
// first try and no send. The listener's take-over window counts from it, since an intent held behind
// an earlier event of its owner is tried long after its creation.
//
// LastError is the text of the relay's last failed try, nil while none failed. In a role's intent that
// was tried, nil means that a send may have begun and nothing was recorded after it (rolesend.EarlierCause).
//
// HolderAtSend is who held the role of a post for a role when the relay last tried it, by the relay's own read
// before the send. It is empty where the read found nobody, and nil where the read had no answer, for a post to
// no role, and in a row of an older build. HolderEpochAtSend is the epoch of that session's claim, which tells one
// time that the session held the role from another, and nil where the read told none. A try whose answer was lost
// keeps both through the tries after it. They serve the decision on the comment's other copies alone: they give
// nobody the right to reply, and no answer names that session as a recipient.
//
// ControllerBound is what the write recorded for a session target: true when the session held a
// controller role at the write, or when nobody read the role claims for it (a failed read, or a row
// the release before this one wrote, which takes the column's default, true). A later try does not
// read the claims again, so a role that moves after the write leaves it as it is. A role target
// ignores it: its own name says whether it is a project's controller role.
//
// PastBound is no column of delivery_intents: the outbox reads it from the database's clock when it
// selects an intent (IntentBoundSQL), and the relay sets it where it cannot decode the intent's post,
// attempt or event IntentMaxRetryAge after its commit. The relay decides expiry (RetryDeadline) from
// the first-try time that its claim returns, since an unsent try may have cleared the time that the
// selection read.
type DeliveryIntent struct {
	ID                     string
	PostKind               string
	PostID                 string
	Target                 string
	Attempt                int
	EventID                *int64
	EventOwner             string
	EventSeq               int64
	EventCreatedAt         *time.Time
	Addressee              string
	Reason                 string
	Delivery               string
	ConnectedOnly          bool
	ControllerBound        bool
	DedupeID               string
	State                  string
	AttemptCount           int
	NextAttemptAt          *time.Time
	ClaimedAt              *time.Time
	FirstTriedAt           *time.Time
	LastError              *string
	HolderAtSend           *string
	HolderEpochAtSend      *int64
	CreatedAt              time.Time
	SettledAt              *time.Time
	PastBound              bool
	ControllerDelivery     string
	ControllerDeliveryRead bool
	OrderTurn              *SendTurn
}

// GivesUp reports PastBound; the relay confirms the bound against its claim before ending the intent.
func (intent DeliveryIntent) GivesUp() bool {
	return intent.PastBound
}

// PastRetryBound applies the same expiration rule as IntentPastBoundSQL at send time.
func (intent DeliveryIntent) PastRetryBound(now time.Time, class string, attemptCreatedAt time.Time) bool {
	if end, ok := intent.roleTriesEnd(class); ok {
		return !now.Before(end)
	}
	return !now.Before(intent.WindowBound(attemptCreatedAt)) ||
		(intent.RetryAgeApplies(class, attemptCreatedAt) && !now.Before(intent.DayEnd()))
}

// RetryAgeApplies reports whether commit age may end this delivery. An intent
// waiting for a role holder and a native deliberate intent first tried after
// its first day keep the original key window. A deliberate intent to a role
// other than a project's controller role, or to a session that the write did
// not bind (ControllerBound), keeps main's rule: age ends it only where its
// first try came inside its first day.
func (intent DeliveryIntent) RetryAgeApplies(class string, attemptCreatedAt time.Time) bool {
	if intent.WaitingForRole(class) {
		return false
	}
	if intent.OutsideControllerWait(class) {
		return intent.FirstTriedAt != nil && intent.FirstTriedAt.Before(intent.DayEnd())
	}
	return !intent.nativeDeliberate(class, attemptCreatedAt) ||
		(intent.hasRecordedFailure() && (intent.FirstTriedAt == nil || intent.FirstTriedAt.Before(intent.DayEnd())))
}

// OutsideControllerWait reports a deliberate delivery that no controller wait covers: one to a role
// other than a project's controller role, or to a session that the write did not bind
// (ControllerBound). It ends as the release before this one ends it: at its bound, with its last
// recorded failure where it has one.
func (intent DeliveryIntent) OutsideControllerWait(class string) bool {
	return class == contracts.ControllerDeliveryDeliberate && !intent.forController()
}

// MayWaitForRole reports whether a deliberate delivery to a project's controller role can wait
// for the role's next holder. A delivery to any other role does not wait.
func (intent DeliveryIntent) MayWaitForRole(class string) bool {
	return class == contracts.ControllerDeliveryDeliberate && !intent.ConnectedOnly && controllerRoleTarget.MatchString(intent.Target)
}

var controllerRoleTargetPattern = "^role:" + strings.Replace(contracts.ControllerRoleToken("\x00"), "\x00", "[^.*>]+", 1) + "$"

var controllerRoleTarget = regexp.MustCompile(controllerRoleTargetPattern)

func (intent DeliveryIntent) forController() bool {
	if strings.HasPrefix(intent.Target, "role:") {
		return controllerRoleTarget.MatchString(intent.Target)
	}
	return intent.ControllerBound
}

func intentForControllerSQL(row string) string {
	return fmt.Sprintf(`(case when %[1]s.target like 'role:%%' then %[1]s.target ~ '%[2]s' else %[1]s.controller_bound end)`,
		row, controllerRoleTargetPattern)
}

func (intent DeliveryIntent) keepsControllerWindow(class string) bool {
	return class == contracts.ControllerDeliveryDeliberate && intent.forController()
}

func keepsControllerWindowSQL(row string) string {
	return `(` + IntentDeliveryClassSQL(row) + ` = '` + contracts.ControllerDeliveryDeliberate + `' and ` + intentForControllerSQL(row) + `)`
}

func (intent DeliveryIntent) roleTriesEnd(class string) (time.Time, bool) {
	if intent.FirstTriedAt == nil || !strings.HasPrefix(intent.Target, "role:") || intent.keepsControllerWindow(class) {
		return time.Time{}, false
	}
	return intent.FirstTriedAt.Add(RoleMaxTryAge), true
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

// LastRetryFailureSQL is LastRetryFailure in SQL, of the text expression column: null where column is null.
func LastRetryFailureSQL(column string) string {
	return fmt.Sprintf(`(case when starts_with(%[1]s, '%[2]s') then substr(%[1]s, %[3]d) else %[1]s end)`,
		column, RoleVacancyRetryPrefix, len(RoleVacancyRetryPrefix)+1)
}

// HasUnconfirmedFirstTry reports a native deliberate intent with only a pre-send stamp.
func (intent DeliveryIntent) HasUnconfirmedFirstTry(attemptCreatedAt time.Time) bool {
	return intent.FirstTriedAt != nil && !intent.hasRecordedFailure() &&
		intent.nativeDeliberate(intent.ControllerDelivery, attemptCreatedAt)
}

func (intent DeliveryIntent) nativeDeliberate(class string, attemptCreatedAt time.Time) bool {
	return class == contracts.ControllerDeliveryDeliberate && intent.forController() &&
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
	return `coalesce(` + RoleTriesEndSQL(row) + ` <= now(), ` + fmt.Sprintf(`(
		least(%[1]s.created_at, %[5]s) <= now() - interval '%[6]d seconds'
		or (%[1]s.created_at <= now() - interval '%[2]d seconds'
		    and (%[3]s <> '%[4]s'
		         or (not %[9]s
		             and coalesce(%[1]s.first_tried_at < %[1]s.created_at + interval '%[2]d seconds', false))
		         or (%[9]s
		             and (%[1]s.connected_only or %[1]s.target not like 'role:%%'
		              or not coalesce(starts_with(%[1]s.last_error, '%[7]s') or strpos(%[1]s.last_error, '%[8]s') > 0, false))
		             and (coalesce(%[5]s < %[1]s.created_at, false)
		                  or ((%[1]s.attempt_count > 0
		                       or (%[1]s.first_tried_at is not null and nullif(%[1]s.last_error, '') is not null))
		                      and (%[1]s.first_tried_at is null
		                           or %[1]s.first_tried_at < %[1]s.created_at + interval '%[2]d seconds'))))))
	)`, row, IntentMaxRetryAge/time.Second, IntentDeliveryClassSQL(row), contracts.ControllerDeliveryDeliberate,
		attemptCreated, IntentSendWindow/time.Second, RoleVacancyRetryPrefix, legacyRoleNotKept, intentForControllerSQL(row)) + `)`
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

// RetryDeadline is intent's bound, with attemptCreatedAt its attempt row's creation and now the
// database's clock as a try reads it. A role intent with a recorded first try ends
// RoleMaxTryAge after that try, except deliberate mail to a project's controller role, which keeps
// the rules below. A classified intent uses the earlier of its commit-age cutoff and
// key window where age applies. A native deliberate first try starting inside its first day uses
// that day's end, and starting afterward uses the original key window. An intent without a
// selected class uses the deadlines of older readers: its first day (DayEnd) when first tried
// inside it and that precedes its window bound; otherwise WindowBound.
// A nil FirstTriedAt means the first try is now. The relay of a message meant only for a session
// running now ends it at the end of that day, tried or not (relayAttemptState.deadline in
// internal/dispatch/api): the longer window would send it to a session it no longer concerns.
// Pending at its bound, an intent settles failed without another send, tried or not. IntentBoundSQL
// is this rule on the database, without the earlier end of a message for a running session, which
// the relay alone knows.
func (intent DeliveryIntent) RetryDeadline(attemptCreatedAt, now time.Time) time.Time {
	if end, ok := intent.roleTriesEnd(intent.ControllerDelivery); ok {
		return end
	}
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

// DeliveryFrame is the frame a direct post or a mention goes to its session as: the post's event,
// and the delivery attempt that carries it, which tells the session how the post reached it.
type DeliveryFrame struct {
	Event    Event         `json:"event"`
	Delivery FrameDelivery `json:"delivery"`
}

// FrameDelivery is the delivery attempt a DeliveryFrame carries. The members stand in the order of
// their JSON names, which keeps a frame the same bytes in every release that sends it.
type FrameDelivery struct {
	Attempt   int    `json:"attempt"`
	CommentID string `json:"comment_id"`
	Mode      string `json:"mode"`
	Target    string `json:"target"`
}

// IntentMaxRetryAge bounds retries by the intent's commit.
const IntentMaxRetryAge = 24 * time.Hour

<<<<<<< HEAD
// IntentSendWindow limits retries of an identity that the listener may have already stored.
=======
// IntentSendWindow is how long after the earlier of an intent's commit and its attempt's creation
// the relay may send it at all (WindowBound): the stream's duplicate window, inside which the
// listener drops a repeat of the key. An intent no relay tried within its first IntentMaxRetryAge
// stays in the ordinary due read until then, because one can wait untried for longer than that
// while a process of the release before this one holds the outbox, and both releases bound their
// sends by this rule.
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
const IntentSendWindow = contracts.DeliveryDuplicateWindow

// RoleSendMargin is at least the longest time from a sender's check of RoleMaxTryAge to the moment when the
// stream holds what that check let go. Each sender proves at compile time that its own waits fit in it
// (internal/dispatch/envoy, internal/dispatch/outbox).
const RoleSendMargin = 30 * time.Second

// RoleMaxTryAge bounds the tries of a post or an event's copy for a role, from its first try. The stream drops a
// repeat of a key for contracts.DeliveryDuplicateWindow, and a try that it stored later would be a second copy.
// The texts that name the limit say that window.
const RoleMaxTryAge = contracts.DeliveryDuplicateWindow - RoleSendMargin

// IntentBoundSQL is RetryDeadline over the delivery_intents row named row as the database holds it,
// so an intent never tried has its window bound: the moment its relay gives it up. Its attempt's
// creation is read from comment_deliveries, which holds every attempt of every post kind (a
// message's and a broadcast copy's under its target, by the bridge). least passes over a null, so
// an attempt that is gone and a first try outside IntentMaxRetryAge shorten nothing.
func IntentBoundSQL(row string) string {
	day, window := secondsInterval(IntentMaxRetryAge), secondsInterval(IntentSendWindow)
	return `case when ` + row + `.target like 'role:%' and ` + row + `.first_tried_at is not null
		then ` + row + `.first_tried_at + ` + secondsInterval(RoleMaxTryAge) + `
		else least(` + row + `.created_at + ` + window + `,
		(select bound_attempt.created_at + ` + window + ` from comment_deliveries bound_attempt
		 where ` + IntentAttemptSQL(row, "bound_attempt") + `),
		case when ` + row + `.first_tried_at < ` + row + `.created_at + ` + day + ` then ` + row + `.created_at + ` + day + ` end) end`
}

// IntentAttemptSQL is whether the comment_deliveries row named attempt is the one the
// delivery_intents row named intent settles, whatever the intent's post kind: a message's attempt
// is its comment's at the message's target, under the same number. It names each kind, the first
// key of delivery_intents_attempt, so a read of an attempt's intents is a probe of that index.
func IntentAttemptSQL(intent, attempt string) string {
	return intent + `.post_kind in ('` + IntentPostComment + `', '` + IntentPostMessage + `', '` + IntentPostBroadcast + `') and ` +
		attempt + `.comment_id = ` + intent + `.post_id and ` + attempt + `.target = ` + intent + `.target and ` +
		attempt + `.attempt = ` + intent + `.attempt`
}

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

// IntentPostKinds is every post_kind that an intent of a comment can hold: IntentPostBroadcast on a
// post of a broadcast, and IntentPostMessage on a comment that a build before release 1 wrote as a
// message.
var IntentPostKinds = []string{IntentPostComment, IntentPostMessage, IntentPostBroadcast}

// DeliveryIntentInsertColumns is the delivery_intents column list every writer of an intent
// inserts: the six delivery writers of internal/dispatch/api and the outbox's adoption of an
// attempt a build before the delivery intents left. The remaining columns take their defaults -
// the row's id, its pending state, no try counted, no next attempt, no first try, no error and
// the transaction's now() as its creation (dispatch://INFRA-7343, plan v9 W2).
const DeliveryIntentInsertColumns = `post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at, controller_bound`

// EarlierControllerBoundSQL reads what the earliest earlier intent of the same post and target
// recorded as ControllerBound, with postKind, postID, target and attempt the SQL of the later
// intent's columns. It is null where no earlier intent exists.
func EarlierControllerBoundSQL(postKind, postID, target, attempt string) string {
	return fmt.Sprintf(`(select earlier.controller_bound from delivery_intents earlier
		where earlier.post_kind = %s and earlier.post_id = %s and earlier.target = %s and earlier.attempt < %s
		order by earlier.attempt limit 1)`, postKind, postID, target, attempt)
}

// DeliverySettledChannel is the Postgres LISTEN/NOTIFY channel the relay notifies at the end of
// its settle transaction with the settled intent's id, so requests waiting for a message create or
// a Retry to settle wake at once (dispatch://INFRA-7343, Decision 4).
const DeliverySettledChannel = "dispatch_delivery_settled"

// IntentOutcome is what one relay of one delivery intent ended in: the intent's state when the
// relay settled it (Settled true, State one of the settled Intent* constants), or a retryable
// failure (Retry true, Error the last error text) that the outbox backs the intent off for and
// tries again. When Settled and Retry are both false, the intent is left pending without counting a
<<<<<<< HEAD
// failure: another sender holds its attempt, such as one that claimed it after a lapse.
// LeftToLaterRelease means that a later release took the attempt, or it changed hands before the
// send, whoever took it.
// SendWindowClosed leaves the outcome unknown and allows subsequent sends to go ahead.
=======
// failure: another sender holds its attempt, such as one that claimed it after a lapse, before this
// relay's claim or between that claim and the send.
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
//
// AwaitsRoleService says that the role service did not take the message; SendWindowPassed says that
// the send limit passed before publication. The carrying event backs off and counts another attempt.
type IntentOutcome struct {
<<<<<<< HEAD
	LeftToLaterRelease bool
	SendWindowClosed   bool

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	Unsent bool

	Settled           bool
	State             string
	Retry             bool
	Error             string
	AwaitsRoleService bool
	SendWindowPassed  bool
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
// nothing; nil holds nothing, a relay a test runs with no outbox. OnDelivered hears the kind of each
// destination that a send of the relay reached. OnTakenByRoleService follows it where Envoy's role
// service took that send: its answer does not say when the bus acknowledged the copy.
//
// Guard is the outbox's guard against two of its relays of one intent at once: it reports
// whether no other relay of the outbox runs the intent, and answers the release of the take where
// none does. The relay of a pair's later intent takes the pair's first intent through it before
// it relays that one, as the outbox takes every intent it relays itself; nil takes every intent,
// a relay a test runs with no outbox.
//
// Deadline is when the hold ends, nil for a relay that a test runs with no outbox: a send that waited
// before it left reads it, and the relay answers ErrFencePassed where it had passed.
type Fence struct {
	FenceHooks
	Hold                 func(ctx context.Context, tx pgx.Tx) error
	OnDelivered          func(destination string)
	OnTakenByRoleService func()
	Guard                func(intent DeliveryIntent) (release func(), taken bool)
	Deadline             func() time.Time
	// OnAcknowledged takes the time from the relay's send to the answer that accepted it.
	OnAcknowledged func(roundTrip time.Duration)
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

// Take takes intent through f.Guard, and takes every intent where f has none.
func (f Fence) Take(intent DeliveryIntent) (release func(), taken bool) {
	if f.Guard == nil {
		return func() {}, true
	}
	return f.Guard(intent)
}

// Delivered calls f.OnDelivered, where it is set.
func (f Fence) Delivered(destination string) {
	if f.OnDelivered != nil {
		f.OnDelivered(destination)
	}
}

// Acknowledged calls f.OnAcknowledged, where it is set.
func (f Fence) Acknowledged(roundTrip time.Duration) {
	if f.OnAcknowledged != nil {
		f.OnAcknowledged(roundTrip)
	}
}

// TakenByRoleService calls f.OnTakenByRoleService, where it is set.
func (f Fence) TakenByRoleService() {
	if f.OnTakenByRoleService != nil {
		f.OnTakenByRoleService()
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

// ErrRelayUnsent marks an error a relay (RelayFunc) answers where nothing was sent: it called
// neither the listener nor the role service and queued nothing, or the role service answered that
// it made no send.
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
