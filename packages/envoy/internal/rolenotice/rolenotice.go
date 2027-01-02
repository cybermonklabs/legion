// Package rolenotice builds the dead letter that the role service sends the session that published a
// role message which no session read in its 72 hours, or which the holder refused. The letter names
// the message, the role, the times and the reason, and no session but its reader.
// Every value that it copies is bounded. The sender is never cut, since delivery compares the
// letter's topic with its whole agent subject.
package rolenotice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	roleCap             = 128
	sourceEventCap      = 128
	keyCap              = 256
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

const readRole = "You can use envoy_role_get to see which session holds the role before you send the message again. It names only the present holder."

// Notice is what a dead letter is about: the message as Envoy kept it, the role it was published to,
// the key its sender gave it, and when Envoy kept it and dropped it. Refused says that the session
// that held the role took the message and refused it. Otherwise no read was recorded in 72 hours.
type Notice struct {
	Role              string
	Copy              contracts.Envelope
	Key               string
	KeptAt, DroppedAt time.Time
	Refused           bool
}

// DeadLetter is the letter of n, under the event id and the dedupe key that the role service chose when
// the message was sent. It carries both whole up to 192 bytes and cut past that, in a way that keeps
// two ids apart, since a session's client shows a letter once by its event id.
func DeadLetter(n Notice, eventID, dedupeKey string) contracts.Envelope {
	eventID = render(eventID, noticeIDCap)
	summary, explanation := "no read was recorded in 72 hours", "Envoy kept the message for 72 hours. No read was recorded."
	again := "To send the message again, send it as a new message with a new key."
	if n.Refused {
		summary, explanation = "the session that held the role refused it", "The session that held the role took the message and refused it."
		again += " Say in it that it may repeat an earlier one."
	}
	role, source := render(n.Role, roleCap), ShownEventID(n.Copy.EventID)
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + role + ".",
		"The event ID of the message is " + source + ".",
		named(n.Copy),
		"Envoy kept the message at " + n.KeptAt.UTC().Format(time.RFC3339) +
			". Envoy dropped the message at " + n.DroppedAt.UTC().Format(time.RFC3339) + ".",
		explanation + " " + readRole,
		"The key of the message is " + render(n.Key, keyCap) + ". " + again,
	}, "\n")
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  source,
		Topic:          contracts.LegacyAgentSubject(n.Copy.SourceSession),
		DedupeKey:      render(dedupeKey, noticeIDCap),
		IssuedAt:       n.DroppedAt.UnixMilli(),
		PayloadSummary: "Envoy dropped your message to role " + role + ": " + summary + ".",
		Payload:        text,
		TraceID:        id.Keyed(eventID),
	}
}

// ShownEventID is the event id of a dropped message as its letter shows it: whole within its cap,
// and cut past it, so that no id makes a letter too large to send.
func ShownEventID(eventID string) string { return render(eventID, sourceEventCap) }

const dispatchPostUnquoted = "Envoy names a comment or a message from Dispatch by its ID and its reference and quotes none of it, because its author can edit or delete it."

const dispatchUnquoted = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."

func named(item contracts.Envelope) string {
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
