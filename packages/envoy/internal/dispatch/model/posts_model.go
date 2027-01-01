package model

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RoleUndeliveredEventType is the event that Dispatch's outbox appended on an event's own owner in
// builds before the comment about an UndeliveredSend, when the event's copy for a role reached no
// session. No build appends one now. The histories still hold them, so each reader still reads
// them, and one that is not published yet still goes to its owner's topic and to no role.
const RoleUndeliveredEventType = "role.undelivered"

// SystemMessage is a message Dispatch itself writes on an issue, as one of its own system actors
// (api.Background.PostSystemMessage): ID is the id it is stored under, which its writer chooses so
// that a post made again writes no second message, IssueKey the issue it is posted on, and Body
// its markdown. Dispatch's outbox posts the message about the events that an older build noted as
// undelivered to a role with it.
type SystemMessage struct {
	ID       string
	IssueKey string
	Body     string
}

// RoleUndeliveredCopyGone is the reason (RoleUndeliveredEventPayload.Reason) of a role.undelivered
// event whose expired copy the stream no longer held: the builds that wrote these events kept the
// stored copy again and not the event, so they had nothing to keep again. The other reason that a
// stored event gives is "expired": each kept copy ended its hour with no session taking it.
const RoleUndeliveredCopyGone = "copy_gone"

// RoleUndeliveredEventPayload is the payload of role.undelivered (RoleUndeliveredEventType): the
// event whose copy reached no session (EventID, EventType), the role it was routed to, how many
// times its copy was kept on the role's kept lane, when the last copy was kept and when Envoy
// dropped it, and why the outbox stopped.
type RoleUndeliveredEventPayload struct {
	EventID       int64     `json:"event_id"`
	EventType     string    `json:"event_type"`
	Role          string    `json:"role"`
	Keeps         int       `json:"keeps"`
	KeptAt        time.Time `json:"kept_at"`
	DroppedAt     time.Time `json:"dropped_at"`
	Reason        string    `json:"reason"`
	EventProjects []string  `json:"event_projects,omitempty"`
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

// CommentMentionIdempotencyKey is the idempotency key every send of one attempt of a comment's
// mention of target goes under: <comment>:<target>:<mention mode> for attempt 1, and that with
// :<attempt> after it for each later one. mentionMode is the mode the comment recorded on that
// mention (comment_mentions.delivery), never the mode the attempt goes in. Whichever send of one
// attempt reaches the recipient second repeats the key of the one that landed and is recognised as
// the repeat it is (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts). A Retry opens an attempt
// of its own, so it goes out whatever became of the attempts before it, and a recipient that an
// earlier attempt reached is shown the comment again. The API sends the mention under it, and the
// outbox keys the copy it publishes to a session whose mention failed by that attempt's dedupe key
// (contracts.AgentSendDedupeKey).
func CommentMentionIdempotencyKey(commentID, target, mentionMode string, attempt int) string {
	key := commentID + ":" + target + ":" + mentionMode
	if attempt > 1 {
		key += ":" + strconv.Itoa(attempt)
	}
	return key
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
// reads it as DeliveryClaimLapseInterval. The outbox's renewal of the claims of pending intents
// (intentClaimRenewEvery, a sixth of it) reads this constant itself.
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
// (outbox.decidePostIntentCopy), a later attempt that took the comment supersedes an earlier one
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

// MentionSweepWindow is how far back the delivery sweep resumes an owed mention attempt
// (OwedMentionAttemptSQL) that no role's first try gives a limit of its own: the window in which a repeat of
// a send is still recognised as a duplicate (contracts.DeliveryDuplicateWindow), so a resend of one that did
// land is dropped rather than delivered twice. Past it the sweep sends nothing, and the attempt reads abandoned
// as soon as no sender holds it (MentionAbandonedSQL).
const MentionSweepWindow = contracts.DeliveryDuplicateWindow

// MentionSweepWindowInterval is MentionSweepWindow as a Postgres interval literal in whole
// seconds.
var MentionSweepWindowInterval = secondsInterval(MentionSweepWindow)

func secondsInterval(span time.Duration) string {
	return fmt.Sprintf("interval '%d seconds'", int64(span/time.Second))
}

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
	return mentionLaterAttemptOfSQL(row+`.comment_id`, row+`.target`, row+`.attempt`, condition)
}

func mentionLaterAttemptOfSQL(comment, target, attempt, condition string) string {
	return `(exists (select 1 from comment_deliveries later
		where later.comment_id = ` + comment + ` and later.target = ` + target + `
		  and later.attempt > ` + attempt + ` and ` + condition + `))`
}

// MentionAttemptStandsSQL is true of the comment_deliveries row named row when no later attempt
// of its (comment, target) stands in its place: every later attempt failed, or there is none. A
// retry from the card opens a later attempt beside this one, and a retry recorded failed is an
// outcome unknown rather than one that delivered nothing: a receipt timeout says the message may
// already have been delivered (contracts.ReceiptTimeoutCause), and a reply callback can fail an
// attempt whose frame the session plainly received (replyComment in internal/dispatch/api). The
// mention is this attempt's to send again all the same - the sweep owes it
// (OwedMentionAttemptSQL), a sender bound to it sends it, and the outbox waits on it as the
// mention's (MentionAttemptIsTheMentionsSQL) - because the comment may have reached nobody.
// Should that failed later attempt have landed, the recipient is shown the comment again. Only a
// later attempt that delivered the comment takes the send over for good
// (MentionAttemptDeliveredLaterSQL); while a later attempt is still pending neither is settled,
// and the attempt it overtook is left pending for whichever of the two outcomes follows
// (claimCommentDeliveryAttempt in internal/dispatch/api).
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
	return MentionDeliveredAfterSQL(row+`.comment_id`, row+`.target`, row+`.attempt`)
}

// MentionDeliveredAfterSQL is MentionAttemptDeliveredLaterSQL of the attempt that the SQL
// expressions comment, target and attempt name, for a row that is no comment_deliveries row, such
// as an attempt's intent.
func MentionDeliveredAfterSQL(comment, target, attempt string) string {
	return mentionLaterAttemptOfSQL(comment, target, attempt, `later.state in `+DeliveryTakenStatesSQL)
}

// MentionAttemptIsTheMentionsSQL is true of a pending attempt the delivery sweep owes, or will owe
// once its first minute passes: one no later attempt stands in the place of
// (MentionAttemptStandsSQL), inside the limit that the relay sends it by (DeliveryIntent.RetryDeadline):
// RoleMaxTryAge from the first try of a role's, and otherwise MentionSweepWindow from its creation.
func MentionAttemptIsTheMentionsSQL(row string) string {
	return `(` + MentionAttemptStandsSQL(row) + ` and coalesce((
		select ` + RoleTriesEndSQL("tried") + ` from delivery_intents tried
		where tried.post_kind = '` + IntentPostComment + `' and tried.post_id = ` + row + `.comment_id
		  and tried.target = ` + row + `.target and tried.attempt = ` + row + `.attempt
	), ` + row + `.created_at + ` + MentionSweepWindowInterval + `) > now())`
}

// RoleTriesEndSQL is when the tries of the post for a role in the delivery_intents row named row end, RoleMaxTryAge
// after the first one. It is null for a post that no try began for, and for one to no role.
func RoleTriesEndSQL(row string) string {
	return `(case when ` + row + `.target like 'role:%' then ` + row + `.first_tried_at + ` + secondsInterval(RoleMaxTryAge) + ` end)`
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
// internal/dispatch/outbox); the delivery sweep's settle passes read it too.
func OwedMentionAttemptSQL(row string) string {
	return `(` + mentionAttemptPastClaimLapseSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

// OwnerlessCommentSQL is true of the comments row named alias when it has no issue and no
// document: a post a later release writes to one session, which this build answers no comment route
// of and resolves no node of. Each Dispatch statement that tells such a comment apart spells it
// here, so none of them can come to a different answer.
func OwnerlessCommentSQL(alias string) string {
	return `(` + alias + `.issue_key is null and ` + alias + `.artifact_id is null)`
}

// MentionAbandonedSQL is true of a pending mention attempt no send is coming for while it reads
// so, and that no sender holds: past the limit that the relay sends it by (MentionAttemptIsTheMentionsSQL), or
// overtaken by a later attempt of the same target that did not fail (MentionAttemptStandsSQL), and claimed by
// nobody within DeliveryClaimLapse. The delivery sweep sends no such attempt; it settles the overtaken
// ones superseded once that later attempt has been sent (MentionAttemptDeliveredLaterSQL,
// settleSupersededMentions in internal/dispatch/api), and leaves the ones past that limit. The
// outbox holds no copy of a comment's edit back for such an attempt (decideUndecidedCopy), and none
// for one of a role whose holder it cannot read (copyWaitsForIntentAttempt).
//
// Reading abandoned is not final. The attempt a lane stood down from while a Retry of its mention
// was in flight (claimCommentDeliveryAttempt in internal/dispatch/api) is claim-free and
// overtaken, so it reads abandoned for as long as that Retry stays pending; once the Retry fails
// the attempt stands again and is the sweep's to send (OwedMentionAttemptSQL).
func MentionAbandonedSQL(row string) string {
	return `(not ` + MentionAttemptIsTheMentionsSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

// LaterReleasePostSQL is true of the comment id names when the later release wrote it: a comment
// with no issue and no document, which is a direct post, or a post that is a comment and a message
// of one id with no comment.created of its own, which is a message that release carried into
// comments, or an answer through that release's reply route, which has a comment.answered alone.
// Any other post that release writes in a thread it moved onto an issue or a document has its
// comment.created, so this build relays its comment intent as one of its own.
//
// Its arm of a carried post is true of any id that a messages row holds and that no
// comment.created names, and every message of this build has no comment.created, so a caller
// applies it to a comment only: the expiry pass never tells apart a kept-expiry notice that names a
// message (internal/dispatch/outbox, settleKeptDelivery), and the prune deletes a
// kept_delivery_expiries row of post kind message at the bound whatever its post
// (internal/dispatch/outbox, pruneKeptDeliveryRecords).
//
// The prune keeps a kept_delivery_expiries or kept_delivery_forwards row of post kind comment
// whose post this is true of past the row's retention: the expiry and forward passes record there,
// with no owner lock and no settle, the end or the holder of that post's kept copy, which the
// later release reads to settle the attempts the copy carried (internal/dispatch/outbox,
// settleKeptDelivery, settleKeptForward and pruneKeptDeliveryRecords), so a rollback that leaves
// no process of that release for longer loses no record.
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
// An intent this is true of still makes its event one with intents. The publisher adds no relay
// destination for it (internal/dispatch/outbox, eventDestinations), and while its attempt is
// pending no copy of its event waits on it or ends for it (MentionLeftToLaterReleaseSQL).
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

// laterReleaseSendsAloneSQL is true of the pending comment_deliveries row named row that only the
// later release will send: an attempt of a post that release wrote (LaterReleasePostSQL), except
// a mirror of a message attempt this build owns, or an attempt that both kinds of intent name.
// A message attempt with no comment intent stays this build's before and after adoption. Such an
// attempt can still fail, so it decides no copy of its comment (MentionLeftToLaterReleaseSQL).
func laterReleaseSendsAloneSQL(row string) string {
	return `(` + row + `.state = 'pending' and ((` + LaterReleasePostSQL(row+`.comment_id`) + `
		and not (not ` + intentNamesSQL(commentIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `
			and exists (select 1 from messages base_message
				join message_deliveries base_attempt on base_attempt.message_id = base_message.id
				where base_message.id = ` + row + `.comment_id and base_message.target = ` + row + `.target
				  and base_attempt.attempt = ` + row + `.attempt)))
		or (` + intentNamesSQL(messageIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `
			and ` + intentNamesSQL(commentIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `)))`
}

// MentionLeftToLaterReleaseSQL is true of the pending comment_deliveries row named row that this
// build sends nothing for until the later release settles an attempt: one only that release sends
// (laterReleaseSendsAloneSQL), or one that waits behind such a newer attempt of its mention. The
// outbox leaves it out where it decides a session's copy and a role's copy (decidePostIntentCopy
// and decideRoleIntentCopy in internal/dispatch/outbox), so the copy goes out as if the attempt were
// not there, and its session can be shown the comment twice.
func MentionLeftToLaterReleaseSQL(row string) string {
	return `(` + row + `.state = 'pending' and (` + laterReleaseSendsAloneSQL(row) + `
		or ` + mentionLaterAttemptSQL(row, laterReleaseSendsAloneSQL("later")) + `))`
}

// OwedTopicFamily and OwedAnySession are the two words of event_delivery.owed_keys that name no subject:
// what an event still owes once the outbox's last record of it was written (recordBatch and
// owedKeys in internal/dispatch/outbox). OwedTopicFamily is a send to the event's owner's topic
// family, the notifications.dispatch. subjects of its issue, document or project, which reach
// every session that follows them. OwedAnySession is the session an event whose recipient read
// failed may still owe a copy, unnamed because the read that would name it did not answer. Every
// other word is a subject: notifications.agent.<session>, a send to that session, whichever form
// the copy goes on - a copy on Dispatch's form, notifications.dispatch.agent.<project>.<session>,
// is owed as notifications.agent.<session> - or a role's topic in the old form, which names no
// project (contracts.RoleTopicPrefix), whichever form the copy goes on: a role route not reached
// yet, whatever session holds the role - the holder is read when a copy asks (MentionCopyRolesSQL),
// as the outbox reads it again at each batch, so a holder that changed between the record and the
// copy is the one asked about.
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
// What an earlier event owes is what the outbox's last record of it says (event_delivery.owed_keys), as
// its destinations stood when the batch that wrote it read them, and that record is trusted only
// while no event of the owner has been written since that read: event_delivery.owed_seq is the owner's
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
// It is the order the outbox keeps for its own sends (planChains), asked by the road a mention
// takes outside the outbox's chains, the relay's lane of delivery intents (relayIntentLane),
// through copyrule.Holder and MentionCopyRuleSQL. The read walks event_delivery_outstanding by
// owner, joins authoritative state by event id and reads the owner's newest seq backwards over
// its unique (owner, seq) index, once: the newest-seq subquery ends with offset 0, which keeps
// the planner from pulling it up into the filter on the earlier events.
// The exhaustive model (TestTheMentionCopyOrderModel in internal/dispatch/outbox) holds this rule, and
// TestTheModelsCopyRuleIsTheSQLRule runs both on the same rows, through copyrule.Holder.
const MentionCopyHolderSQL = `select k.id, k.publish_error
		from events c
		cross join lateral (
			select coalesce(
				(select n.seq from event_delivery n where n.issue_key = c.issue_key
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1),
				(select n.seq from event_delivery n where n.artifact_id = c.artifact_id
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1),
				(select n.seq from event_delivery n where n.project_key = c.project_key
				   and ` + readByABatchSQL + ` order by n.seq desc limit 1)
			) as last_seq offset 0
		) o
		join event_delivery_outstanding q on q.owner = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		join event_delivery k on k.id = q.id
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
// for each role topic one of them owes, that topic in its old form, as owed_keys holds it, and the
// earliest such event, with its id and publish_error, the comment's comment.created event's id being
// $1. Its rows are the earlier events MentionCopyHolderSQL cannot judge: each holds a copy bound for
// the role's holder, and only the caller can read who that is now (copyrule.Holder's holds, which
// the relay's lane of delivery intents gives it). It reads the same owner's unpublished events as
// MentionCopyHolderSQL, through event_delivery_outstanding and event_delivery, and answers no row when
// none owes a role route.
const MentionCopyRolesSQL = `select distinct on (owed.owed_key) owed.owed_key, k.id, k.publish_error
		from events c
		join event_delivery_outstanding q on q.owner = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		join event_delivery k on k.id = q.id
		cross join lateral unnest(k.owed_keys) as owed(owed_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and starts_with(owed.owed_key, '` + contracts.RoleTopicPrefix + `')
		order by owed.owed_key, k.id`

// MentionCopyRuleSQL is the copy rule as one statement, so in one snapshot: MentionCopyHolderSQL's
// row, with an empty role topic, and, only when that answers none, MentionCopyRolesSQL's rows, in
// the order of their old-form role topics. $1 and $2 are MentionCopyHolderSQL's. Read as two
// statements, a write between them could move what an earlier event owes from a role route the copy's session holds to that
// session's own key - a route moved to the session, which a batch then records - and the second
// statement would find no role owed while the first found no key: the copy would pass an event
// that each read alone holds it behind (TestTheCopyRuleReadsAnEarlierEventsRecordInOneSnapshot in
// internal/dispatch/outbox). Its one reader is copyrule.Holder.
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
	CommentID  string  `json:"comment_id"`
	AskID      *string `json:"ask_id"`
	Target     string  `json:"target"`
	Attempt    int     `json:"attempt"`
	Delivery   string  `json:"delivery"`
	SessionID  *string `json:"session_id"`
	State      string  `json:"state"`
	Duplicate  bool    `json:"duplicate,omitempty"`
	Error      string  `json:"error,omitempty"`
	ReplyID    *string `json:"reply_id"`
	DeferredBy string  `json:"deferred_by,omitempty" enum:"listener,role_service"`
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
	DeferredBy  *string    `json:"deferred_by,omitempty" enum:"listener,role_service" description:"Which component keeps this attempt for the next holder of its role, which no live session held when Dispatch sent it: listener, or role_service, Envoy's role service, which keeps posts for a role where DISPATCH_ROLE_DELIVERY=service. Left out where the attempt was not kept for a role, and where it was kept before Dispatch recorded the component."`

	FirstTriedAt *time.Time `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt    *time.Time `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
}

const connectedOnlyMark = "connected_only"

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
