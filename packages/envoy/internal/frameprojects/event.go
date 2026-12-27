package frameprojects

import (
	"bytes"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Event is a Dispatch event that a message carries. The zero Event is no event.
type Event struct {
	// Project owns the event. It is empty where the event names no project.
	Project string
	// Child is the project of the issue that a child event tells its parent of, where it is not
	// Project. Such an event is of both projects.
	Child string

	fields   map[string]json.RawMessage
	delivery json.RawMessage
}

// ReadEvent reads the Dispatch event in a message's payload, and reports whether it holds one.
// An event whose own fields do not settle its projects is ErrDispatchProjectUnread.
func ReadEvent(data []byte) (Event, bool, error) {
	payload, named, err := Payload(data)
	if err != nil || !named {
		return Event{}, false, err
	}
	frame, err := exactJSONObject(payload)
	if err != nil || frame == nil {
		return Event{}, false, err
	}
	event := Event{fields: frame}
	if raw, targeted := frame["delivery"]; targeted {
		if len(frame) != 2 || frame["event"] == nil {
			return Event{}, false, nil
		}
		if event.fields, err = exactJSONObject(frame["event"]); err != nil || event.fields == nil {
			return Event{}, false, err
		}
		event.delivery = raw
	}
	if !contracts.DispatchPayloadIsEvent(payload) {
		return Event{}, false, nil
	}
	if event.Project, event.Child, err = eventProjects(event.fields); err != nil {
		return Event{}, false, err
	}
	return event, true, nil
}

func eventProjects(event map[string]json.RawMessage) (owner, child string, err error) {
	owner, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", ErrDispatchProjectUnread
		}
		owner = issueProject
	}
	if contracts.IsDispatchChildEvent(jsonText(event["type"])) {
		fields, err := exactJSONObject(event["payload"])
		if err != nil {
			return "", "", err
		}
		childProject, ok := contracts.IssueProject(jsonText(fields[contracts.DispatchChildKeyField]))
		if !ok || issueKey == "" {
			return "", "", ErrDispatchProjectUnread
		}
		if childProject != owner {
			child = childProject
		}
	}
	return owner, child, nil
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
)

// DirectMessageTo reports whether an event that names no project is a message in sessionID's own
// conversation, which is of no project. A key that Dispatch does not write on such a message makes
// the answer false.
func (event Event) DirectMessageTo(sessionID string) (bool, error) {
	target := "session:" + sessionID
	if event.delivery == nil || !jsonKeysAmong(event.fields, directMessageEventKeys...) ||
		jsonText(event.fields["type"]) != "message.created" || jsonText(event.fields["artifact_id"]) != "" {
		return false, nil
	}
	steps, err := exactJSONObject(event.delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return false, err
	}
	message, err := exactJSONObject(event.fields["payload"])
	if err != nil || message == nil {
		return false, err
	}
	thread := jsonText(message["thread_target"])
	return jsonKeysAmong(message, directMessageKeys...) && jsonText(message["issue_key"]) == "" &&
		jsonText(message["target"]) == target && (thread == "" || thread == target), nil
}

// Cut returns data, the message that the event was read from, without what its event holds of the
// projects that sees refuses. It returns nil where there is nothing to cut.
// seesUnknownReplySource says whether the reader may see a quoted reply whose project the event
// does not name; nil is no.
//
// On an error nothing was cut, and data still holds what the reader may not see.
// Cut changes the event: read it again to cut it for another reader.
func (event Event) Cut(data []byte, sees func(project string) bool, seesUnknownReplySource func() bool) ([]byte, error) {
	projection := contracts.ProjectableDispatchEvent(jsonText(event.fields["type"]))
	if !projection.Needed() {
		return nil, nil
	}
	payload, err := exactJSONObject(event.fields["payload"])
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, nil
	}
	originalBody := payload["body"]
	projected, err := projection.Apply(payload, sees, seesUnknownReplySource)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	if projected == nil {
		return nil, nil
	}
	event.fields["payload"] = projected
	encodedEvent, err := json.Marshal(event.fields)
	if err == nil && event.delivery != nil {
		encodedEvent, err = json.Marshal(map[string]json.RawMessage{"event": encodedEvent, "delivery": event.delivery})
	}
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	envelope, err := exactJSONObject(roleframe.TrimBOM(data))
	if err != nil {
		return nil, err
	}
	if envelope == nil {
		return nil, ErrDispatchProjectUnread
	}
	envelope["payload"], _ = json.Marshal(string(encodedEvent))
	if body := payload["body"]; !bytes.Equal(body, originalBody) {
		owner := jsonText(event.fields["issue_key"])
		if slug := jsonText(payload["artifact_slug"]); slug != "" {
			owner = jsonText(event.fields["project"]) + "/" + slug
		}
		summary := contracts.DispatchPayloadSummary(owner, jsonText(event.fields["type"]), jsonText(body))
		envelope["payload_summary"], _ = json.Marshal(summary)
	}
	cut, err := json.Marshal(envelope)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	return cut, nil
}
