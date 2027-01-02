// Package rolenotice builds the dead letter Envoy sends the session that published a role message
// Envoy kept and dropped. It is the one renderer of it: the listener sends it for a kept copy its
// walk ends (ListenerDeadLetter), and a role service sends it for a message no session read or the
// holder refused (ServiceDeadLetter). Both are a contracts.Envelope from source envoy that names
// the message, the role, the times and the reason, and no session but its reader. What only the
// caller can work out - the key the sender gave the message, which the listener reads from how it
// kept the copy - the caller hands in (Notice.Key).
// Every copied value is bounded; listener keys retain their first 1024 escaped bytes.
// The listener sends no dead letter whose encoded size reaches 16 KiB.
// The sender is never cut, since delivery compares the letter's topic with its whole agent subject.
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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	roleCap             = 128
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
	Expired Reason = listenerwire.ReasonExpired
	// DeliveryMode: the session that held the role does not take the message's delivery mode.
	DeliveryMode Reason = "delivery_mode"
	// KeyConflict: the message's key belongs to another message or another role's withdrawn forward.
	KeyConflict Reason = "key_conflict"
	// TooLarge: the message no longer fits the bus with the data Envoy adds when it sends it to a session.
	TooLarge Reason = "too_large"
	// ForgedSource: the claimed publisher does not own the message's first-published subject.
	ForgedSource Reason = "forged_source"
	// RecipientRefused: the session that held the role took the message and refused it.
	RecipientRefused Reason = listenerwire.ReasonRecipientRefused
)

// Drop is why Envoy dropped a message. Forwarded says that Envoy started to send the message to a
// session that held the role and never confirmed the send, so that session may have it. Former says
// that a session that held the role before may have received the message, because Envoy took this
// copy from that session's subject or kept it for a repeat of a message it had kept before. Holder
// belongs to Expired: a session holds the role at the drop, and did not take the message. It is no
// id, because that session can be in a private project that the reader of the letter may not see.
// Elsewhere belongs to Expired too: another program served the role at the drop, so Envoy says that nobody
// read this copy, and nothing about who held the role.
// Mode and Unreadable belong to DeliveryMode: the mode the message asked for, and that Envoy could
// not read it. Metadata distinguishes required kept-copy identity metadata from an origin header
// in a TooLarge refusal. KeepFor gives a listener expiry's explicit keep duration. Zero means the
// ordinary hour.
type Drop struct {
	Reason     Reason
	Forwarded  bool
	Former     bool
	Holder     bool
	Elsewhere  bool
	Mode       string
	Unreadable bool
	Metadata   bool
	KeepFor    time.Duration
}

func (d Drop) received() bool {
	return d.Forwarded || d.Former || d.Reason == RecipientRefused
}

func (d Drop) expiryPeriod() string {
	switch d.KeepFor {
	case 0, time.Hour:
		return "hour"
	case 3 * time.Hour:
		return "three hours"
	default:
		return "retention period"
	}
}

func (d Drop) summary() string {
	if d.Former {
		return d.cause() + ", and a session that held the role before may have received it"
	}
	return d.cause()
}

func (d Drop) cause() string {
	switch {
	case d.Reason == KeyConflict:
		return "its key is already in use"
	case d.Reason == ForgedSource:
		return "Envoy cannot confirm the publisher that its source names"
	case d.Reason == TooLarge && d.Forwarded:
		return "it is too large for the message bus, and an earlier forward attempt may have reached a holder"
	case d.Reason == TooLarge:
		return "it is too large for the message bus"
	case d.Reason == DeliveryMode && d.Unreadable:
		return "Envoy could not read its delivery mode"
	case d.Reason == DeliveryMode:
		return "the session that held the role does not take its delivery mode"
	case d.Reason == RecipientRefused:
		return "the session that held the role refused it"
	case d.Forwarded:
		return "its " + d.expiryPeriod() + " ended before Envoy confirmed that the session that held the role got it"
	case d.Holder:
		return "its " + d.expiryPeriod() + " ended before the session that holds the role now took it"
	case d.Elsewhere:
		return "nobody read this copy of it in its " + d.expiryPeriod()
	}
	return "Envoy found no live session that holds the role after its " + d.expiryPeriod() + " ended"
}

// ReadRole tells the reader of a letter about a role where to see its holder, which the letter does
// not name.
const ReadRole = "You can use envoy_role_get to see which session holds the role before you send the message again. It names only the present holder."

// FormerHolder says that a session that lost the role may have the message.
const FormerHolder = "A session that held the role before may have received the message."

func (d Drop) explanation() string {
	if d.Former {
		return d.causeText() + " " + FormerHolder + " " + ReadRole
	}
	return d.causeText() + " " + ReadRole
}

func (d Drop) causeText() string {
	switch d.Reason {
	case KeyConflict:
		return "Envoy could not send this copy. Its key belongs to another message or another role's withdrawn forward." + d.earlierForward()
	case ForgedSource:
		return "Envoy could not confirm the publisher that the message's source names from the subject on which it was first published." + d.earlierForward()
	case TooLarge:
		if d.Metadata {
			return "The message and its required kept-copy identity metadata exceed the message bus's size limit. Envoy does not store a copy without that metadata." + d.earlierForward()
		}
		return "Envoy adds data to a message when it sends the message to a session. With that data, the message is too large for the message bus, so Envoy could not send it." + d.earlierForward()
	case DeliveryMode:
		return d.modeText()
	case RecipientRefused:
		return "The session that held the role took the message and refused it."
	}
	switch {
	case d.Forwarded:
		return "Envoy started to send the message to the session that held the role. " +
			"The " + d.expiryPeriod() + " ended before Envoy confirmed that send. The message may have reached that session."
	case d.Holder:
		return "The " + d.expiryPeriod() + " ended before the session that holds the role now took the message."
	case d.Elsewhere:
		return "Nobody read this copy of the message in its " + d.expiryPeriod() + "."
	}
	return "Envoy found no live session that holds the role after the " + d.expiryPeriod() + " ended."
}

func (d Drop) earlierForward() string {
	if d.Forwarded {
		return " An earlier forward attempt may have reached a holder."
	}
	return ""
}

func (d Drop) modeText() string {
	var text string
	switch {
	case d.Unreadable:
		text = "Envoy could not read the delivery mode of the message, so Envoy did not send it to the session that held the role."
	case d.Mode != "":
		text = "The session that held the role does not take the delivery mode " + render(d.Mode, modeCap) + "."
	default:
		text = "The session that held the role does not take the delivery mode of the message."
	}
	if d.Forwarded {
		text += " Before that, Envoy started to send the message to the session that held the role then. " +
			"Envoy did not confirm that send. The message may have reached that session."
	}
	return text
}

// KeyPrefix begins the deterministic identity used by daemon dead letters and rendered templates.
const KeyPrefix = "envoy.dead-letter."

// Notice is what a dead letter is about: the message Envoy dropped, as Envoy kept it, the role it
// was published to, the key its sender gave it, when Envoy kept it and dropped it, and why.
type Notice struct {
	Role              string
	Copy              contracts.Envelope
	Key               string
	KeptAt, DroppedAt time.Time
	Drop              Drop
}

// ListenerKey is the identity of the dead letter about the message of role that the log holds under sequence.
func ListenerKey(role string, sequence uint64) string {
	return KeyPrefix + role + "." + strconv.FormatUint(sequence, 10)
}

// ListenerDeadLetter renders n and returns its deterministic daemon-report identity.
// Session notices replace that identity with the nonce, event id and minted dedupe key stored in
// their kept cursor before publishing.
// reportTo selects a daemon's reports subject and carries the sender's bounded key in source_dedupe_key.
// It is used only when it is no longer than the sender's agent subject after JSON escaping.
func ListenerDeadLetter(n Notice, sequence uint64, reportTo string) (contracts.Envelope, string) {
	key := ListenerKey(n.Role, sequence)
	letter := n.letter(id.Keyed(key), ListenerKey(render(n.Role, roleCap), sequence), n.Drop.summary(), n.Drop.explanation(), sameKey, ShownValue(n.Key))
	if reportTo != "" && escapedLen(reportTo) <= escapedLen(letter.Topic) {
		letter.Topic, letter.SourceDedupeKey = reportTo, render(n.Key, sourceKeyCap)
	}
	return letter, key
}

const serviceKeeps = 72 * time.Hour

// ServiceDeadLetter is the dead letter a role service sends for n, under the event id and the
// dedupe key it chose when the message was sent. The letter carries both whole within noticeIDCap
// bytes and cut past it (render), which keeps two ids apart: a session's client shows the letter
// once by its event id. The role service drops a message for two reasons, RecipientRefused and
// Expired, so its letter of an expiry, and of any other reason, says that no read was recorded and
// never speaks of the listener's hour. It names the 72 hours for which a message is kept only if they
// lie between KeptAt and DroppedAt: a message that no server can read ends before them, where the
// operator of a move says so. It does not say, as the listener's letter does, that Envoy can answer a second send with the same
// key as it answered the first: the role service answers that the message ended.
func ServiceDeadLetter(n Notice, eventID, dedupeKey string) contracts.Envelope {
	summary, explanation := "no read was recorded", "No read was recorded. "+ReadRole
	switch {
	case n.Drop.Reason == RecipientRefused:
		summary, explanation = n.Drop.summary(), n.Drop.explanation()
	case n.DroppedAt.Sub(n.KeptAt) >= serviceKeeps:
		summary, explanation = summary+" in 72 hours", "Envoy kept the message for 72 hours. "+explanation
	}
	return n.letter(render(eventID, noticeIDCap), render(dedupeKey, noticeIDCap), summary, explanation, "", render(n.Key, keyCap))
}

func (n Notice) letter(eventID, dedupeKey, summary, explanation, resend, key string) contracts.Envelope {
	role, source := render(n.Role, roleCap), ShownEventID(n.Copy.EventID)
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + role + ".",
		"The event ID of the message is " + source + ".",
		Named(n.Copy),
		"Envoy kept the message at " + n.KeptAt.UTC().Format(time.RFC3339) +
			". Envoy dropped the message at " + n.DroppedAt.UTC().Format(time.RFC3339) + ".",
		explanation,
		"The key of the message is " + key + ". " + resend + SendAgain(n.Drop.Reason == TooLarge, n.Drop.received()),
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
		TraceID:        id.Keyed(eventID),
	}
}

const sameKey = "If you send the message again with the same key, Envoy can answer as it answered the first send, " +
	"and possibly no session gets the message. "

// ShownEventID is the event id of a dropped message as its letter shows it: whole within its cap,
// and cut past it, so that no id makes a letter too large to send.
func ShownEventID(eventID string) string { return render(eventID, sourceEventCap) }

// ShownValue keeps a notice's copied value within 1024 escaped bytes, without splitting a rune.
func ShownValue(value string) string {
	used, end := 0, 0
	for end < len(value) {
		escaped, size := runeEscaped(value[end:])
		if used+escaped > 1024 {
			break
		}
		used, end = used+escaped, end+size
	}
	return value[:end]
}

// SendAgain tells the reader of a letter how to send its message again: shorter where its size ended
// it, and naming itself a repeat where a session may have received it.
func SendAgain(shorter, received bool) string {
	advice := "To send the message again, send it as a new message with a new key."
	if shorter {
		advice = "To send the message again, send it as a new, shorter message with a new key."
	}
	if received {
		advice += " Say in it that it may repeat an earlier one."
	}
	return advice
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
