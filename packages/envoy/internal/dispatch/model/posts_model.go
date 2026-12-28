package model

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RoleUndeliveredEventType is the event Dispatch's outbox appends on an event's own owner when its
// copy for a role reached no session: every copy the outbox kept for the role on the role's kept
// lane ended its hour with no session holding the role (RoleUndeliveredExpired), or Envoy no longer
// held the last copy to keep it again (RoleUndeliveredCopyGone). The outbox writes it as a system
// actor, so it wakes no route and reaches no role (events.Broker.Notify); a person reads it in the
// owner's history, and a session that follows the owner's topic is sent it.
const RoleUndeliveredEventType = "role.undelivered"

// SystemMessage is a message Dispatch itself writes on an issue, as one of its own system actors
// (api.Background.PostSystemMessage): ID is the id it is stored under, which its writer chooses so
// that a post made again writes no second message, IssueKey the issue it is posted on, and Body
// its markdown. Dispatch's outbox posts the message that names the events a role did not take
// with it.
type SystemMessage struct {
	ID       string
	IssueKey string
	Body     string
}

// The reasons a role.undelivered event gives (RoleUndeliveredEventPayload.Reason).
const (
	// RoleUndeliveredExpired: each of the copy's keeps ended its hour with no session taking it.
	RoleUndeliveredExpired = "expired"
	// RoleUndeliveredCopyGone: the stream no longer held the copy that expired - its retention
	// passed it, or a stream created again since holds another message at its sequence - so the
	// outbox had nothing to keep again.
	RoleUndeliveredCopyGone = "copy_gone"
)

// RoleUndeliveredReasons are the reasons an undelivered role copy may be recorded.
var RoleUndeliveredReasons = []string{RoleUndeliveredExpired, RoleUndeliveredCopyGone}

// RoleUndeliveredEventPayload is the payload of role.undelivered (RoleUndeliveredEventType): the
// event whose copy reached no session (EventID, EventType), the role it was routed to, how many
// times its copy was kept on the role's kept lane, when the last copy was kept and when Envoy
// dropped it, and why the outbox stopped.
type RoleUndeliveredEventPayload struct {
	EventID   int64     `json:"event_id"`
	EventType string    `json:"event_type"`
	Role      string    `json:"role"`
	Keeps     int       `json:"keeps"`
	KeptAt    time.Time `json:"kept_at"`
	DroppedAt time.Time `json:"dropped_at"`
	Reason    string    `json:"reason"`
}

// ThreadFollowerEventPayload is the payload of thread.follower_added and thread.follower_removed:
// which session joined or left which comment thread, named by its root comment, and who did it.
// The types are not comment.* ones: every reader of a comment.* event reads a comment's own
// fields from it (its id and body), and this names a thread and a session.
type ThreadFollowerEventPayload struct {
	CommentID string `json:"comment_id"`
	SessionID string `json:"session_id"`
	By        Actor  `json:"by"`
}

// MyReplySession is the agent session an Agent row's thread was sent to: the session's id and the
// name Dispatch knows it by (its newest stamped session title, or the id when it has stamped
// none).
type MyReplySession struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// IsCommandLine reports whether the first character marks a slash or bang command.
func IsCommandLine(body string) bool {
	return len(body) != 0 && (body[0] == '/' || body[0] == '!')
}

// CommentMentionIdempotencyKey is the idempotency key every send of a comment's mention of target
// goes under, <comment>:<target>:<mention mode>. mentionMode is the mode the comment recorded on
// that mention (comment_mentions.delivery), never the mode of the attempt being sent: the
// mention's first attempt is opened in it (writeComment in internal/dispatch/api), so this is
// one key per mention, the same for its automatic send, for the delivery sweep's resend and for a
// dashboard Retry in any mode. Whichever copy reaches the recipient second therefore repeats the
// key of the one that landed and is recognised as the repeat it is (DELIVERY_DUPLICATE_WINDOW_MS
// in packages/contracts). An attempt a Retry overtook is sent after that Retry whenever the Retry
// failed (MentionAttemptStandsSQL), and a Retry recorded failed may still have reached the session
// - a receipt timeout says so itself - so one key per mention is what makes that send safe: the
// session keeps one copy whichever of the two arrives first. The consequence is that a Retry in
// any mode of a mention whose earlier attempt reached the session is recorded duplicate and
// delivers nothing. The API sends the mention under it, and the outbox keys the copy it publishes
// to a session whose mention failed by the same send's dedupe key (contracts.AgentSendDedupeKey).
func CommentMentionIdempotencyKey(commentID, target, mentionMode string) string {
	return commentID + ":" + target + ":" + mentionMode
}

// MessageIdempotencyKey is the idempotency key every send of a targeted message's attempt goes
// under, <message>:<mode>. It is scoped to the message and the mode and stable across every
// attempt of that pair, so a retry of a send that already landed repeats the key of the one that
// landed and is recognised as the repeat it is (DELIVERY_DUPLICATE_WINDOW_MS in
// packages/contracts); the listener scopes it further by recipient, which is what lets a role's
// new holder still be reached. A direct message's writer, a broadcast copy's, a Retry's and the
// outbox's adoption of an attempt an older build left all spell it through this one function, as
// D2 asks of them (dispatch://INFRA-7343, plan v9).
func MessageIdempotencyKey(messageID, mode string) string {
	return messageID + ":" + mode
}

// DeliveryClaimLapse is the lease on a pending delivery attempt (a comment_deliveries or
// message_deliveries row): a sender's claim older than this was left by a sender that never came
// back, since a send is bounded by the listener client's own window and the short transaction that
// records its outcome. The API's writers and claim transactions, its relay, and the outbox's
// mention rule read it through the delivery predicates below, so they agree on it: each predicate
// reads it as DeliveryClaimLapseInterval. Go-side reads of the lease - the outbox's renewal of the
// claims of pending intents (intentClaimRenewEvery, a sixth of it) and its unnamedForwardBound -
// read this constant itself.
const DeliveryClaimLapse = time.Minute

// DeliveryClaimLapseSetting is the database setting DeliveryClaimLapseInterval reads first.
const DeliveryClaimLapseSetting = "dispatch.delivery_claim_lapse"

// DeliveryClaimLapseInterval is the claim lease as a Postgres interval, for SQL that compares a
// delivery's claimed_at or created_at against now(): the setting DeliveryClaimLapseSetting where
// the session carries one, else DeliveryClaimLapse in whole seconds. No deployment sets
// DeliveryClaimLapseSetting, so production judges every claim on DeliveryClaimLapse. A test sets
// it for the connections of a database it owns, as the window its rows are judged in: a claim the
// product wrote in the past stays live through that window, and an attempt aged past it is owed.
// It is one parenthesized expression, so it stands wherever an interval literal may.
var DeliveryClaimLapseInterval = fmt.Sprintf(
	"(coalesce(nullif(current_setting('%s', true), '')::interval, interval '%d seconds'))",
	DeliveryClaimLapseSetting, int64(DeliveryClaimLapse/time.Second))

// The four states a delivery attempt row and its receipt carry (migration 20261114081434),
// which CommentDelivery.State and MessageDelivery.State document. `pending` is the row a claim
// transaction commits before its send; `sent` and `queued` are both "the listener took it", and
// `failed` is everything else. They differ in one thing: a sent message is with a running
// session now, and a queued one waits in that session's own consumer until it runs again,
// within the 72 hours the stream keeps it. Every reader that asks whether the listener took a
// message counts the two alike - the outbox publishes no second copy of a comment
// (outbox.mentionDeliveryQuery), a later attempt that took the comment supersedes an earlier one
// (MentionAttemptDeliveredLaterSQL), the delivery sweep resumes neither and settles neither
// failed, the session's answers list holds both (sessionanswers.query), and the session may
// accept either as its own turn (api.acceptDelivery).
const (
	DeliveryStatePending = "pending"
	DeliveryStateSent    = "sent"
	DeliveryStateQueued  = "queued"
	DeliveryStateFailed  = "failed"
)

// MessageSupersededByModeChange is the error of a message's attempt that a Retry in another mode
// superseded, in its row and in its message.delivery receipt: the message is still on its way, by a
// later attempt, where every other failure ends its delivery (sessionanswers.pendingIntents). Two
// builds serve one store while a release rolls, so its words are a stored format.
const MessageSupersededByModeChange = "superseded by a retry in another mode; it may already have been delivered"

// DeliveryStates are the states a comment or message delivery attempt may hold.
var DeliveryStates = []string{DeliveryStatePending, DeliveryStateSent, DeliveryStateQueued, DeliveryStateFailed}

// MentionSweepWindow is how far back the delivery sweep resumes an owed mention attempt
// (OwedMentionAttemptSQL): the window in which a repeat of a send is still recognised as a
// duplicate (contracts.DeliveryDuplicateWindow), so a resend of one that did land is dropped
// rather than delivered twice. Past it the sweep sends nothing, and the outbox counts the attempt
// abandoned as soon as no sender holds it (MentionAbandonedSQL) and resumed while one does
// (MentionResumedSQL): either way it waits on it no longer.
const MentionSweepWindow = contracts.DeliveryDuplicateWindow

// MentionSweepWindowInterval is MentionSweepWindow as a Postgres interval literal in whole
// seconds.
var MentionSweepWindowInterval = fmt.Sprintf("interval '%d seconds'", int64(MentionSweepWindow/time.Second))

// DeliveryClaimFreeSQL is true of a delivery attempt no sender holds: never claimed, or claimed
// more than DeliveryClaimLapse ago. The API's claim transactions take a pending attempt that reads
// so, a comment mention's and a targeted message's alike.
var DeliveryClaimFreeSQL = `(claimed_at is null or claimed_at < now() - ` + DeliveryClaimLapseInterval + `)`

// DeliveryClaimSinceSQL is true of a delivery attempt whose claim was written by the holder of the
// claim param names: the row was claimed no earlier than param and less than DeliveryClaimLapse
// after it. A claim only moves forward, and another sender takes one only once the claim on the
// row has lapsed (DeliveryClaimFreeSQL), so the claim it writes is more than a lease past every
// claim the row carried before it, param among them. A claim inside the lease after param is
// therefore its holder's own, whether or not param is still live. The delivery sweep's settle of
// a superseded attempt reads it beside DeliveryClaimFreeSQL (supersedeCommentDelivery in
// internal/dispatch/api), with the claim it recorded as param.
func DeliveryClaimSinceSQL(param string) string {
	return `(claimed_at >= ` + param + ` and claimed_at < ` + param + ` + ` + DeliveryClaimLapseInterval + `)`
}

func mentionLaterAttemptSQL(row, condition string) string {
	return `(exists (select 1 from comment_deliveries later
		where later.comment_id = ` + row + `.comment_id and later.target = ` + row + `.target
		  and later.attempt > ` + row + `.attempt and ` + condition + `))`
}

// MentionAttemptStandsSQL is true of the comment_deliveries row named row when no later attempt
// of its (comment, target) stands in its place: every later attempt failed, or there is none. A
// retry from the card opens a later attempt beside this one, and a retry recorded failed is an
// outcome unknown rather than one that delivered nothing: a receipt timeout says the message may
// already have been delivered (contracts.ReceiptTimeoutCause), and a reply callback can fail an
// attempt whose frame the session plainly received (replyComment in internal/dispatch/api). The
// mention is this attempt's to send again all the same - the sweep owes it
// (OwedMentionAttemptSQL), a sender bound to it sends it, and the outbox waits on it as the
// mention's (MentionAttemptIsTheMentionsSQL) - because every attempt of one mention sends under
// the mention's one idempotency key (CommentMentionIdempotencyKey), whatever mode the attempt
// itself went in: should that failed later attempt have landed, this send repeats its key and
// the recipient's host drops it. Only a later attempt that delivered the comment takes the send
// over for good (MentionAttemptDeliveredLaterSQL); while a later attempt is still pending
// neither is settled, and the attempt it overtook is left pending for whichever of the two
// outcomes follows (claimCommentDeliveryAttempt in internal/dispatch/api).
func MentionAttemptStandsSQL(row string) string {
	return `(not ` + mentionLaterAttemptSQL(row, `later.state <> 'failed'`) + `)`
}

// MentionAttemptDeliveredLaterSQL is true of the comment_deliveries row named row when the
// listener took a later attempt of its (comment, target) - sent, or queued for a session that is
// not running: that attempt handed the recipient the comment, so this one is superseded and
// nothing may send it. Whichever of the two senders comes second settles it
// (supersedeCommentDelivery in internal/dispatch/api), and the delivery sweep settles every such
// attempt left pending and claim-free (settleSupersededMentions), so none stays pending for good.
func MentionAttemptDeliveredLaterSQL(row string) string {
	return mentionLaterAttemptSQL(row, `later.state in `+DeliveryTakenStatesSQL)
}

// MentionAttemptIsTheMentionsSQL is true of a pending attempt the delivery sweep owes, or will owe
// once its first minute passes: one no later attempt stands in the place of
// (MentionAttemptStandsSQL), created within MentionSweepWindow. Its send is the mention's, live or
// resumed, so the outbox holds the mentioned session's copy back from the comment's own event and
// keeps it as a comment_fallback_copies row instead.
func MentionAttemptIsTheMentionsSQL(row string) string {
	return `(` + MentionAttemptStandsSQL(row) + ` and ` + row + `.created_at > now() - ` + MentionSweepWindowInterval + `)`
}

// DeliveryClaimFreeRowSQL is DeliveryClaimFreeSQL over the row named row, for a predicate that
// reads the attempts of the same target beside it and so must qualify its columns.
func DeliveryClaimFreeRowSQL(row string) string {
	return `(` + row + `.claimed_at is null or ` + row + `.claimed_at < now() - ` + DeliveryClaimLapseInterval + `)`
}

// OwedMessageAttemptSQL is true of an owed attempt of a targeted message, read as the row named
// row, with windowSeconds the statement's parameter holding contracts.DeliveryDuplicateWindow in
// seconds: its message's latest attempt, pending, held by no sender, opened more than
// DeliveryClaimLapse ago and less than that duplicate window ago. The delivery sweep's reads, the
// outbox's adoption of an attempt a build before the delivery intents left, and the test that
// reads what an older build's sweep would take all spell it here, so none of them can come to a
// different answer about which attempt is owed (dispatch://INFRA-7343).
func OwedMessageAttemptSQL(row, windowSeconds string) string {
	return `(` + row + `.state = 'pending' and ` + DeliveryClaimFreeRowSQL(row) + `
			  and ` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval + `
			  and ` + row + `.created_at > now() - make_interval(secs => ` + windowSeconds + `)
			  and ` + row + `.attempt = (select max(attempt) from message_deliveries l where l.message_id = ` + row + `.message_id))`
}

func mentionAttemptPastClaimLapseSQL(row string) string {
	return `(` + MentionAttemptIsTheMentionsSQL(row) +
		` and ` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval + `)`
}

// OwedMentionAttemptSQL is true of a pending attempt the relay sends now: the mention's, created
// at least DeliveryClaimLapse ago (mentionAttemptPastClaimLapseSQL), and held by no sender, so an
// attempt its own process opened is left to that process for its first minute. An attempt a build
// before the delivery intents left with no intent of its own is adopted by the outbox's intent
// pass, which gives it the intent the relay sends it under (adoptOldBuildAttempts in
// internal/dispatch/outbox); the delivery sweep's settle passes read it too, and the outbox counts
// it resumed beside every other pending attempt past that same lease that is not abandoned, which
// it cannot tell from it (MentionResumedSQL).
func OwedMentionAttemptSQL(row string) string {
	return `(` + mentionAttemptPastClaimLapseSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

// OwnerlessCommentSQL is true of the comments row named alias when it has no issue and no
// document: a post a later release writes to one session, which this build answers no comment route
// of, resolves no node of and sends no comment attempt or intent of (a carried direct message's own
// message attempt that no comment intent names stays this build's to send). Each Dispatch statement
// that tells such a comment apart spells it here, so none of them can come to a different answer.
func OwnerlessCommentSQL(alias string) string {
	return `(` + alias + `.issue_key is null and ` + alias + `.artifact_id is null)`
}

// LaterReleasePostSQL is true of the comment id names when the later release wrote it: a comment
// with no issue and no document, which is a direct post, or a post that is a comment and a message
// of one id with no comment.created of its own, which is a message that release carried into
// comments. A post that release writes in a thread it moved onto an issue or a document has its
// comment.created, so this build relays its comment intent as one of its own.
//
// Its arm of a carried post is true of any id that a messages row holds and that no
// comment.created names, and every message of this build has no comment.created, so a caller
// applies it to a comment only: the expiry pass never tells apart a kept-expiry notice that names a
// message (internal/dispatch/outbox, settleKeptDelivery), and the prune deletes a
// kept_delivery_expiries row of post kind message at the bound whatever its post
// (internal/dispatch/outbox, pruneKeptDeliveryExpiries).
//
// The prune keeps a kept_delivery_expiries row of post kind comment whose post this is true of
// past the row's retention: the expiry pass records there, with no owner lock and no settle, the
// end of that post's kept copy, which the later release reads to settle the attempts the copy
// carried (internal/dispatch/outbox, settleKeptDelivery and pruneKeptDeliveryExpiries), so a
// rollback that leaves no process of that release for longer loses no record.
func LaterReleasePostSQL(id string) string {
	return `(coalesce((select ` + OwnerlessCommentSQL("later_post") + `
			from comments later_post where later_post.id = ` + id + `), false)
		or (coalesce((select true from messages later_message where later_message.id = ` + id + `), false)
			and coalesce((select false from events later_event
				where later_event.type = 'comment.created' and later_event.payload ->> 'id' = (` + id + `)::text
				limit 1), true)))`
}

const (
	commentIntentKindsSQL = `('comment')`
	messageIntentKindsSQL = `('message', 'broadcast')`
)

func intentNamesSQL(kinds, post, target, attempt string) string {
	return `coalesce((select true from delivery_intents later_intent
		where later_intent.post_kind in ` + kinds + ` and later_intent.post_id = ` + post + `
		  and later_intent.target = ` + target + ` and later_intent.attempt = ` + attempt + ` limit 1), false)`
}

// LaterReleaseIntentSQL is true of the delivery_intents row named row when it is a comment intent
// of a post the later release wrote (LaterReleasePostSQL), or an intent whose attempt an intent of
// the post's other side names (intentNamesSQL): an intent names an attempt only where post, target
// and attempt number all match, a message attempt's target being its message's. That is a message or
// broadcast intent whose attempt a comment intent names, which a Retry of this build in the
// attempt's own mode commits over a pending attempt of that release, and a comment intent whose
// attempt a message or broadcast intent names, which that release's Retry commits over its mirror
// of an attempt of this build. Such an attempt is that release's to send, so this build relays
// neither intent of the pair.
//
// An intent this is true of still makes its event one with intents, and its target still decides
// the event's copies: the publisher adds no relay destination for it (internal/dispatch/outbox,
// selectEventDestinations), and leaves a copy bound for its attempt's addressee to that release
// (LaterReleaseSendsAloneSQL). No copy waits on that attempt or is kept as a fallback copy, and
// an owed delivery supplies no historical delivered key.
func LaterReleaseIntentSQL(row string) string {
	return `((` + row + `.post_kind in ` + commentIntentKindsSQL + ` and (` + LaterReleasePostSQL(row+`.post_id`) + `
			or ` + intentNamesSQL(messageIntentKindsSQL, row+`.post_id`, row+`.target`, row+`.attempt`) + `))
		or (` + row + `.post_kind in ` + messageIntentKindsSQL + ` and ` + intentNamesSQL(commentIntentKindsSQL, row+`.post_id`, row+`.target`, row+`.attempt`) + `))`
}

// LaterReleaseCommentAttemptSQL is true of the comment_deliveries row named row when its comment
// is a post the later release wrote (LaterReleasePostSQL), or when a message or broadcast intent
// names its attempt (intentNamesSQL): that release mirrors an attempt of a message of this build
// to the comment side, and this build's message relay sends it under that intent.
func LaterReleaseCommentAttemptSQL(row string) string {
	return `(` + LaterReleasePostSQL(row+`.comment_id`) + `
		or ` + intentNamesSQL(messageIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `)`
}

// LaterReleaseMessageAttemptSQL is true of the message_deliveries row named row when a comment
// intent names its attempt (intentNamesSQL), whether or not its claim has lapsed. A message with no
// target names no comment intent's attempt.
func LaterReleaseMessageAttemptSQL(row string) string {
	return intentNamesSQL(commentIntentKindsSQL, row+`.message_id`,
		`(select later_message.target from messages later_message where later_message.id = `+row+`.message_id)`, row+`.attempt`)
}

// LaterReleaseSendsAloneSQL is true of the pending comment_deliveries row named row that only the
// later release will send: an attempt of a post that release wrote (LaterReleasePostSQL), except
// a mirror of a message attempt this build owns, or an attempt that both kinds of intent name.
// A message attempt with no comment intent stays this build's before and after adoption. For an
// attempt that release 1 alone owes, this build sends no copy when the recipient it chooses is that
// addressee and waits on none; it records no historical delivery or dedupe key for that pending
// attempt. A copy it already kept for a role, or handed to the role's holder, goes on as it was
// kept, also to that session.
// An unpinned role attempt decides only its resolved holder's copy, or its own unclaimed role's
// keep. Actual sent and failed attempts keep their rules.
func LaterReleaseSendsAloneSQL(row string) string {
	return `(` + row + `.state = 'pending' and ((` + LaterReleasePostSQL(row+`.comment_id`) + `
		and not (not ` + intentNamesSQL(commentIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `
			and exists (select 1 from messages base_message
				join message_deliveries base_attempt on base_attempt.message_id = base_message.id
				where base_message.id = ` + row + `.comment_id and base_message.target = ` + row + `.target
				  and base_attempt.attempt = ` + row + `.attempt)))
		or (` + intentNamesSQL(messageIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `
			and ` + intentNamesSQL(commentIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `)))`
}

// MentionResumedSQL is true of a pending mention attempt the outbox waits for no longer: it was
// created more than DeliveryClaimLapse ago - the lease an attempt is left to the process that
// opened it for - and is not abandoned (MentionAbandonedSQL). That is one of three sends the
// outbox cannot tell apart: the mention's own, held by no sender, which the relay sends once the
// intent pass has adopted it (OwedMentionAttemptSQL) under the mention's one idempotency key,
// which the listener drops as a repeat when an earlier send landed; one a sender holds still, a
// send queued behind a lane held longer than a lease, whose claim its process writes again every
// mentionClaimRefresh; and one a later attempt overtook while its sender held it, which that
// sender sends when its lane reaches it - a later attempt that failed may have landed, and this
// send repeats its key if it did, so this one stands (MentionAttemptStandsSQL) - or settles
// superseded, once a later attempt has been sent. The outbox waits for none of them, whoever
// holds the attempt and whether or not a retry overtook it: it holds that session's copy as a
// comment_fallback_copies row, which the fallback pass publishes should the send fail and settles
// with nothing sent once it lands.
func MentionResumedSQL(row string) string {
	return `(` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval +
		` and not ` + MentionAbandonedSQL(row) + `)`
}

// MentionAbandonedSQL is true of a pending mention attempt no send is coming for while it reads
// so, and that no sender holds: created more than MentionSweepWindow ago, or overtaken by a later
// attempt of the same target that did not fail (MentionAttemptStandsSQL), and claimed by nobody
// within DeliveryClaimLapse. The delivery sweep sends no such attempt; it settles the overtaken
// ones superseded once that later attempt has been sent (MentionAttemptDeliveredLaterSQL,
// settleSupersededMentions in internal/dispatch/api), and leaves the ones past the window. The
// outbox settles such an attempt failed before it publishes the copy in the mention's place; a
// claim that commits first leaves the attempt live until that claim lapses, so the sender and the
// outbox never both act on it.
//
// Reading abandoned is not final. The attempt a lane stood down from while a Retry of its mention
// was in flight (claimCommentDeliveryAttempt in internal/dispatch/api) is claim-free and
// overtaken, so it reads abandoned for as long as that Retry stays pending; once the Retry fails
// the attempt stands again and is the sweep's to send (OwedMentionAttemptSQL). Whichever comes
// first decides it: an outbox pass that settles it failed takes it from the sweep, and a sweep
// that sends it leaves the outbox nothing to settle.
func MentionAbandonedSQL(row string) string {
	return `(not ` + MentionAttemptIsTheMentionsSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

// MentionLiveSQL is true of a pending mention attempt whose send is live and the outbox still
// waits on: neither past the lease a send is waited out for (MentionResumedSQL) nor abandoned
// (MentionAbandonedSQL), which is to say created within DeliveryClaimLapse and claimed, or
// unclaimed and the mention's still. That is the mention's own attempt in the DeliveryClaimLapse
// after its comment committed - claimed, which the comment's write does as it commits the attempt
// beside its delivery intent and the outbox's claim renewal keeps doing while the intent is
// pending, or unclaimed, the shape of an attempt whose send an older build's sender refused - and,
// within that same lease, an attempt a later one overtook while a sender holds it. The outbox holds
// a mentioned session's copy back while
// its attempt is live, so that wait is bounded by the lease, whoever holds the attempt.
func MentionLiveSQL(row string) string {
	return `(not ` + MentionResumedSQL(row) + ` and not ` + MentionAbandonedSQL(row) + `)`
}

// OwedTopicFamily and OwedAnySession are the two words of events.owed_keys that name no subject:
// what an event still owes once the outbox's last record of it was written (recordBatch and
// owedKeys in internal/dispatch/outbox). OwedTopicFamily is a send to the event's owner's topic
// family, the notifications.dispatch. subjects of its issue, document or project, which reach
// every session that follows them. OwedAnySession is the session an event whose recipient read
// failed may still owe a copy, unnamed because the read that would name it did not answer. Every
// other word is a subject: notifications.agent.<session>, a send to that session, whichever form
// the copy goes on - a copy on Dispatch's form, notifications.dispatch.agent.<project>.<session>,
// is owed as notifications.agent.<session> - or a role's own topic (contracts.RoleTopicPrefix), a
// role route not reached yet, whatever session holds the role - the holder is read when a copy
// asks (MentionCopyRolesSQL), as the outbox reads it again at each batch, so a holder that changed
// between the record and the copy is the one asked about.
const (
	OwedTopicFamily = "topic-family"
	OwedAnySession  = "any-session"
)

const readByABatchSQL = `n.published_at is distinct from n.created_at and (n.payload ->> 'pending') is distinct from 'true'`

// MentionCopyHolderSQL reads the earlier event a copy of a mention waits behind before it reaches
// the session it is bound for - its id and its publish_error, the reason its last publish attempt
// failed - and no row while the copy waits for nothing. The copy is of the comment whose
// comment.created event's id is $1, and $2 is that session's key (the subject OwedTopicFamily's
// doc names). It waits while an earlier event of the same owner - an issue, a document or a
// project, spelled as the outbox orders an owner's events - is unpublished, is no pending
// subscription command, and still owes a send that session may take before the copy: one to the
// owner's topic family, which any session may follow and the outbox cannot know which do, one to
// that very key, or one to a session its failed recipient read did not name (OwedAnySession). The
// earliest such event is the one read. A role route an earlier event still owes holds the copy
// only when the role's holder is that session, which this statement cannot read:
// MentionCopyRuleSQL reads MentionCopyRolesSQL's rows for those routes beside it, in the same
// statement, when this one answers no row.
//
// What an earlier event owes is what the outbox's last record of it says (events.owed_keys), as
// its destinations stood when the batch that wrote it read them, and that record is trusted only
// while no event of the owner has been written since that read: events.owed_seq is the owner's
// last_seq the batch read beside them, and an owner whose last_seq is past it has had a write the
// record did not see. Every write that makes a session a destination of an owner's events - the
// issue's route, its claim, an ask's follower - appends an event of that owner in the same
// transaction, and an event write takes the owner's row before it draws its seq, so the owner's
// events commit in seq order and such a write always moves last_seq past every record made
// before it. A record older than the owner's newest event therefore holds the copy until a batch
// that read that event writes it again, whatever that write was and whether its own event is
// published yet: the comment's own event moves last_seq too, so a copy waits for a record made
// after its comment of each earlier event still unpublished. The newest event is read as the
// owner's newest that a batch has read or will read. Two kinds of event are neither: a pending
// subscription command (a subscription.remove_requested with `pending: true`, which only an
// earlier build writes), and an event stored as already published - a program's report of an
// unsubscribe, a message's withdrawal (events.Broker.QueueAppendWithLogins) - whose published_at
// is its created_at, both the now() of the transaction that appended it, where the outbox
// publishes an event in a later one. Such an event moves last_seq too, but makes no session a
// destination and no batch reads it, so counting it would hold a copy until the earlier event's
// own back-off ended (TestAPendingSubscriptionCommandLeavesAnEarlierEventsRecordCurrent). The
// record that writes owed_keys writes owed_seq beside it, under the same hold; a record that
// writes neither - one made after its process lost the publisher hold, or one of the release
// before this one - leaves both as they were, and the copy waits on them.
//
// An event the outbox has not recorded yet (owed_keys and owed_seq null) owes its topic family at
// least, the first destination of every event, so it holds every copy. It must: a new event has
// no record until the outbox's first batch of it, and a comment written directly after it would
// otherwise pass it, which is the case the order exists for. Null is also every event no record
// of this release has written, the release before it among them: such an event holds the copies
// of its owner's later comments until it is published or recorded again, as one that owes its
// topic family would.
//
// It is the order the outbox keeps for its own sends (planChains), asked by the two roads a
// mention's copy takes outside the outbox's chains: the relay's lane of delivery intents
// (relayIntentLane) and the outbox's fallback pass
// (decideFallbackCopy), each through copyrule.Holder and MentionCopyRuleSQL. The read walks the
// partial index events_outbox_owner, whose predicate the query's own clauses spell, so it reads
// the owner's unpublished events and no other, and the owner's newest seq backwards over its
// unique (owner, seq) index, once: the newest-seq subquery ends with offset 0, which keeps the
// planner from pulling it up into the filter on the earlier events, where it ran once for each of
// them and read the newest event's payload each time. The exhaustive model of this order
// (TestTheMentionCopyOrderModel in internal/dispatch/outbox) holds this rule, and
// TestTheModelsCopyRuleIsTheSQLRule runs both on the same rows, through copyrule.Holder. It is a
// constant so that a rule reading a statement's SQL can read it (the code-rule analyzer
// keyedwrite, internal/lint/keyedwrite).
const MentionCopyHolderSQL = `select k.id, k.publish_error
		from events c
		cross join lateral (
			select coalesce(
				(select n.seq from events n where n.issue_key = c.issue_key
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1),
				(select n.seq from events n where n.artifact_id = c.artifact_id
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1),
				(select n.seq from events n where n.project_key = c.project_key
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1)
			) as last_seq offset 0
		) o
		join events k on coalesce(k.issue_key, k.artifact_id::text, k.project_key) = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and (k.owed_keys is null
		       or k.owed_seq is null
		       or k.owed_seq < o.last_seq
		       or k.owed_keys && array['` + OwedTopicFamily + `', '` + OwedAnySession + `', $2::text]::text[])
		order by k.id
		limit 1`

// MentionCopyRolesSQL reads the role routes the earlier events of a comment's owner still owe:
// for each role topic one of them owes, that topic and the earliest such event, with its id and
// publish_error, the comment's comment.created event's id being $1. Its rows are the earlier
// events MentionCopyHolderSQL cannot judge: each holds a copy bound for the role's holder, and
// only the caller can read who that is now (copyrule.Holder's holds, which the relay's lane of
// delivery intents and the outbox's fallback pass each give it). It reads the same owner's
// unpublished events as MentionCopyHolderSQL, through events_outbox_owner, and answers no row -
// the usual case - when none of them owes a role route.
const MentionCopyRolesSQL = `select distinct on (owed.owed_key) owed.owed_key, k.id, k.publish_error
		from events c
		join events k on coalesce(k.issue_key, k.artifact_id::text, k.project_key) = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		cross join lateral unnest(k.owed_keys) as owed(owed_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and starts_with(owed.owed_key, '` + contracts.RoleTopicPrefix + `')
		order by owed.owed_key, k.id`

// MentionCopyRuleSQL is the copy rule as one statement, so in one snapshot: MentionCopyHolderSQL's
// row, with an empty role topic, and, only when that answers none, MentionCopyRolesSQL's rows, in
// role topic order. $1 and $2 are MentionCopyHolderSQL's. Read as two statements, a write between
// them could move what an earlier event owes from a role route the copy's session holds to that
// session's own key - a route moved to the session, which a batch then records - and the second
// statement would find no role owed while the first found no key: the copy would pass an event
// that each read alone holds it behind (TestTheCopyRuleReadsAnEarlierEventsRecordInOneSnapshot in
// internal/dispatch/outbox). Its one reader is copyrule.Holder, which both roads of a copy call
// (the code-rule analyzer copyrule, internal/lint/copyrule).
const MentionCopyRuleSQL = `with holder as materialized (` + MentionCopyHolderSQL + `)
	select ''::text as role_topic, id, publish_error from holder
	union all
	select owed_key, id, publish_error from (` + MentionCopyRolesSQL + `) roles
	where not exists (select 1 from holder)
	order by role_topic`

// MentionCopyHolder is the earlier event a copy of a mention waits behind (MentionCopyRuleSQL):
// its id, and why its last publish attempt failed, nil while none has.
type MentionCopyHolder struct {
	EventID      int64
	PublishError *string
}

// MentionCopyHeldWarnAfter is how long a copy of a mention waits behind an earlier event before
// the road that holds it logs one WARN naming the owner, that event and its last publish error.
// It is a claim lease (DeliveryClaimLapse), the longest the outbox waits on a live mention before
// it holds that mention's copy as a fallback row: a copy normally waits the milliseconds the
// outbox takes to publish an event, and one waiting a lease waits on an earlier event whose
// publish has failed, by then about six times on the outbox's back-off (retry.Delay).
const MentionCopyHeldWarnAfter = DeliveryClaimLapse

// MentionSession is the one session a mention attempt counts under, ok false when it counts under
// none: sessionID, the session the mention is pinned to ("" when it is pinned to none), or else
// the <id> of a session:<id> target - an unpinned mention whose lookup went unanswered, or one
// that failed before its sender resolved it - the one session that target can reach. An unpinned
// role:X counts under no session: only the listener knows its holder. MentionSessionSQL is the
// same rule over a comment_deliveries row.
func MentionSession(sessionID, target string) (string, bool) {
	if sessionID != "" {
		return sessionID, true
	}
	if id, ok := strings.CutPrefix(target, "session:"); ok && id != "" {
		return id, true
	}
	return "", false
}

// MentionSessionSQL is MentionSession over the comment_deliveries row named row - its alias, or
// the table's own name, as the mention predicates above take it - null when the attempt counts
// under no session (substr drops the 8 bytes of "session:").
func MentionSessionSQL(row string) string {
	return `coalesce(` + row + `.session_id, case when ` + row + `.target like 'session:%' then substr(` + row + `.target, 9) end)`
}

// CommentDeliveryEventPayload is the durable outcome of one mention delivery attempt.
type CommentDeliveryEventPayload struct {
	CommentID string  `json:"comment_id"`
	AskID     *string `json:"ask_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Duplicate bool    `json:"duplicate,omitempty"`
	Error     string  `json:"error,omitempty"`
	ReplyID   *string `json:"reply_id"`
}

// RenamedVersion is a document version the delete of a comment renamed
// (CommentEventPayload.RenamedVersion): its document, its number, and the name (Version.Summary)
// the delete gave it.
type RenamedVersion struct {
	ArtifactID string `json:"artifact_id"`
	Number     int    `json:"number"`
	Summary    string `json:"summary"`
}

// MessageDelivery records one attempt to reach a live agent with a targeted message.
type MessageDelivery struct {
	MessageID   string     `json:"message_id"`
	Attempt     int        `json:"attempt"`
	Delivery    string     `json:"delivery"`
	SessionID   string     `json:"session_id"`
	EnvelopeID  *string    `json:"envelope_id"`
	Duplicate   bool       `json:"duplicate"`
	State       string     `json:"state"`
	Error       *string    `json:"error"`
	ReplyID     *string    `json:"reply_id"`
	CreatedAt   time.Time  `json:"created_at"`
	RequestedBy *Actor     `json:"requested_by"`
	AcceptedAt  *time.Time `json:"accepted_at"`
	AcceptedAs  *string    `json:"accepted_as"`
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
}

const connectedOnlyMark = "connected_only"

// ConnectedOnlyMarks are the non-null markers for connected-only message delivery.
var ConnectedOnlyMarks = []string{connectedOnlyMark}

// ConnectedOnlySQL reads message_deliveries.connected_only as a bool, for a select list or a
// returning clause over that table.
const ConnectedOnlySQL = "(connected_only is not null)"

// ConnectedOnlyColumn is the message_deliveries.connected_only value a send that asked
// connectedOnly stores: connectedOnlyMark, or null.
func ConnectedOnlyColumn(connectedOnly bool) *string {
	if !connectedOnly {
		return nil
	}
	return new(connectedOnlyMark)
}

var ControllerFeedActor = Actor{Kind: "system", ID: "controller-feed"}

// ControllerFeedEventPayload records the destination and evidence before the issue graph can move.
type ControllerFeedEventPayload struct {
	Project string                 `json:"project"`
	Write   ControllerFeedWrite    `json:"write"`
	Changes []ControllerFeedChange `json:"changes"`
	Text    string                 `json:"text"`
}

type ControllerFeedWrite struct {
	EventType string `json:"event_type"`
	EventID   int64  `json:"event_id"`
	Actor     Actor  `json:"actor"`
}

type ControllerFeedChange struct {
	Kind     string  `json:"kind"`
	Issue    string  `json:"issue,omitempty"`
	Title    string  `json:"title,omitempty"`
	Priority string  `json:"priority,omitempty"`
	Field    string  `json:"field,omitempty"`
	Before   *string `json:"before,omitempty"`
	After    *string `json:"after,omitempty"`
}
