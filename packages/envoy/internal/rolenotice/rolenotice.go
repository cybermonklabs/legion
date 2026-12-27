// Package rolenotice builds the dead letter Envoy sends the session that published a role message
// Envoy dropped. It is the one renderer of that letter: the listener sends it for a kept copy its
// walk ends (ListenerDeadLetter), and a role service sends it under the complete id of its notice
// (ServiceDeadLetter). Both are a contracts.Envelope from source envoy on the sender's agent
// subject, with the same summary and text for the same drop and times. What only the caller can
// work out - the key the sender gave the message, which the listener reads from how it kept the
// copy - the caller hands in (Notice.Key). Every field a letter copies has a cap, so its encoded body stays
// within MaxBody of its sender whatever the inputs hold, and the one decoder of a sender notice
// (DecodeSenderNotice) refuses a body past that bound.
package rolenotice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	roleCap        = 128
	holderCap      = 128
	sourceEventCap = 128
	keyCap         = 256
	copyReserve    = 125
	sourceKeyCap   = 128
	modeCap        = 64
	noticeIDCap    = 192
	readStateCap   = 32
	bodyBound      = 4096
	senderBound    = 128
)

const cutMark = "…~sha256:"

// MaxBody is the bound of the encoded body of a letter to sender: bodyBound, plus the bytes
// json.Marshal writes for sender past senderBound, since the letter's topic carries the sender
// whole.
func MaxBody(sender string) int {
	return bodyBound + max(0, escapedLen(sender)-senderBound)
}

var asciiEscaped = func() (n [utf8.RuneSelf]int) {
	for c := range n {
		encoded, _ := json.Marshal(string(rune(c)))
		n[c] = len(encoded) - 2
	}
	return n
}()

func runeEscaped(s string) (escaped, size int) {
	r, size := utf8.DecodeRuneInString(s)
	switch {
	case r < utf8.RuneSelf:
		return asciiEscaped[r], size
	case r == utf8.RuneError && size == 1, r == '\u2028', r == '\u2029':
		return len(`\ufffd`), size
	}
	return size, size
}

func escapedLen(s string) int {
	n := 0
	for i := 0; i < len(s); {
		escaped, size := runeEscaped(s[i:])
		n += escaped
		i += size
	}
	return n
}

func render(v string, limit int) string {
	room := limit - escapedLen(cutMark) - hex.EncodedLen(16)
	used, cut := 0, 0
	for end := 0; end < len(v); {
		escaped, size := runeEscaped(v[end:])
		if used += escaped; used > limit {
			sum := sha256.Sum256([]byte(v))
			return v[:cut] + cutMark + hex.EncodeToString(sum[:16])
		}
		if end += size; used <= room {
			cut = end
		}
	}
	return v
}

func renderReadState(s string) string {
	if escapedLen(s) <= readStateCap {
		return s
	}
	return "unknown"
}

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
	// does not take its delivery mode, at a key conflict, when it is lost or when a session that held
	// the role refuses it, which may be another session than the one the forward went to.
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
	// (contracts.Envelope.ReadState) verbatim within readStateCap and as unknown past it, and the
	// text then says that Envoy cannot tell whether a session read or handled the message, and
	// claims nothing about who took it: a message whose record recovery rebuilt may have been read
	// by a session whose receipt was lost. nil keeps the text that says what Envoy saw.
	ReadState *string
}

func (d Drop) rendered() Drop {
	d.Holder, d.Mode = render(d.Holder, holderCap), render(d.Mode, modeCap)
	if d.ReadState != nil {
		d.ReadState = new(renderReadState(*d.ReadState))
	}
	return d
}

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
// place of who held the role while Envoy kept it. A letter whose kept time is unknown
// (Notice.KeptAt) gives another phrase, which claims no kept copy.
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

func (d Drop) unknownKeptSummary() string {
	text := "Envoy cannot deliver it"
	if d.ReadState != nil {
		text += ", and Envoy cannot tell whether a session read it first"
	}
	return text
}

const readRole = "You can use envoy_role_get to see which session holds the role before you send the message again."

const forwardedThen = " Before that, Envoy started to send the message to the session that held the role then. " +
	"Envoy did not confirm that send. The message may have reached that session."

// Explanation is the reason the dead letter's payload gives, in sentences. A message whose forward
// may have reached the holder (Forwarded) is told of that forward whichever reason it was dropped
// for: an expired one in the sentences about its hour, and one dropped for its delivery mode, lost
// or refused, after the sentences of its reason. A lost message's text says it is lost and that Envoy
// will not deliver it. A present read state (ReadState) adds that Envoy cannot tell whether a
// session read or handled the message, and an expired message's text then says only that its hour
// ended, with the session that holds the role now, if a walk found one, and not that no session
// held the role or that the holder did not take it. A refusal's text gives no such sentence: the
// refusal is the holder's own answer to the message. A letter whose kept time is unknown
// (Notice.KeptAt) opens with other sentences, which claim no kept copy.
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
		return d.lostExplanation("Envoy lost the message. Envoy no longer holds it, and Envoy will not deliver it to any session.")
	case RecipientRefused:
		text := "The session that held the role took the message and refused it."
		if d.Holder != "" {
			text = "Session " + d.Holder + ", which held the role, took the message and refused it."
		}
		if d.Forwarded {
			text += forwardedThen
		}
		return text + " " + readRole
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

func (d Drop) lostExplanation(text string) string {
	if d.Forwarded {
		text += forwardedThen
	}
	return text + d.unknownRead() + " " + readRole
}

func (d Drop) unknownRead() string {
	if d.ReadState == nil {
		return ""
	}
	return " Envoy cannot tell whether a session read or handled the message before Envoy dropped it."
}

// Notice is what a dead letter is about: the original message's identity and naming, its role,
// sender key, available kept-time evidence, supplied drop decision time, and reason.
type Notice struct {
	Role string
	// Copy is the message Envoy dropped, as Envoy kept it: the letter goes to its sender's agent
	// subject (SourceSession), names its event id, and names the message by its first line or, for
	// a message from Dispatch, by its reference (Named).
	Copy contracts.Envelope
	// Naming names the message in place of Copy's source, summary and payload, for a caller that no
	// longer holds them: such a Copy needs its EventID and SourceSession alone.
	Naming *contracts.NoticeNaming
	// Key is the key the sender gave the message, which the letter quotes so the sender can send it
	// again under a new one. Only the caller can read it from how the message was kept: the
	// listener reads a takeover copy's from the message id of the copy.
	Key string
	// KeptAt is the original copy's storage time, or nil where it is genuinely unknown.
	// Only a service's Lost notice accepts nil; a nonnil zero time is invalid.
	KeptAt *time.Time
	// DroppedAt is the supplied decision time. It must be nonzero; rendering reads no clock.
	DroppedAt time.Time
	Drop      Drop
	// OriginalCopy is where the stream stored the original copy of the message, by the stream's
	// identity and the copy's sequence, or nil where the caller has no proof of it. It is never the
	// place of a replacement marker or of this notice. The letter carries it in original_copy, and
	// its text then quotes Key within a cap smaller by the bytes the widest original_copy takes, so
	// MaxBody still holds. A letter that carries one must be a valid envelope, so a copy that lacks
	// either part is refused.
	OriginalCopy *contracts.EnvelopeOriginalCopy
	// ReportTo is the report subject of the Legion daemon whose role publish under its own session
	// asked for receipts (the listener's daemonReports), "" for every other sender. The letter goes
	// there in place of the sender's agent subject, with the sender's key in source_dedupe_key, so
	// the daemon maps the letter onto its notice by a field. The builder takes it only where its
	// escaped bytes are no more than the agent subject's, so MaxBody holds whatever it holds; a
	// daemon's report subject, notifications.legion.<project>.reports, is shorter than the agent
	// subject of its session, legion-daemon:<project>.
	ReportTo string
}

// ListenerDeadLetter is the listener's dead letter of n, the copy stored at sequence on n.Role's
// kept lane, and the message id it is published under. Its message id is
// envoy.dead-letter.<role>.<sequence> of the whole role, which no other copy has, so the stream
// holds one dead letter for each copy however many walks and listeners send it, and listeners of
// two versions send it under the same id; its event id is that key's (KeyedEventID). Its dedupe
// key is the same key with the role at its cap. Missing or zero kept time, zero drop time and an
// invalid original copy return an error with no envelope or message id.
func ListenerDeadLetter(n Notice, sequence uint64) (contracts.Envelope, string, error) {
	if n.KeptAt == nil {
		return contracts.Envelope{}, "", errors.New("rolenotice: a listener notice needs kept time")
	}
	seq := strconv.FormatUint(sequence, 10)
	key := "envoy.dead-letter." + n.Role + "." + seq
	letter, err := n.letter(KeyedEventID(key), "envoy.dead-letter."+render(n.Role, roleCap)+"."+seq)
	if err != nil {
		return contracts.Envelope{}, "", err
	}
	return letter, key, nil
}

// ServiceDeadLetter is the dead letter a role service sends for n under noticeID, the complete id
// of its notice, role-expired:<publication id>:<nonce>. The letter's event id and its dedupe key
// are both that id, whole within noticeIDCap bytes and cut past it (render), which keeps two ids
// apart: a session's client applies the letter once by its event id, and the notices of one
// publication under two nonces are two letters. It never reads the id's parts. The Nats-Msg-Id the
// letter is published under is the caller's to set, and keeps the id whole. Nil kept time is
// accepted only for Lost. Zero supplied times and an invalid original copy return an error with no
// envelope.
func ServiceDeadLetter(n Notice, noticeID string) (contracts.Envelope, error) {
	rendered := render(noticeID, noticeIDCap)
	return n.letter(rendered, rendered)
}

func (n Notice) letter(eventID, dedupeKey string) (contracts.Envelope, error) {
	switch {
	case n.DroppedAt.IsZero():
		return contracts.Envelope{}, errors.New("rolenotice: a notice needs drop decision time")
	case n.KeptAt == nil && n.Drop.Reason != Lost:
		return contracts.Envelope{}, errors.New("rolenotice: only a lost service notice accepts unknown kept time")
	case n.KeptAt != nil && n.KeptAt.IsZero():
		return contracts.Envelope{}, errors.New("rolenotice: kept time must not be zero")
	case n.OriginalCopy != nil && *n.OriginalCopy == (contracts.EnvelopeOriginalCopy{}):
		return contracts.Envelope{}, errors.New("rolenotice: an original copy needs a stream identity and a sequence")
	}
	role, source, drop := render(n.Role, roleCap), render(n.Copy.EventID, sourceEventCap), n.Drop.rendered()
	var timing, summary, explanation string
	if n.KeptAt != nil {
		timing = "Envoy kept the message at " + n.KeptAt.UTC().Format(time.RFC3339) + "."
		summary, explanation = drop.Summary(), drop.Explanation()
	} else {
		timing = "Envoy does not know the message's original storage time."
		summary = drop.unknownKeptSummary()
		explanation = drop.lostExplanation("Envoy cannot deliver the message. Envoy has no deliverable copy.")
	}
	timing += " Envoy dropped the message at " + n.DroppedAt.UTC().Format(time.RFC3339) + "."
	naming := n.Naming
	if naming == nil {
		naming = new(contracts.NoticeNamingOf(n.Copy))
	}
	quotedKeyCap := keyCap
	if n.OriginalCopy != nil {
		quotedKeyCap -= copyReserve
	}
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + role + ".",
		"The event ID of the message is " + source + ".",
		NamedFrom(*naming),
		timing,
		explanation,
		"The key of the message is " + render(n.Key, quotedKeyCap) + ". " + NewKeyAdvice,
	}, "\n")
	topic, sourceKey := contracts.LegacyAgentSubject(n.Copy.SourceSession), ""
	if n.ReportTo != "" && escapedLen(n.ReportTo) <= escapedLen(topic) {
		topic, sourceKey = n.ReportTo, render(n.Key, sourceKeyCap)
	}
	letter := contracts.Envelope{
		EventID:         eventID,
		Source:          "envoy",
		SourceEventID:   source,
		SourceDedupeKey: sourceKey,
		Topic:           topic,
		DedupeKey:       dedupeKey,
		IssuedAt:        n.DroppedAt.UnixMilli(),
		PayloadSummary:  droppedSummary + role + ": " + summary + ".",
		Payload:         text,
		TraceID:         KeyedEventID(eventID),
		ReadState:       drop.ReadState,
	}
	if n.OriginalCopy == nil {
		return letter, nil
	}
	letter.OriginalCopy = *n.OriginalCopy
	if err := letter.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("rolenotice: a letter with an original copy is no valid envelope: %w", err)
	}
	return letter, nil
}

// NewKeyAdvice is the sentence that ends every dead letter, after the message's key.
const NewKeyAdvice = "If you send the message again with the same key, Envoy can answer as it answered the first send, " +
	"and possibly no session gets the message. To send the message again, send it as a new message with a new key."

// KeyedEventID is the event id drawn from key alone: the first 32 hex characters of key's SHA-256,
// the length of an id.New, so every envelope built from one key carries one event id. The
// listener's dead letter of a kept copy (ListenerDeadLetter) and its sweep's repeated wake report,
// which several listeners publish under one message id, key, are each named so, and the stream
// keeps the first copy that reaches it, so the lines of every listener that sent one name the
// event id the stream holds. The listener's too-large notice is named so too, from its stream and
// sequence.
func KeyedEventID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

const dispatchPostUnquoted = "Envoy names a comment or a message from Dispatch by its ID and its reference and quotes none of it, because its author can edit or delete it."

const dispatchUnquoted = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."

// Named is the line that says which message item is, in a dead letter and in the listener's
// receipt of a message a holder's session took (cmd/listener keptRoleReceipt): NamedFrom of the
// naming that contracts.NoticeNamingOf gives item.
func Named(item contracts.Envelope) string {
	return NamedFrom(contracts.NoticeNamingOf(item))
}

// NamedFrom is the line that says which message n names: its first line, or a Dispatch comment or
// message by its id and reference, or any other Dispatch event by its event id alone. The letter is
// written as late as the end of the message's keep window, after a post's author may have edited or
// deleted it, so the line quotes no post and says why (dispatchPostUnquoted). It cuts a first line
// and drops a reference past the bounds of contracts.NoticeNaming, so the body stays within MaxBody
// whatever n holds.
func NamedFrom(n contracts.NoticeNaming) string {
	switch {
	case n.Form == contracts.NoticeNamingSummary:
		return "The first line of the message is: " + contracts.OneLineSummary(n.Summary)
	case n.Form != contracts.NoticeNamingDispatchPost || n.Validate("dispatch") != nil:
		return dispatchUnquoted
	}
	ref := "dispatch://" + n.IssueKey + "/" + n.PostKind + "/" + n.PostID
	if n.IssueKey == "" {
		ref = "dispatch://" + n.ProjectKey + "/artifact/" + n.ArtifactSlug + "/comment/" + n.PostID
	}
	return "The message is Dispatch " + n.PostKind + " " + n.PostID + ": " + ref + ". " + dispatchPostUnquoted +
		" Read the reference to see the " + n.PostKind + " as it is now."
}

// ErrMalformed is DecodeSenderNotice's refusal of a notice it cannot take.
var ErrMalformed = errors.New("rolenotice: malformed sender notice")

// DecodeSenderNotice is the one decoder of a sender notice stored on subject, a kept session
// subject (bus.KeptSessionSubject): a body past MaxBody of the sender that subject names, read
// before anything else, and a body that is no valid stored envelope are malformed. A reader of
// such notices takes the bound from here and keeps no copy of it.
func DecodeSenderNotice(subject string, body []byte) (contracts.Envelope, error) {
	rest, kept := strings.CutPrefix(subject, contracts.KeptSessionSubjectPrefix)
	_, sender, named := strings.Cut(rest, ".")
	if !kept || !named || sender == "" {
		return contracts.Envelope{}, fmt.Errorf("%w: %s names no sender", ErrMalformed, subject)
	}
	if bound := MaxBody(sender); len(body) > bound {
		return contracts.Envelope{}, fmt.Errorf("%w: its body of %d bytes passes %d, the bound for sender %s", ErrMalformed, len(body), bound, sender)
	}
	var letter contracts.Envelope
	if err := json.Unmarshal(body, &letter); err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	if err := contracts.ValidateWire(body); err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	if err := letter.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return letter, nil
}

const droppedSummary = "Envoy dropped your message to role "

// SenderNoticeReason returns the reason that the summary of the sender notice stored on subject
// states: Expired, Lost or RecipientRefused. A letter that states none of them, or states one under
// another read state than its own, is malformed. A recovery reads the letters that earlier builds
// stored, so a change of one of these reasons' phrases (Drop.Summary, and a lost letter's with an
// unknown kept time) must keep the old one readable here for as long as the stream keeps such a
// letter.
func SenderNoticeReason(subject string, body []byte) (Reason, error) {
	letter, err := DecodeSenderNotice(subject, body)
	if err != nil {
		return "", err
	}
	if letter.Source == "envoy" && strings.HasPrefix(letter.PayloadSummary, droppedSummary) {
		for _, reason := range []Reason{Expired, Lost, RecipientRefused} {
			for _, drop := range []Drop{{}, {Forwarded: true}, {Holder: "any"}} {
				drop.Reason, drop.ReadState = reason, letter.ReadState
				if strings.HasSuffix(letter.PayloadSummary, ": "+drop.Summary()+".") {
					return reason, nil
				}
			}
		}
		if strings.HasSuffix(letter.PayloadSummary, ": "+(Drop{ReadState: letter.ReadState}).unknownKeptSummary()+".") {
			return Lost, nil
		}
	}
	return "", fmt.Errorf("%w: its summary %q states no expiry, loss or refusal", ErrMalformed, letter.PayloadSummary)
}
