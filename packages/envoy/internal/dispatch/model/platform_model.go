package model

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// DispatchLimits is what GET /api/v1/limits and GET /api/v2/limit-set answer: the bounds the server
// holds a write to, each read from the constant that enforces it. Fields named Units count
// UTF-16 code units; fields named Bytes count UTF-8 bytes.
type DispatchLimits struct {
	BlockUnits           int   `json:"block_units"`
	ItemBlocks           int   `json:"item_blocks"`
	AskOptions           int   `json:"ask_options"`
	AskUnits             int   `json:"ask_units"`
	AskQuestionUnits     int   `json:"ask_question_units" description:"Maximum length in UTF-16 code units of a question submitted to an ask creation endpoint."`
	ApprovalSummaryUnits int   `json:"approval_summary_units" description:"Maximum length in UTF-16 code units of a summary submitted to an approval request endpoint."`
	EventBodyUnits       int   `json:"event_body_units"`
	RequestBytes         int64 `json:"request_bytes"`
	DocumentBytes        int   `json:"document_bytes"`
	HandoffBytes         int   `json:"handoff_bytes"`
}

// RoleUndeliveredEventType is the event Dispatch's outbox appends on an event's own owner when its
// copy for a role reached no session: every copy the outbox kept for the role on the role's kept
// lane ended its hour with no session holding the role (RoleUndeliveredExpired), or Envoy no longer
// held the last copy to keep it again (RoleUndeliveredCopyGone). The outbox writes it as a system
// actor, so it wakes no route and reaches no role (events.Broker.Notify); a person reads it in the
// owner's history, and a session that follows the owner's topic is sent it.
const RoleUndeliveredEventType = "role.undelivered"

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

// MentionSweepWindow is how far back the delivery sweep resumes an owed mention attempt
// (OwedMentionAttemptSQL): the window in which a repeat of a send is still recognised as a
// duplicate (contracts.DeliveryDuplicateWindow), so a resend of one that did land is dropped
// rather than delivered twice. Past it the sweep sends nothing, and the outbox counts the attempt
// abandoned as soon as no sender holds it (MentionAbandonedSQL) and resumed while one does
// (MentionResumedSQL): either way it waits on it no longer.
const MentionSweepWindow = contracts.DeliveryDuplicateWindow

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

// MentionSessionSQL is MentionSession over the comment_deliveries row named row - its alias, or
// the table's own name, as the mention predicates above take it - null when the attempt counts
// under no session (substr drops the 8 bytes of "session:").
func MentionSessionSQL(row string) string {
	return `coalesce(` + row + `.session_id, case when ` + row + `.target like 'session:%' then substr(` + row + `.target, 9) end)`
}

// UserAgentStateEventPayload is `user_agent_state.updated`: one viewer's Clear or read mark on
// one session's conversation changed. It names the viewer so their other open tabs and devices
// refresh their unread badge; like the other issue-less conversation events it is owned by the
// session, so it is ordered with that session's messages.
type UserAgentStateEventPayload struct {
	Login     string `json:"login"`
	SessionID string `json:"session_id"`
}
