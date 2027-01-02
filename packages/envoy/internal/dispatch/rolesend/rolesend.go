// Package rolesend holds the rules of a send to a role through Envoy's role service: what it asks,
// what its answer says, what Dispatch does next, and the words that a person reads. The API's relay
// of posts and the outbox's copies of events share them, so the two cannot differ.
package rolesend

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// Sender makes one try of a send. It returns no error, so that every try has a decision: a try that
// nobody answers, or whose answer cannot be read, is Unavailable with MaybeStored, one that nobody
// listens for is Unavailable with no reason, and one that the role service answers with a bare status
// is StatusAnswer. Send returns soon after ctx ends, and the pass of the outbox that stops waits for
// its answer.
type Sender interface {
	Send(ctx context.Context, request Request) Answer
}

// Request is one try of a send. Deadline returns the end of the caller's right to send on the
// process's clock, or is nil where it has no end. A sender reads it after any wait before sending,
// since another process may have sent meanwhile.
type Request struct {
	// Role is the role as the envelope's topic names it. contracts.RoleClaimOf gives its bare name and
	// its own project, which can differ from the item's.
	Role string
	// Envelope is stored as it is, so its EventID and DedupeKey are Dispatch's own.
	Envelope contracts.Envelope
	// PublicationID is the id by which Envoy drops a repeat: the envelope's DedupeKey, or an id of
	// its own for a copy that is kept again under the same key.
	PublicationID string
	// Projects is the item's own project and that of the second issue that it tells of, as the function
	// Projects lists them. The private projects that protect the item are in the envelope's payload
	// (contracts.ProtectedProjectsField).
	Projects []string
	// ConnectedOnly asks for a running session. Without one Envoy stores nothing and answers
	// SessionStopped.
	ConnectedOnly bool
	Deadline      func() time.Time
}

// Projects lists the project of an item and the project of the second issue that it tells of, for
// Request. Each may be empty.
func Projects(own, secondKey string) []string {
	second, _ := contracts.IssueProject(secondKey)
	named := slices.DeleteFunc([]string{own, second}, func(project string) bool { return project == "" })
	slices.Sort(named)
	return slices.Compact(named)
}

// Answer is what Envoy says of one try.
type Answer struct {
	Outcome Outcome
	// EventID is the event id of the stored message, for Delivered and Stored. It can be that of an
	// earlier try, and an expiry notice names this one and not the envelope's.
	EventID string
	// Holder is the session that has the message, or empty where Envoy does not name it.
	Holder string
	// Reason is Envoy's own word for Refused, Unavailable or EndedByEnvoy, or the word that
	// StatusAnswer gives a bare 400, or empty where there is none.
	Reason string
}

// StatusAnswer is the answer of a try that the role service answered with an HTTP status in place of
// an outcome. A 400 refuses the request, and a 409 its key, which another message holds: the same
// bytes would fail again. A 500 comes after the message was handed over, so the message may be stored.
// Any other status is Unavailable, 403 among them: a missing right is a fault of the deployment.
func StatusAnswer(status int) Answer {
	switch status {
	case http.StatusBadRequest:
		return Answer{Outcome: Refused, Reason: badRequest}
	case http.StatusConflict:
		return Answer{Outcome: Refused, Reason: keyTaken}
	case http.StatusInternalServerError:
		return Answer{Outcome: Unavailable, Reason: MaybeStored}
	default:
		return Answer{Outcome: Unavailable}
	}
}

// Outcome is Envoy's word for what became of one try.
type Outcome string

const (
	// Delivered says that a session has the message.
	Delivered Outcome = "delivered"
	// Stored says that the message waits for the role's next holder.
	Stored Outcome = "stored"
	// Refused says that this try stored nothing, and why.
	Refused Outcome = "refused"
	// Unavailable says that a later try can succeed. This one stored nothing, unless its reason is
	// MaybeStored.
	Unavailable Outcome = "unavailable"
	// EndedByEnvoy says that Envoy stored an earlier try under the same PublicationID and has stopped
	// delivering it. It is final: Dispatch sends nothing of the message again, under any id.
	EndedByEnvoy Outcome = "ended"
	// NotSent is Dispatch's own word for a try whose Deadline passed before its request left. Nothing
	// went out, so it counts as no try.
	NotSent Outcome = "not_sent"
)

// The reasons that Dispatch acts on. Words knows more.
const (
	// SessionStopped refuses a ConnectedOnly send while no running session holds the role.
	SessionStopped = "session_stopped"
	// ForbiddenMode refuses a delivery mode that the role's holder does not take.
	ForbiddenMode = "forbidden_mode"
	// TooLarge refuses a message for its size, and no message was stored. It then goes once more with
	// its payload left out, and only the answer to that copy is decided on.
	TooLarge = "too_large"
	// MaybeStored is the reason of a try whose end nobody knows. The next try keeps the
	// PublicationID, or the message can arrive twice.
	MaybeStored = "maybe_stored"

	unclaimed         = "unclaimed"
	holderLapsed      = "holder_lapsed"
	badRequest        = "bad_request"
	forbiddenCaller   = "forbidden_caller"
	topicNotInProject = "topic_not_in_project"
	keyTaken          = "key_taken"
	expired           = "expired"
	recipientRefused  = "recipient_refused"

	holdExpired = "hold_expired"
)

// Decision is what Dispatch does after an answer. It knows no age limit: whoever sends a message
// again decides for how long.
type Decision string

const (
	// TryAgain leaves the send open.
	TryAgain Decision = "tried again"
	// Settled ends a send that Envoy took.
	Settled Decision = "settled"
	// Ended gives a send up. TellAnswer says how much is known of the message then.
	Ended Decision = "ended"
)

// MayBeStored says that nobody knows the end of the try, so its message may have arrived.
func (a Answer) MayBeStored() bool { return a.Reason == MaybeStored }

// LacksRight says that Envoy refused a message for a right that Dispatch lacks. That is a fault of the
// deployment, and must end no message.
func (a Answer) LacksRight() bool {
	return a.Outcome == Refused && (a.Reason == forbiddenCaller || a.Reason == topicNotInProject)
}

// RefusedForSize says that no message was stored, since this one is too large.
func (a Answer) RefusedForSize() bool { return a.Outcome == Refused && a.Reason == TooLarge }

// DecidePost decides on the answer to a comment or a message. Every refusal ends it but one for a right
// that Dispatch lacks (LacksRight).
func DecidePost(answer Answer) Decision {
	switch answer.Outcome {
	case Delivered, Stored:
		return Settled
	case Refused:
		if answer.LacksRight() {
			return TryAgain
		}
		return Ended
	case EndedByEnvoy:
		return Ended
	default:
		return TryAgain
	}
}

// DecideEvent decides on the answer to an event's copy. It differs from DecidePost for a copy that
// was sent with ConnectedOnly, as the controller feed is: SessionStopped then says only that nobody
// holds the role yet.
func DecideEvent(answer Answer, connectedOnly bool) Decision {
	if connectedOnly && answer.Outcome == Refused && answer.Reason == SessionStopped {
		return TryAgain
	}
	return DecidePost(answer)
}

var plainWords = map[string]string{
	SessionStopped:        "no running session holds this role",
	unclaimed:             "no session holds this role, and Envoy kept nothing",
	holderLapsed:          "the session that holds this role does not answer, and Envoy kept nothing",
	"sender_mismatch":     "it names another sender than Dispatch",
	forbiddenCaller:       "Envoy did not let Dispatch send to this role",
	topicNotInProject:     "Envoy did not let Dispatch send to this role's project",
	ForbiddenMode:         "the session that holds this role does not take this kind of message",
	"no_source_session":   "no session took it, and Envoy keeps nothing that names no sender",
	TooLarge:              "it is too large for Envoy",
	badRequest:            "Envoy found a fault in Dispatch's request",
	keyTaken:              "Envoy already holds another message under its id",
	"sender_rate_limited": "Envoy had reached its limit for messages from Dispatch",
	MaybeStored:           "Envoy did not confirm it, so it may have arrived",
	expired:               "no session took it in time",
	recipientRefused:      "the session that held the role could not take it",
	holdExpired:           fmt.Sprintf("no session took it within %d hours of its first try", contracts.DeliveryDuplicateWindow/time.Hour),
}

const (
	unexplained = "Envoy could not take it"
	holderEnded = "the session that it went to has ended"
)

// ownSentences are what Words says of each reason that it knows, and of none, and what Tell says of a session
// that has ended.
var ownSentences = func() map[string]bool {
	own := map[string]bool{unexplained: true, holderEnded: true}
	for reason, plain := range plainWords {
		own[withReason(plain, reason)] = true
	}
	return own
}()

// Words says what a reason means, as the end of a sentence whose "it" is the message: "it is too large
// for Envoy (`too_large`)". A reason that it does not know stands alone. Its "expired" is that of an
// expiry notice, which knows that no session took the copy; that of an Answer knows less (TellAnswer).
func Words(reason string) string {
	if reason == "" {
		return unexplained
	}
	if plain, known := plainWords[reason]; known {
		return withReason(plain, reason)
	}
	return "`" + reason + "`"
}

func withReason(plain, reason string) string { return plain + " (`" + reason + "`)" }

// Arrival is how much Dispatch knows of a message whose send ended, and so what a comment about it may
// claim.
type Arrival string

const (
	// NotDelivered opens the comment with "Dispatch did not deliver".
	NotDelivered Arrival = "not delivered"
	// MayHaveArrived opens it with "Dispatch does not know whether" the message reached the role.
	MayHaveArrived Arrival = "may have arrived"
	// NoReadRecorded opens it with "No read of" the message by the role "was recorded". An agent can
	// have acted on the message all the same, so the comment advises to look before anybody asks for
	// the work again, and not to send it again.
	NoReadRecorded Arrival = "no read recorded"
)

// Account is what Dispatch tells of a send that has not arrived, as far as it knows.
type Account struct {
	Failure string
	Arrival Arrival
	// Why ends the comment's sentence about the end of the send, as Words does.
	Why string
	// Own says that the whole of Why is Dispatch's own sentence. A text of Envoy, of the listener or of a
	// failed try can name the agent that holds the role, or another role, and everybody who reads the issue
	// reads the comment: so it leaves out each Why without Own, and the server's log has it.
	Own bool
}

// End is a send that ended undelivered, for the comment that tells of it. It names an event's copy by
// EventID, or the Attempts of Post that ended together.
type End struct {
	Role       string
	Known      Account
	EventID    int64
	FirstTried time.Time
	Post       listenerwire.DispatchPost
	Attempts   []int
}

// TellAnswer is Tell for a try that got an answer. An EndedByEnvoy answer says how the message ended,
// so its own words take the place of what was kept. A reason under it that Dispatch does not know can
// mean that nobody can say whether the message was read: its Failure is the cause that the page warns
// for, and the word stands in Why alone.
func TellAnswer(kept string, answer Answer) Account {
	last := Words(answer.Reason)
	if answer.MayBeStored() {
		last = UnconfirmedCause
	}
	if answer.Outcome != EndedByEnvoy {
		return Tell(kept, last)
	}
	switch answer.Reason {
	case expired:
		return Tell("", UnreadCause)
	case recipientRefused:
		return Tell("", last)
	default:
		return Account{Failure: UnconfirmedCause, Arrival: MayHaveArrived, Why: last, Own: ownSentences[last]}
	}
}

// TellExpiry is Tell for a message that Envoy kept for the role until its time ran out. No session took
// it, unless Envoy forwarded it and heard nothing of that forward (forwardUnconfirmed).
func TellExpiry(kept string, forwardUnconfirmed bool) Account {
	if forwardUnconfirmed {
		return Tell(kept, contracts.KeptForwardUnconfirmedCause)
	}
	return Tell(kept, Words(expired))
}

// KeptEnd is the end of a copy that Envoy kept for the role and then dropped, as an attempt of the post that the
// copy carried tells it. Sent says that Envoy had sent the post to the role's holder before it kept it, so that
// session may have read it, though no read was recorded. Role, KeptFor, Cause and Mode are those of the copy's
// recorded end, and By is the component that deferred the post (the attempt's deferred_by), which
// model.KeptDeliveryFailureBy words for an attempt that no session was sent. ForwardUnconfirmed is that of
// TellExpiry. They change nothing where Sent is true: their words would hide that a session was sent the post.
type KeptEnd struct {
	Sent, ForwardUnconfirmed bool
	Role, Cause, Mode, By    string
	KeptFor                  time.Duration
}

// Failure is the text that the attempt keeps, unless an earlier try left a cause that lasts (LastingCause).
func (e KeptEnd) Failure() string {
	if e.Sent {
		return UnreadCause
	}
	return model.KeptDeliveryFailureBy(e.By, e.Role, e.KeptFor, e.ForwardUnconfirmed, e.Cause, e.Mode)
}

// Tell is what the comment tells, for the Failure that was kept of the tries before, or none.
func (e KeptEnd) Tell(kept string) Account {
	if e.Sent {
		return Tell(kept, UnreadCause)
	}
	return TellKeptEnd(kept, e.ForwardUnconfirmed, e.Cause)
}

// EarlierCause is what is known of the tries before this one of intent, which is for a role. A tried one with no
// last error means that a send may have begun and that nothing was recorded after it, and nothing else, so its
// post may have arrived. Every other way to that row writes the cause with the try's time.
func EarlierCause(intent model.DeliveryIntent) string {
	if intent.LastError != nil && *intent.LastError != "" {
		return *intent.LastError
	}
	if intent.FirstTriedAt != nil {
		return UnconfirmedCause
	}
	return ""
}

// LastingCause is the kept Failure where it says that a try may have arrived, and empty otherwise. A
// later try that Envoy keeps for the role's next holder does not take it back: the session that may have
// the message is not the one that Envoy keeps it for.
func LastingCause(kept string) string {
	if SaysPossiblyDelivered(kept) {
		return kept
	}
	return ""
}

// TellCopyAnswer is TellAnswer for an event's copy, whose earlier tries left no text but whether one of
// them may have arrived (doubt).
func TellCopyAnswer(doubt bool, answer Answer) Account {
	if answer.Outcome == EndedByEnvoy {
		return TellAnswer("", answer)
	}
	return TellCopy(doubt, Words(answer.Reason))
}

// TellCopyPastLimit tells of an event's copy that ended for its age. reason is that of its last try, or
// empty where none left one.
func TellCopyPastLimit(doubt bool, reason string) Account {
	if doubt {
		return Account{Arrival: MayHaveArrived, Why: withReason(unconfirmedCopy, MaybeStored), Own: true}
	}
	return TellCopy(false, Words(cmp.Or(reason, holdExpired)))
}

// TellCopy tells of an event's copy that ended for why.
func TellCopy(doubt bool, why string) Account {
	if doubt {
		return Account{Arrival: MayHaveArrived, Why: why + ", and " + unconfirmedCopy, Own: ownSentences[why]}
	}
	return Account{Arrival: NotDelivered, Why: why, Own: ownSentences[why]}
}

const unconfirmedCopy = "Envoy did not confirm whether a copy arrived"

// TellKeptEnd is TellExpiry for a message that Envoy kept for the role and ended for cause, with the
// Failure kept of the earlier tries (Tell).
func TellKeptEnd(kept string, forwardUnconfirmed bool, cause string) Account {
	plain, known := keptEndWords[cause]
	if forwardUnconfirmed || !known {
		return TellExpiry(kept, forwardUnconfirmed)
	}
	told := Tell(kept, withReason(plain, cause))
	told.Own = true
	return told
}

var keptEndWords = map[string]string{
	listenerwire.KeptExpiryCauseDeliveryMode: plainWords[ForbiddenMode],
	listenerwire.KeptExpiryCauseKeyConflict:  plainWords[keyTaken],
	listenerwire.KeptExpiryCauseTooLarge:     plainWords[TooLarge],
	listenerwire.ReasonRecipientRefused:      plainWords[recipientRefused],
}

// Tell combines the Failure that was kept of the earlier tries, or none, with the text of the last one:
// a failure of the listener, or the kept Failure itself where a send ends without a new try. A later
// text cannot take back that an earlier try may have arrived, so a cause that says so stays the
// Failure. The role service's own cause also replaces one of the listener: after a turn of the setting, the
// end of a post that has it is told on its issue. Where a sentence of Dispatch's own says what last says, it
// stands in Why, and last stays the Failure.
func Tell(kept, last string) Account {
	why := ownSentence(last)
	told := Account{Failure: last, Arrival: NotDelivered, Why: why, Own: ownSentences[why]}
	if SaysPossiblyDelivered(kept) {
		told = told.AfterLostTry(kept)
	}
	switch {
	case last == UnreadCause:
		told.Arrival, told.Why, told.Own = NoReadRecorded, withReason("no session confirmed it in time", expired), true
	case last == UnconfirmedCause:
		told.Failure, told.Arrival, told.Why, told.Own = last, MayHaveArrived, Words(MaybeStored), true
	case SaysPossiblyDelivered(last):
		told.Arrival, told.Why, told.Own = MayHaveArrived, plainWords[MaybeStored], true
	}
	return told
}

// ownSentence is Dispatch's own sentence for failure, and failure itself where there is none.
func ownSentence(failure string) string {
	switch {
	case strings.HasPrefix(failure, "no holder for role "):
		return Words(unclaimed)
	case strings.HasPrefix(failure, "role ") && strings.Contains(failure, " lapsed; "):
		return Words(holderLapsed)
	case strings.Contains(failure, " does not advertise "):
		return Words(ForbiddenMode)
	case strings.HasPrefix(failure, contracts.NoLiveSession):
		return holderEnded
	}
	return failure
}

// AfterLostTry is a where an earlier try may have arrived, for the cause that says so (SaysPossiblyDelivered).
func (a Account) AfterLostTry(cause string) Account {
	a.Failure, a.Arrival, a.Why = cause, MayHaveArrived, a.Why+", but an earlier try may have arrived"
	return a
}

// PossiblyDeliveredWords stand in each text that Dispatch writes of an attempt whose session may have the post, but
// for the failure of a kept copy whose forward was not confirmed, which ends with contracts.KeptForwardUnconfirmedCause
// (model.KeptDeliveryFailure): that of an attempt that a Retry took the place of, that of one whose time ran out
// before a try was answered, and each of PossiblyDeliveredCauses but that one. SaysPossiblyDelivered reads both.
const PossiblyDeliveredWords = "may already have been delivered"

// SaysPossiblyDelivered says whether text, a failure that Dispatch keeps of an attempt or of its intent, says that the
// attempt's session may have the post: it holds PossiblyDeliveredWords, or it is one of PossiblyDeliveredCauses or ends
// with one as its last sentence. SaysPossiblyDeliveredSQL asks the same of a text in SQL.
func SaysPossiblyDelivered(text string) bool {
	return strings.Contains(text, PossiblyDeliveredWords) || slices.ContainsFunc(PossiblyDeliveredCauses, func(cause string) bool {
		return text == cause || strings.HasSuffix(text, " "+cause)
	})
}

// SaysPossiblyDeliveredSQL is SaysPossiblyDelivered of the SQL text expression text, and false where text is null.
func SaysPossiblyDeliveredSQL(text string) string {
	return `coalesce(strpos(` + text + `, ` + sqlText(PossiblyDeliveredWords) + `) > 0 or exists (
		select 1 from unnest(` + possiblyDeliveredCausesSQL + `) possibly_delivered(cause)
		where ` + text + ` = possibly_delivered.cause
		   or right(` + text + `, length(possibly_delivered.cause) + 1) = ' ' || possibly_delivered.cause), false)`
}

var possiblyDeliveredCausesSQL = func() string {
	causes := make([]string, len(PossiblyDeliveredCauses))
	for i, cause := range PossiblyDeliveredCauses {
		causes[i] = sqlText(cause)
	}
	return `array[` + strings.Join(causes, ", ") + `]::text[]`
}()

func sqlText(text string) string {
	return `'` + strings.ReplaceAll(text, `'`, `''`) + `'`
}
