package listenerwire

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// LegionWakeReport is what the Legion daemons read on their wake lanes: a role or a session that has a
// message and no running agent, or a listener that has started. The listener and the role service write it.
//
// Messages names the messages kept for a role that the wake is for, by the event id under which each is
// kept. The sender was told that id, and the forward to the role's next holder carries it, so the start of
// the role's agent can carry it too. A wake names at most MaxLegionWakeMessages of them; a wake that keeps
// nothing names none.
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
