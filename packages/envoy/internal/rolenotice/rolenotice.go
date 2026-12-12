// Package rolenotice builds the dead letter Envoy sends the session that published a role message
// Envoy dropped. It is the one renderer of that letter: the listener sends it for a kept copy its
// walk ends (ListenerDeadLetter), and a role service sends it under the complete id of its notice
// (ServiceDeadLetter). Both are a contracts.Envelope from source envoy on the sender's agent
// subject, with the same summary and text for the same drop. What only the caller can work out -
// the key the sender gave the message, which the listener reads from how it kept the copy - the
// caller hands in (Notice.Key).
package rolenotice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// Reason is why Envoy dropped a role message, which a dead letter's summary and text say and the
// claim of a kept copy names (bus.KeptRoleCursor.DeadLetter). The set is open: a reason this build
// does not know is told as an expired message, without the forwarded qualifier (Drop.known).
type Reason string

const (
	// Expired: the message's keep window ended before a session that held the role took it.
	Expired Reason = "expired"
	// DeliveryMode: the session that held the role does not take the message's delivery mode.
	DeliveryMode Reason = "delivery_mode"
	// KeyConflict: the message's key names a withdrawn forward for another role.
	KeyConflict Reason = "key_conflict"
	// Lost: the message itself is gone, and Envoy will not deliver it to any session.
	Lost Reason = "lost"
	// RecipientRefused: the session that held the role took the message and refused it.
	RecipientRefused Reason = "recipient_refused"
)

// Drop is why Envoy dropped a message, which the dead letter's summary (Summary) and text
// (Explanation) say.
type Drop struct {
	Reason Reason
	// Forwarded is a message Envoy started to forward to the session that held the role and whose
	// forward Envoy never confirmed: the stream may have stored that forward, so the message may
	// have reached that session. It qualifies a drop of every reason this build knows, since such a
	// message is dropped at the end of its keep window, inside it because the role's live holder now
	// does not take its delivery mode, at a key conflict or when it is lost.
	Forwarded bool
	// Holder is a session that held the role: for a delivery mode drop, the live session that does
	// not take the message's delivery mode; for an expired message, the live session a walk for a
	// holder found when it dropped the message, which holds the role now; for a refusal, the session
	// that refused it. It is empty where no such session is known, as for a walk with no live holder,
	// or one that sends a dead letter again and no longer knows that session.
	Holder string
	// Mode is the delivery mode the holder does not take, empty where none could be read.
	Mode string
	// Unreadable is a message whose delivery mode cannot be read unambiguously.
	Unreadable bool
	// ReadState is what the writer of the drop knows of whether a session read the message before
	// it was dropped: an open string, or nil where the writer says nothing. Any present value -
	// unknown, a value this build does not know, or the empty string - is carried on the letter
	// verbatim (contracts.Envelope.ReadState), and the text then says that Envoy cannot tell whether
	// a session read or handled the message, and claims nothing about who took it: a message whose
	// record recovery rebuilt may have been read by a session whose receipt was lost. nil keeps the
	// text that says what Envoy saw.
	ReadState *string
}

// known is d with a reason this build does not know told as Expired and without the forwarded
// qualifier: the letter names no end it cannot back, and a qualifier that came with a reason this
// build cannot read is not one it can vouch for.
func (d Drop) known() Drop {
	switch d.Reason {
	case Expired, DeliveryMode, KeyConflict, Lost, RecipientRefused:
		return d
	}
	d.Reason, d.Forwarded = Expired, false
	return d
}

// Summary is the reason the dead letter's payload_summary gives, a phrase that ends its one line.
// A delivery mode drop's is its delivery mode's whether or not its forward may have reached the
// holder (Forwarded), which the text says after it (Explanation). A lost message's says it is lost.
// An expired message's with a read state says that Envoy cannot tell whether a session read it, in
// place of who held the role while Envoy kept it.
func (d Drop) Summary() string {
	d = d.known()
	switch {
	case d.Reason == KeyConflict:
		return "its key is already in use for another role"
	case d.Reason == DeliveryMode && d.Unreadable:
		return "Envoy could not read its delivery mode"
	case d.Reason == DeliveryMode:
		return "the session that held the role does not take its delivery mode"
	case d.Reason == Lost && d.ReadState != nil:
		return "Envoy lost it and will not deliver it, and Envoy cannot tell whether a session read it first"
	case d.Reason == Lost:
		return "Envoy lost it and will not deliver it"
	case d.Reason == RecipientRefused:
		return "the session that held the role refused it"
	case d.ReadState != nil:
		return "its hour ended, and Envoy cannot tell whether a session read it first"
	case d.Forwarded:
		return "its hour ended before Envoy confirmed that the session that held the role got it"
	case d.Holder != "":
		return "its hour ended before the session that holds the role now took it"
	}
	return "no session held the role in the hour that Envoy kept it"
}

// readRole is the sentence that ends the text of a message that no longer waits for the role's
// holder: an expired, lost or refused one.
const readRole = "You can use envoy_role_get to see which session holds the role before you send the message again."

// forwardedThen is what the text of a drop for its delivery mode, or of a lost message, adds for a
// message whose forward may have reached the holder (Forwarded).
const forwardedThen = " Before that, Envoy started to send the message to the session that held the role then. " +
	"Envoy did not confirm that send. The message may have reached that session."

// Explanation is the reason the dead letter's payload gives, in sentences. A message whose forward
// may have reached the holder (Forwarded) is told of that forward whichever reason it was dropped
// for: an expired one in the sentences about its hour, and one dropped for its delivery mode, or
// lost, after the sentences of its reason. A lost message's text says it is lost and that Envoy
// will not deliver it. A present read state (ReadState) adds that Envoy cannot tell whether a
// session read or handled the message, and an expired message's text then says only that its hour
// ended, with the session that holds the role now, if a walk found one, and not that no session
// held the role or that the holder did not take it. A refusal's text gives no such sentence: the
// refusal is the holder's own answer to the message.
func (d Drop) Explanation() string {
	d = d.known()
	switch d.Reason {
	case KeyConflict:
		text := "Envoy could not send this copy because its key names a withdrawn forward for another role."
		if d.Forwarded {
			text += " An earlier forward attempt may have reached a holder."
		}
		return text + d.unknownRead()
	case DeliveryMode:
		return d.modeText() + d.unknownRead()
	case Lost:
		text := "Envoy lost the message. Envoy no longer holds it, and Envoy will not deliver it to any session."
		if d.Forwarded {
			text += forwardedThen
		}
		return text + d.unknownRead() + " " + readRole
	case RecipientRefused:
		if d.Holder != "" {
			return "Session " + d.Holder + ", which held the role, took the message and refused it. " + readRole
		}
		return "The session that held the role took the message and refused it. " + readRole
	}
	switch {
	case d.Forwarded:
		return "Envoy started to send the message to the session that held the role. " +
			"The hour ended before Envoy confirmed that send. The message may have reached that session." + d.unknownRead() + " " + readRole
	case d.ReadState != nil:
		text := "The hour that Envoy kept the message ended."
		if d.Holder != "" {
			text += " Session " + d.Holder + " holds the role now."
		}
		return text + d.unknownRead() + " " + readRole
	case d.Holder != "":
		return "The hour ended before session " + d.Holder + ", which holds the role now, took the message. " + readRole
	}
	return "No session held the role in the hour that Envoy kept the message. " + readRole
}

// modeText is the text of a drop for its delivery mode: the holder, when known, and the mode it
// does not take, or that the mode could not be read, then the forward that may have reached the
// holder before (Forwarded).
func (d Drop) modeText() string {
	subject, object, held := "The session that held the role", "the session that held the role", ""
	if d.Holder != "" {
		subject, object, held = "Session "+d.Holder, "session "+d.Holder, "Session "+d.Holder+" held the role. "
	}
	var text string
	switch {
	case d.Unreadable:
		text = held + "Envoy could not read the delivery mode of the message, so Envoy did not send it to " + object + "."
	case d.Mode != "":
		text = held + subject + " does not take the delivery mode " + d.Mode + "."
	default:
		text = held + subject + " does not take the delivery mode of the message."
	}
	if d.Forwarded {
		text += forwardedThen
	}
	return text
}

// unknownRead is the sentence, after a space, that a present read state adds to the text, and
// nothing for an absent one.
func (d Drop) unknownRead() string {
	if d.ReadState == nil {
		return ""
	}
	return " Envoy cannot tell whether a session read or handled the message before Envoy dropped it."
}

// Notice is what a dead letter is about: the message Envoy dropped, as Envoy kept it, the role it
// was published to, the key its sender gave it, when Envoy kept it and dropped it, and why.
type Notice struct {
	Role string
	// Copy is the message Envoy dropped, as Envoy kept it: the letter goes to its sender's agent
	// subject (SourceSession), names its event id, and names the message by its first line or, for
	// a message from Dispatch, by its reference (named).
	Copy contracts.Envelope
	// Key is the key the sender gave the message, which the letter quotes so the sender can send it
	// again under a new one. Only the caller can read it from how the message was kept: the
	// listener reads a takeover copy's from the message id of the copy.
	Key string
	// KeptAt is when Envoy kept the message, DroppedAt when it dropped it, which the letter names in
	// UTC and dates itself by (issued_at).
	KeptAt, DroppedAt time.Time
	Drop              Drop
}

// ListenerDeadLetter is the listener's dead letter of n, the copy stored at sequence on n.Role's
// kept lane, and the message id it is published under. Its dedupe key and its message id are both
// envoy.dead-letter.<role>.<sequence>, which no other copy has, so the stream holds one dead letter
// for each copy however many walks and listeners send it, and its event id is that key's
// (KeyedEventID).
func ListenerDeadLetter(n Notice, sequence uint64) (contracts.Envelope, string) {
	key := "envoy.dead-letter." + n.Role + "." + strconv.FormatUint(sequence, 10)
	return n.letter(KeyedEventID(key), key), key
}

// ServiceDeadLetter is the dead letter a role service sends for n under noticeID, the complete id
// of its notice, role-expired:<publication id>:<nonce>. The letter's event id and its dedupe key
// are both that id, whole: a session's client applies the letter once by its event id, and the
// notices of one publication under two nonces are two letters. It never reads the id's parts. The
// Nats-Msg-Id the letter is published under is the caller's to set.
func ServiceDeadLetter(n Notice, noticeID string) contracts.Envelope {
	return n.letter(noticeID, noticeID)
}

// letter is the dead letter of n under eventID and dedupeKey. It is a stored envelope from source
// envoy on the sender's agent subject, with no source_session of its own, so the sender's host
// shows it as a message from Envoy, and source_event_id names the message it is about. issued_at
// is when Envoy dropped the message, and read_state the drop's, verbatim, where it names one. Its
// text names the role, the message's event id, the message (named), when Envoy kept it and
// dropped it, in UTC, and why Envoy dropped it (Drop.Explanation). It ends with the message's key
// and tells the sender to send the message again as a new message under a new key: a send under
// the same key is the same request, which Envoy can answer as it answered the first one without
// sending the message to any session.
func (n Notice) letter(eventID, dedupeKey string) contracts.Envelope {
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + n.Role + ".",
		"The event ID of the message is " + n.Copy.EventID + ".",
		named(n.Copy),
		"Envoy kept the message at " + n.KeptAt.UTC().Format(time.RFC3339) +
			". Envoy dropped the message at " + n.DroppedAt.UTC().Format(time.RFC3339) + ".",
		n.Drop.Explanation(),
		"The key of the message is " + n.Key + ". " + NewKeyAdvice,
	}, "\n")
	letter := contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  n.Copy.EventID,
		Topic:          contracts.LegacyAgentSubject(n.Copy.SourceSession),
		DedupeKey:      dedupeKey,
		IssuedAt:       n.DroppedAt.UnixMilli(),
		PayloadSummary: "Envoy dropped your message to role " + n.Role + ": " + n.Drop.Summary() + ".",
		Payload:        text,
		TraceID:        id.New(),
	}
	if n.Drop.ReadState != nil {
		letter.ReadState = new(*n.Drop.ReadState)
	}
	return letter
}

// NewKeyAdvice is the sentence that ends every dead letter, after the message's key.
const NewKeyAdvice = "If you send the message again with the same key, Envoy can answer as it answered the first send, " +
	"and possibly no session gets the message. To send the message again, send it as a new message with a new key."

// KeyedEventID is the event id of an envelope several listeners publish under one message id, key:
// the first 32 hex characters of key's SHA-256, the length of an id.New. The listener's dead letter
// of a kept copy (ListenerDeadLetter) and its sweep's repeated wake report are each named so, and
// the stream keeps the first copy that reaches it, so the lines of every listener that sent one
// name the event id the stream holds.
func KeyedEventID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

// dispatchPostUnquoted is the sentence a dead letter gives after naming a Dispatch comment or
// message by its id and its reference, in place of its first line.
const dispatchPostUnquoted = "Envoy names a comment or a message from Dispatch by its ID and its reference and quotes none of it, because its author can edit or delete it."

// dispatchUnquoted is the line a dead letter gives in place of the first line of any other
// Dispatch message, which the letter names by its event id alone.
const dispatchUnquoted = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."

// named is the line of item's dead letter that says which message item is. A message from any
// source but dispatch is named by its first line: its summary cut by contracts.OneLineSummary, the
// rule the publish route cuts every summary it stores by, so a copy the route kept is quoted as it
// was stored, and a raw role publish's at the same 160 runes. A Dispatch frame's summary is the
// head of what the event carries (internal/dispatch/outbox payloadSummary), and the line quotes
// none of it. A comment's or a message's frame carries the head of the post's body, and the letter
// is written as late as the end of the message's keep window, after the post's author may have
// edited or deleted the post, so the line names the post by its id and its reference
// (dispatchPostRef), which gives the post as it is now, and says why (dispatchPostUnquoted). Every
// other Dispatch frame - an ask's, an issue's, a delivery receipt, and a post's whose event names
// no reference - is named by its event id alone, and the line says only that (dispatchUnquoted).
func named(item contracts.Envelope) string {
	if item.Source != "dispatch" {
		return "The first line of the message is: " + contracts.OneLineSummary(item.PayloadSummary)
	}
	kind, postID, ref := dispatchPostRef(item.Payload)
	if ref == "" {
		return dispatchUnquoted
	}
	return "The message is Dispatch " + kind + " " + postID + ": " + ref + ". " + dispatchPostUnquoted +
		" Read the reference to see the " + kind + " as it is now."
}

// dispatchPostKinds is the kind of post a Dispatch event carries, by the event type's first
// token, as a reference names it: a suggestion is a comment (model.CommentEventPayload).
var dispatchPostKinds = map[string]string{
	"message":    "message",
	"comment":    "comment",
	"suggestion": "comment",
}

// dispatchEvent is what dispatchPostRef reads of a Dispatch frame's payload, the whole Dispatch
// event (internal/dispatch/outbox envelope, model.Event): the event's type and issue key, and of
// the event's own payload the post's id and, for a comment on a project document, the document's
// project and slug (model.CommentEventPayload's project_key and artifact_slug).
type dispatchEvent struct {
	Type     string `json:"type"`
	IssueKey string `json:"issue_key"`
	Payload  struct {
		ID           string `json:"id"`
		ProjectKey   string `json:"project_key"`
		ArtifactSlug string `json:"artifact_slug"`
	} `json:"payload"`
}

// dispatchPostRef is the kind, the id and the reference of the post that payload, a Dispatch
// event, carries. The reference is written as Dispatch's reference graph addresses an item
// (internal/dispatch/refs itemRef): dispatch://<issue key>/<kind>/<id> for a post of an issue, and
// dispatch://<project>/artifact/<slug>/comment/<id> for a comment on a project document. All three
// are empty for a payload that does not decode as an event, for an event of no message or
// comment, and for one that lacks the post's id or its owner, so a dead letter names no reference
// it would have to guess.
func dispatchPostRef(payload string) (kind, postID, ref string) {
	var event dispatchEvent
	if json.Unmarshal([]byte(payload), &event) != nil {
		return "", "", ""
	}
	prefix, _, _ := strings.Cut(event.Type, ".")
	kind, postID = dispatchPostKinds[prefix], event.Payload.ID
	switch {
	case kind == "" || postID == "":
		return "", "", ""
	case event.IssueKey != "":
		return kind, postID, "dispatch://" + event.IssueKey + "/" + kind + "/" + postID
	case kind == "comment" && event.Payload.ProjectKey != "" && event.Payload.ArtifactSlug != "":
		return kind, postID, "dispatch://" + event.Payload.ProjectKey + "/artifact/" + event.Payload.ArtifactSlug + "/comment/" + postID
	}
	return "", "", ""
}
