package visible

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// DirectTo reports whether the message is one that a person wrote to reader's session alone, and so of
// no project. It is one only on an agent subject or a Dispatch form of that session. It is false for a
// message whose Dispatch event names a project. An error means that two readers can read the message
// differently.
func (c Copy) DirectTo(reader Reader) (bool, error) {
	if c.Text.Delivery == nil || !errors.Is(c.Text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return false, nil
	}
	named, err := directMessageSession(c.Text.Event, c.Text.Delivery)
	if err == nil && named == "" {
		named, err = directPostSession(c.Text.Event, c.Text.Delivery)
	}
	if err != nil || named == "" {
		return false, err
	}
	form, _ := contracts.PerSessionFormOf(c.Subject)
	ownLane := reader.is(SessionOf(c.Subject)) && (strings.HasPrefix(c.Subject, contracts.AgentTopicPrefix) || form.Kind == contracts.PerSessionFormDispatch)
	return ownLane && (reader.is(named) || c.Subject == contracts.LegacyAgentSubject(reader.Session) && named == SessionOf(c.Origin)), nil
}

// SessionOf returns the session that an agent subject or a per-session form names, and "" for every
// other subject.
func SessionOf(subject string) string {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session
	}
	rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !agent {
		return ""
	}
	if _, target, scoped := strings.Cut(rest, "."); scoped {
		return target
	}
	return rest
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
)

func directMessageSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if roleframe.JSONText(event["project"]) != "" || roleframe.JSONText(event["issue_key"]) != "" ||
		!jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "message.created" ||
		roleframe.JSONText(event["artifact_id"]) != "" {
		return "", nil
	}
	steps, err := roleframe.JSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return "", err
	}
	message, err := roleframe.JSONObject(event["payload"])
	if err != nil || message == nil {
		return "", err
	}
	target, thread := roleframe.JSONText(message["target"]), roleframe.JSONText(message["thread_target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || !jsonKeysAmong(message, directMessageKeys...) || roleframe.JSONText(message["issue_key"]) != "" || (thread != "" && thread != target) {
		return "", nil
	}
	return session, nil
}

var directPostKeys = []string{"id", "issue_key", "artifact_id", "artifact_name", "direct_session_id", "broadcast_id",
	"author", "body", "body_truncated", "reply_to", "answers", "ask_id", "thread_root_id", "created_at", "edited_at",
	"deleted_at", "deleted_by", "mentions", "deliveries", "reply_block", "reply_with"}

func directPostSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if !jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "comment.created" ||
		!jsonNull(event["issue_key"]) || !jsonNull(event["artifact_id"]) {
		return "", nil
	}
	line, err := roleframe.JSONObject(delivery)
	if err != nil || line == nil || !jsonKeysAmong(line, "attempt", "mode", "comment_id", "target") {
		return "", err
	}
	target := roleframe.JSONText(line["target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || session == "" {
		return "", nil
	}
	post, err := roleframe.JSONObject(event["payload"])
	if err != nil || post == nil {
		return "", err
	}
	if !jsonKeysAmong(post, directPostKeys...) || roleframe.JSONText(post["id"]) == "" || roleframe.JSONText(line["comment_id"]) != roleframe.JSONText(post["id"]) ||
		roleframe.JSONText(post["direct_session_id"]) != session || !jsonNull(post["issue_key"]) || !jsonNull(post["artifact_id"]) ||
		!jsonNull(post["ask_id"]) || !jsonEmptyText(post["artifact_name"]) || !jsonNullOrText(post["broadcast_id"]) {
		return "", nil
	}
	mentions, listed, err := jsonObjectList(post["mentions"])
	if err != nil || !listed || len(mentions) != 1 || roleframe.JSONText(mentions[0]["target"]) != target {
		return "", err
	}
	attempts, listed, err := jsonObjectList(post["deliveries"])
	if err != nil || !listed {
		return "", err
	}
	for _, attempt := range attempts {
		if roleframe.JSONText(attempt["target"]) != target {
			return "", nil
		}
	}
	return session, nil
}

func jsonNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func jsonNullOrText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil
}

func jsonEmptyText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil && text != nil && *text == ""
}

func jsonObjectList(raw json.RawMessage) ([]map[string]json.RawMessage, bool, error) {
	if raw == nil || jsonNull(raw) {
		return nil, true, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false, nil
	}
	objects := make([]map[string]json.RawMessage, len(items))
	for index, item := range items {
		object, err := roleframe.JSONObject(item)
		if err != nil || object == nil {
			return nil, false, err
		}
		objects[index] = object
	}
	return objects, true, nil
}

func jsonKeysAmong(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		if !slices.Contains(keys, name) {
			return false
		}
	}
	return true
}
