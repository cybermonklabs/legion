package listenerwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// LegionWakeReport is what the Legion daemons read on their wake lanes: a role or a session that has a
// message and no running agent, or a listener that has started. The listener and the role service write it.
//
// Messages names the kept messages that the wake is for, using DeliveryID.
// A wake names at most MaxLegionWakeMessages of them. A wake that keeps nothing names none, except for a Legion
// daemon's notice that no holder took and the listener kept nothing of: the daemon keeps that notice in its outbox
// row and sends it again, so such a wake, with Kept false, names the id that the listener gives the notice
// (DaemonNoticeEventID).
type LegionWakeReport struct {
	Kind     string   `json:"kind"`
	Role     string   `json:"role,omitempty"`
	Session  string   `json:"session,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	At       int64    `json:"at"`
	Kept     bool     `json:"kept,omitempty"`
	Messages []string `json:"messages,omitempty"`
}

// WakeKindRole is the kind of a report about a role with a message.
const WakeKindRole = "role_message"

// MaxLegionWakeMessages is the most messages one wake report names.
const MaxLegionWakeMessages = 32

// WakeMessages is ids as a report names them: the first MaxLegionWakeMessages distinct ids that are not
// empty, in their order, or nil.
func WakeMessages(ids ...string) []string {
	var named []string
	for _, id := range ids {
		if id == "" || slices.Contains(named, id) {
			continue
		}
		if len(named) == MaxLegionWakeMessages {
			break
		}
		named = append(named, strings.Clone(id))
	}
	return named
}

// DeliveryID is the id under which an agent's adapter shows the message that e carries, before the
// adapter gives a later copy of a message the id of the first copy it showed. For a person's own message,
// or a person's comment addressed to one session, that Dispatch delivers, it is the id of the Dispatch
// post, followed after an edit by "@" and the time of the last edit in UTC, RFC 3339 with nanoseconds. For
// any other message it is e's event id, or fallback where e carries none. The Legion wake reports and a
// root architect's start name a message by this id.
func DeliveryID(e Envelope, fallback string) string {
	if e.Source == "dispatch" {
		if post, ok := personsPostID(e.Payload); ok {
			return post
		}
	}
	if e.EventID != "" {
		return e.EventID
	}
	return fallback
}

// DaemonNoticeEventID is the event id of a notice that a Legion daemon publishes as itself on a role topic
// under the key of one of its outbox rows. The listener gives the notice this id only where the daemon's
// broker token proves origin, the daemon's session, and the notice names origin as its source session. The
// daemon computes the same id to name the notice in the start of the agent that the notice wakes.
//
// key names the row by its id and the microsecond it was created: "legion-outbox:", the id, ":" and the
// time, each a decimal number with no leading zero. After n refusals of the row's attempts, the daemon
// sends the row under the same key followed by ":r" and n. The id leaves that count out, so every attempt
// of one row has one id. Two stored copies with that id are copies of one attempt: the listener stores no
// copy of an attempt that it refuses, and the daemon sends the row under a new count only after a refusal,
// so no attempt under an earlier count left a copy that a session can show. A row whose key has no creation
// time keeps the id that the listener draws for each message.
//
// The id is the first 32 hex characters of the SHA-256 of the kind of the message, origin, topic and the
// row's key, each written as its length in bytes, ":" and itself. It is "" where origin or topic is empty,
// or key does not name a row in that form.
func DaemonNoticeEventID(origin, topic, key string) string {
	row, ok := outboxRowKey(key)
	if !ok || origin == "" || topic == "" {
		return ""
	}
	var identity strings.Builder
	for _, part := range [...]string{daemonNoticeKind, origin, topic, row} {
		identity.WriteString(strconv.Itoa(len(part)))
		identity.WriteByte(':')
		identity.WriteString(part)
	}
	sum := sha256.Sum256([]byte(identity.String()))
	return hex.EncodeToString(sum[:16])
}

const (
	daemonNoticeKind   = "legion-daemon-notice"
	outboxRowKeyPrefix = "legion-outbox:"
)

func outboxRowKey(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, outboxRowKeyPrefix)
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, ":")
	switch {
	case len(parts) == 2:
	case len(parts) == 3 && strings.HasPrefix(parts[2], "r") && keyNumber(parts[2][1:]):
	default:
		return "", false
	}
	if !keyNumber(parts[0]) || !keyNumber(parts[1]) {
		return "", false
	}
	return outboxRowKeyPrefix + parts[0] + ":" + parts[1], true
}

func keyNumber(digits string) bool {
	if digits == "" || digits[0] < '1' || digits[0] > '9' {
		return false
	}
	_, err := strconv.ParseInt(digits, 10, 64)
	return err == nil
}

func personsPostID(payload string) (string, bool) {
	var aimed struct {
		Event    json.RawMessage  `json:"event"`
		Delivery *json.RawMessage `json:"delivery"`
	}
	if json.Unmarshal([]byte(payload), &aimed) != nil {
		return "", false
	}
	if aimed.Event == nil {
		aimed.Event = json.RawMessage(payload)
	}
	var event struct {
		Type string          `json:"type"`
		Raw  json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(aimed.Event, &event) != nil {
		return "", false
	}
	var post struct {
		ID     string `json:"id"`
		Author struct {
			Kind string `json:"kind"`
		} `json:"author"`
		Direct   string `json:"direct_session_id"`
		EditedAt string `json:"edited_at"`
	}
	_ = json.Unmarshal(event.Raw, &post)
	direct := event.Type == "message.created" || event.Type == "comment.created" && post.Direct != ""
	if !direct || aimed.Delivery == nil || post.ID == "" || post.Author.Kind != "user" {
		return "", false
	}
	if post.EditedAt == "" {
		return post.ID, true
	}
	edited := post.EditedAt
	if at, err := time.Parse(time.RFC3339, edited); err == nil {
		edited = at.UTC().Format(time.RFC3339Nano)
	}
	return post.ID + "@" + edited, true
}
