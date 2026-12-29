package frameprojects

import (
	"bytes"
	"encoding/json"
	"maps"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Cut returns the message without what its Dispatch event holds of the projects that sees refuses,
// and the text itself where there is nothing to cut.
//
// It does not ask whether the reader may see the message at all. So the caller asks Projects first,
// together with the projects of the subject, and nobody who may not see one of them gets the text.
//
// seesUnknownReplySource says whether the reader may see a quoted reply whose project the event
// does not name; nil is no.
//
// On an error the message is not to be shown: it can hold what the reader may not see.
func (t Text) Cut(sees func(project string) bool, seesUnknownReplySource func() bool) ([]byte, error) {
	if t.SourceErr != nil {
		return nil, t.SourceErr
	}
	if t.EventErr != nil {
		return nil, t.EventErr
	}
	kind := roleframe.JSONText(t.Event["type"])
	projection := contracts.ProjectableDispatchEvent(kind)
	if !projection.Needed() {
		return t.Data, nil
	}
	payload, err := roleframe.JSONObject(t.Event["payload"])
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return t.Data, nil
	}
	originalBody := payload["body"]
	projected, err := projection.Apply(t.Event["payload"], payload, sees, seesUnknownReplySource)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	if projected == nil {
		return t.Data, nil
	}
	document := roleframe.TrimBOM(t.Data)
	envelope, err := roleframe.JSONObject(document)
	if err != nil {
		return nil, err
	}
	if envelope == nil {
		return nil, ErrDispatchProjectUnread
	}
	stored := []byte(roleframe.JSONText(envelope["payload"]))
	storedEvent := stored
	if t.Delivery != nil {
		targeted, err := roleframe.JSONObject(stored)
		if err != nil {
			return nil, err
		}
		storedEvent = targeted["event"]
	}
	shown := maps.Clone(t.Event)
	shown["payload"] = projected
	event, err := contracts.EncodeInStoredOrder(storedEvent, shown)
	if err == nil && t.Delivery != nil {
		event, err = contracts.EncodeInStoredOrder(stored, map[string]json.RawMessage{"event": event, "delivery": t.Delivery})
	}
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	envelope["payload"], _ = json.Marshal(string(event))
	if body := payload["body"]; !bytes.Equal(body, originalBody) {
		owner := roleframe.JSONText(t.Event["issue_key"])
		if slug := roleframe.JSONText(payload["artifact_slug"]); slug != "" {
			owner = roleframe.JSONText(t.Event["project"]) + "/" + slug
		}
		summary := contracts.DispatchPayloadSummary(owner, kind, roleframe.JSONText(body))
		envelope["payload_summary"], _ = json.Marshal(summary)
	}
	cut, err := contracts.EncodeInStoredOrder(document, envelope)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	return cut, nil
}
