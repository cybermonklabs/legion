// Package rolenotice builds the dead letter Envoy sends the session that published a role message
// Envoy dropped. It is the one renderer of that letter: the listener sends it for a kept copy its
// walk ends (ListenerDeadLetter), and a role service sends it for a message no session read or the
// holder refused (ServiceDeadLetter). Both are a contracts.Envelope from source envoy that names
// the message, the role, the times and the reason. What only the caller can work out - the key the
// sender gave the message, which the listener reads from how it kept the copy - the caller hands in
// (Notice.Key). Every field a letter copies has a cap, so its encoded body is at most 4,096 bytes,
// plus what a sender id past 128 escaped bytes adds: the sender is never cut, since its session's
// client and the listener's relay compare the letter's topic with its whole agent subject.
package rolenotice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	roleCap             = 128
	holderCap           = 128
	sourceEventCap      = 128
	keyCap              = 256
	sourceKeyCap        = 128
	modeCap             = 64
	noticeIDCap         = 192
	dispatchCopiedRunes = 160
	dispatchCopiedBytes = 960
)

const cutMark = "…~sha256:"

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

// Reason is why Envoy dropped a role message, which a dead letter's summary and text say and the
// claim of a kept copy names (bus.KeptRoleCursor.DeadLetter).
type Reason string

const (
	// Expired: the message's keep window ended before a session that held the role took it.
	Expired Reason = "expired"
	// DeliveryMode: the session that held the role does not take the message's delivery mode.
	DeliveryMode Reason = "delivery_mode"
	// KeyConflict: the message's key names a withdrawn forward for another role.
	KeyConflict Reason = "key_conflict"
	// RecipientRefused: the session that held the role took the message and refused it.
	RecipientRefused Reason = "recipient_refused"
)

// Drop is why Envoy dropped a message.
type Drop struct {
	Reason Reason
	// Forwarded is a message the listener started to forward to the session that held the role and
	// whose forward it never confirmed: the stream may have stored that forward, so the message may
	// have reached that session. It qualifies each drop the listener makes, since such a message is
	// dropped at the end of its keep window, inside it because the role's live holder now does not
	// take its delivery mode, or at a key conflict.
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
}

func (d Drop) rendered() Drop {
	d.Holder, d.Mode = render(d.Holder, holderCap), render(d.Mode, modeCap)
	return d
}

func (d Drop) summary() string {
	switch {
	case d.Reason == KeyConflict:
		return "its key is already in use for another role"
	case d.Reason == DeliveryMode && d.Unreadable:
		return "Envoy could not read its delivery mode"
	case d.Reason == DeliveryMode:
		return "the session that held the role does not take its delivery mode"
	case d.Reason == RecipientRefused:
		return "the session that held the role refused it"
	case d.Forwarded:
		return "its hour ended before Envoy confirmed that the session that held the role got it"
	case d.Holder != "":
		return "its hour ended before the session that holds the role now took it"
	}
	return "no session held the role in the hour that Envoy kept it"
}

const readRole = "You can use envoy_role_get to see which session holds the role before you send the message again."

func (d Drop) explanation() string {
	switch d.Reason {
	case KeyConflict:
		text := "Envoy could not send this copy because its key names a withdrawn forward for another role."
		if d.Forwarded {
			text += " An earlier forward attempt may have reached a holder."
		}
		return text
	case DeliveryMode:
		return d.modeText()
	case RecipientRefused:
		if d.Holder != "" {
			return "Session " + d.Holder + ", which held the role, took the message and refused it. " + readRole
		}
		return "The session that held the role took the message and refused it. " + readRole
	}
	switch {
	case d.Forwarded:
		return "Envoy started to send the message to the session that held the role. " +
			"The hour ended before Envoy confirmed that send. The message may have reached that session. " + readRole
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
		text += " Before that, Envoy started to send the message to the session that held the role then. " +
			"Envoy did not confirm that send. The message may have reached that session."
	}
	return text
}

// Notice is what a dead letter is about: the message Envoy dropped, as Envoy kept it, the role it
// was published to, the key its sender gave it, when Envoy kept it and dropped it, and why.
type Notice struct {
	Role string
	// Copy is the message Envoy dropped, as Envoy kept it: the letter goes to its sender's agent
	// subject (SourceSession), names its event id, and names the message by its first line or, for
	// a message from Dispatch, by its reference (Named).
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
// kept lane, and the message id it is published under. Its message id is
// envoy.dead-letter.<role>.<sequence> of the whole role, which no other copy has, so the stream
// holds one dead letter for each copy however many walks and listeners send it, and listeners of
// two versions send it under the same id; its event id is that key's (KeyedEventID). Its dedupe
// key is the same key with the role at its cap.
//
// reportTo is the report subject of the Legion daemon whose role publish under its own session
// asked for receipts (the listener's daemonReports), "" for every other sender. The letter goes
// there in place of the sender's agent subject, with the sender's key in source_dedupe_key, so the
// daemon maps the letter onto its notice by a field. It is taken only where its escaped bytes are
// no more than the agent subject's, so it never lengthens the body; a daemon's report subject,
// notifications.legion.<project>.reports, is shorter than the agent subject of its session,
// legion-daemon:<project>.
func ListenerDeadLetter(n Notice, sequence uint64, reportTo string) (contracts.Envelope, string) {
	seq := strconv.FormatUint(sequence, 10)
	key := "envoy.dead-letter." + n.Role + "." + seq
	drop := n.Drop.rendered()
	letter := n.letter(KeyedEventID(key), "envoy.dead-letter."+render(n.Role, roleCap)+"."+seq, drop.summary(), drop.explanation(), sameKey+newMessage)
	if reportTo != "" && escapedLen(reportTo) <= escapedLen(letter.Topic) {
		letter.Topic, letter.SourceDedupeKey = reportTo, render(n.Key, sourceKeyCap)
	}
	return letter, key
}

// ServiceDeadLetter is the dead letter a role service sends for n, under the event id and the
// dedupe key it chose when the message was sent. The letter carries both whole within noticeIDCap
// bytes and cut past it (render), which keeps two ids apart: a session's client shows the letter
// once by its event id. The role service drops a message for two reasons, RecipientRefused and
// Expired, and it keeps a message for 72 hours, so its letter of an expiry, and of any other
// reason, says that no read was recorded in that time and never speaks of the listener's hour. It
// does not say, as the listener's letter does, that Envoy can answer a second send with the same
// key as it answered the first: the role service answers that the message ended.
func ServiceDeadLetter(n Notice, eventID, dedupeKey string) contracts.Envelope {
	summary, explanation := "no read was recorded in 72 hours", "Envoy kept the message for 72 hours. No read was recorded. "+readRole
	if n.Drop.Reason == RecipientRefused {
		drop := n.Drop.rendered()
		summary, explanation = drop.summary(), drop.explanation()
	}
	return n.letter(render(eventID, noticeIDCap), render(dedupeKey, noticeIDCap), summary, explanation, newMessage)
}

func (n Notice) letter(eventID, dedupeKey, summary, explanation, advice string) contracts.Envelope {
	role, source := render(n.Role, roleCap), render(n.Copy.EventID, sourceEventCap)
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + role + ".",
		"The event ID of the message is " + source + ".",
		Named(n.Copy),
		"Envoy kept the message at " + n.KeptAt.UTC().Format(time.RFC3339) +
			". Envoy dropped the message at " + n.DroppedAt.UTC().Format(time.RFC3339) + ".",
		explanation,
		"The key of the message is " + render(n.Key, keyCap) + ". " + advice,
	}, "\n")
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  source,
		Topic:          contracts.LegacyAgentSubject(n.Copy.SourceSession),
		DedupeKey:      dedupeKey,
		IssuedAt:       n.DroppedAt.UnixMilli(),
		PayloadSummary: "Envoy dropped your message to role " + role + ": " + summary + ".",
		Payload:        text,
		TraceID:        KeyedEventID(eventID),
	}
}

const sameKey = "If you send the message again with the same key, Envoy can answer as it answered the first send, " +
	"and possibly no session gets the message. "

const newMessage = "To send the message again, send it as a new message with a new key."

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
// receipt of a message a holder's session took (cmd/listener keptRoleReceipt). A message from any
// source but dispatch is named by its first line: its summary cut by contracts.OneLineSummary, the
// rule the publish route cuts every summary it stores by, so a copy the route kept is quoted as it
// was stored, and a raw role publish's at the same 160 runes, which also keeps the line within 960
// escaped bytes. A Dispatch frame's summary is the head of what the event carries
// (internal/dispatch/outbox payloadSummary), and the line quotes none of it. A comment's or a
// message's frame carries the head of the post's body, and the letter is written as late as the
// end of the message's keep window, after the post's author may have edited or deleted the post, so
// the line names the post by its id and its reference (dispatchPostRef), which gives the post as
// it is now, and says why (dispatchPostUnquoted). Every other Dispatch frame - an ask's, an issue's,
// a delivery receipt, and a post's whose event names no reference - is named by its event id
// alone, and the line says only that (dispatchUnquoted). So is a post whose id, counted at each of
// its two places, and the reference's owner come to more than dispatchCopiedRunes runes or
// dispatchCopiedBytes escaped bytes, since a cut reference would point nowhere.
func Named(item contracts.Envelope) string {
	if item.Source != "dispatch" {
		return "The first line of the message is: " + contracts.OneLineSummary(item.PayloadSummary)
	}
	kind, postID, owner, ref := dispatchPostRef(item.Payload)
	if ref == "" {
		return dispatchUnquoted
	}
	parts := append([]string{postID, postID}, owner...)
	runes, bytes := 0, 0
	for _, part := range parts {
		runes += utf8.RuneCountInString(part)
	}
	if runes > dispatchCopiedRunes {
		return dispatchUnquoted
	}
	for _, part := range parts {
		bytes += escapedLen(part)
	}
	if bytes > dispatchCopiedBytes {
		return dispatchUnquoted
	}
	return "The message is Dispatch " + kind + " " + postID + ": " + ref + ". " + dispatchPostUnquoted +
		" Read the reference to see the " + kind + " as it is now."
}

var dispatchPostKinds = map[string]string{
	"message":    "message",
	"comment":    "comment",
	"suggestion": "comment",
}

type dispatchEvent struct {
	Type     string `json:"type"`
	IssueKey string `json:"issue_key"`
	Payload  struct {
		ID           string `json:"id"`
		ProjectKey   string `json:"project_key"`
		ArtifactSlug string `json:"artifact_slug"`
	} `json:"payload"`
}

func dispatchPostRef(payload string) (kind, postID string, owner []string, ref string) {
	var event dispatchEvent
	if json.Unmarshal([]byte(payload), &event) != nil {
		return "", "", nil, ""
	}
	prefix, _, _ := strings.Cut(event.Type, ".")
	kind, postID = dispatchPostKinds[prefix], event.Payload.ID
	project, slug := event.Payload.ProjectKey, event.Payload.ArtifactSlug
	switch {
	case kind == "" || postID == "":
		return "", "", nil, ""
	case event.IssueKey != "":
		return kind, postID, []string{event.IssueKey}, "dispatch://" + event.IssueKey + "/" + kind + "/" + postID
	case kind == "comment" && project != "" && slug != "":
		return kind, postID, []string{project, slug}, "dispatch://" + project + "/artifact/" + slug + "/comment/" + postID
	}
	return "", "", nil, ""
}
