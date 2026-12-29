package model

import (
	"fmt"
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

// The reasons a role.undelivered event gives (RoleUndeliveredEventPayload.Reason).
const (
	// RoleUndeliveredExpired: each of the copy's keeps ended its hour with no session taking it.
	RoleUndeliveredExpired = "expired"
	// RoleUndeliveredCopyGone: the stream no longer held the copy that expired, so those builds,
	// which kept the stored copy again and not the event, had nothing to keep again.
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

// DeliveryStates are the states a comment or message delivery attempt may hold.
var DeliveryStates = []string{DeliveryStatePending, DeliveryStateSent, DeliveryStateQueued, DeliveryStateFailed}

// MentionSweepWindow is how far back the delivery sweep resumes an owed mention attempt
// (OwedMentionAttemptSQL): the window in which a repeat of a send is still recognised as a
// duplicate (contracts.DeliveryDuplicateWindow), so a resend of one that did land is dropped
// rather than delivered twice. Past it the sweep sends nothing, and the attempt reads abandoned as
// soon as no sender holds it (MentionAbandonedSQL).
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
// (MentionAttemptStandsSQL), created within MentionSweepWindow.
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
// so, and that no sender holds: created more than MentionSweepWindow ago, or overtaken by a later
// attempt of the same target that did not fail (MentionAttemptStandsSQL), and claimed by nobody
// within DeliveryClaimLapse. The delivery sweep sends no such attempt; it settles the overtaken
// ones superseded once that later attempt has been sent (MentionAttemptDeliveredLaterSQL,
// settleSupersededMentions in internal/dispatch/api), and leaves the ones past the window. The
// outbox counts such an attempt among those that did not reach their session when a comment is
// edited (loadFailedMentionSessions), and holds no copy back for one of a role whose holder it
// cannot read (copyWaitsForIntentAttempt).
//
// Reading abandoned is not final. The attempt a lane stood down from while a Retry of its mention
// was in flight (claimCommentDeliveryAttempt in internal/dispatch/api) is claim-free and
// overtaken, so it reads abandoned for as long as that Retry stays pending; once the Retry fails
// the attempt stands again and is the sweep's to send (OwedMentionAttemptSQL).
func MentionAbandonedSQL(row string) string {
	return `(not ` + MentionAttemptIsTheMentionsSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

// OwedTopicFamily, OwedAnySession and OwedIssueArchitect are the three words of events.owed_keys
// that name no subject:
// what an event still owes once the outbox's last record of it was written (recordBatch and
// owedKeys in internal/dispatch/outbox). OwedTopicFamily is a send to the event's owner's topic
// family, the notifications.dispatch. subjects of its issue, document or project, which reach
// every session that follows them. OwedAnySession is the session an event whose recipient read
// failed may still owe a copy, unnamed because the read that would name it did not answer.
// OwedIssueArchitect is the notice an issue's responsible architect is still owed, held because
// the issue's architect role is vacant or because the holder cannot yet read a private project
// the fact belongs to (addIssueArchitect); an event that owes it alone is read again only once an
// eligible holder exists (architectFactReady), and its other owed words are dropped, since every
// other copy of it already went. Every
// other word is a subject: notifications.agent.<session>, a send to that session, whichever form
// the copy goes on - a copy on Dispatch's form, notifications.dispatch.agent.<project>.<session>,
// is owed as notifications.agent.<session> - or a role's own topic (contracts.RoleTopicPrefix), a
// role route not reached yet, whatever session holds the role - the holder is read when a copy
// asks (MentionCopyRolesSQL), as the outbox reads it again at each batch, so a holder that changed
// between the record and the copy is the one asked about.
const (
	OwedTopicFamily              = "topic-family"
	OwedAnySession               = "any-session"
	OwedIssueArchitect           = "issue-architect"
	OwedRoutineTargetPrefix      = "routine-target:"
	OwedSearchTargetPrefix       = IntentReasonSearchIntake + ":"
	OwedUnclassifiedTargetPrefix = "unclassified:"
)

// OwedDestinationParts separates a stored destination's ordering prefix from its broker subject.
func OwedDestinationParts(key string) (string, string) {
	for _, prefix := range [...]string{OwedRoutineTargetPrefix, OwedSearchTargetPrefix, OwedUnclassifiedTargetPrefix} {
		if subject, ok := strings.CutPrefix(key, prefix); ok {
			return prefix, subject
		}
	}
	return "", key
}

const readByABatchSQL = `n.published_at is distinct from n.created_at and (n.payload ->> 'pending') is distinct from 'true'`

// MentionCopyHolderSQL reads the earlier unpublished event that holds the delivery for event $1
// and destination $2, if any. A published event or pending subscription command never holds it.
// Owner-topic and unnamed-recipient debt apply only to ordinary traffic. This also applies
// when a stored record contains the original unqualified topic-family or any-session key.
//
// Writes changing an ordinary audience advance the owner's event sequence in the same transaction.
// An ordinary delivery waits for earlier records to reflect that sequence (events.owed_seq).
// The newest sequence excludes pending subscription commands and events written as already
// published, since no batch reads either. Deliberate addressing uses the matching destination
// key even when later events advanced the owner's sequence. Before the first destination
// record exists, the relay waits for a batch to discover those destinations.
//
// A role debt also holds a delivery if the role now routes to the same session. The role lookup
// reads candidate topics in the same snapshot (MentionCopyRuleSQL).
//
// It is the order the outbox keeps for its own sends (planChains), asked by the road a mention
// takes outside the outbox's chains, the relay's lane of delivery intents (relayIntentLane),
// through copyrule.Holder and MentionCopyRuleSQL. The read walks the partial index
// events_outbox_owner, whose predicate the query's own clauses spell, so it reads the owner's
// unpublished events and no other, and the owner's newest seq backwards over its unique (owner,
// seq) index, once: the newest-seq subquery ends with offset 0, which keeps the planner from
// pulling it up into the filter on the earlier events, where it ran once for each of them and read
// the newest event's payload each time. The exhaustive model of this order
// (TestTheMentionCopyOrderModel in internal/dispatch/outbox) holds this rule, and
// TestTheModelsCopyRuleIsTheSQLRule runs both on the same rows, through copyrule.Holder. It is a
// constant so that a rule reading a statement's SQL can read it (the code-rule analyzer keyedwrite,
// internal/lint/keyedwrite).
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
		  and k.owed_keys is distinct from array['` + OwedIssueArchitect + `']
		  and (k.owed_keys is null
		       or k.owed_keys && array[$2::text]
		       or (not $4::boolean and (
		           k.owed_seq is null
		           or k.owed_seq < o.last_seq
		           or k.owed_keys && array['` + OwedTopicFamily + `', '` + OwedAnySession + `']::text[])))
		order by k.id
		limit 1`

// MentionCopyRolesSQL reads the role routes the earlier events of a comment's owner still owe:
// for each role topic one of them owes, that topic and the earliest such event, with its id and
// publish_error, the comment's comment.created event's id being $1. Its rows are the earlier
// events MentionCopyHolderSQL cannot judge: each holds a copy bound for the role's holder, and
// only the caller can read who that is now (copyrule.Holder's holds, which the relay's lane of
// delivery intents gives it). It reads the same owner's unpublished events as MentionCopyHolderSQL,
// through events_outbox_owner, and answers no row - the usual case - when none of them owes a role
// route.
const MentionCopyRolesSQL = `select distinct on (owed.owed_key) owed.owed_key, k.id, k.publish_error
		from events c
		join events k on coalesce(k.issue_key, k.artifact_id::text, k.project_key) = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		cross join lateral unnest(k.owed_keys) as owed(owed_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and starts_with(owed.owed_key, $3::text || '` + contracts.RoleTopicPrefix + `')
		order by owed.owed_key, k.id`

// MentionCopyRuleSQL is the copy rule as one statement, so in one snapshot: MentionCopyHolderSQL's
// row, with an empty role topic, and, only when that answers none, MentionCopyRolesSQL's rows, in
// role topic order. $1 selects the event, $2 its destination key, $3 its delivery-class prefix,
// and $4 selects the ordering rule for deliberate traffic. Read as two statements, a write between
// them could move what an earlier event owes from a role route the copy's session holds to that
// session's own key - a route moved to the session, which a batch then records - and the second
// statement would find no role owed while the first found no key: the copy would pass an event
// that each read alone holds it behind (TestTheCopyRuleReadsAnEarlierEventsRecordInOneSnapshot in
// internal/dispatch/outbox). Its one reader is copyrule.Holder (the code-rule analyzer copyrule,
// internal/lint/copyrule).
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

	FirstTriedAt *time.Time `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt    *time.Time `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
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
