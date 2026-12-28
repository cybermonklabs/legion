package frameprojects

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Reader is who a message is cut for.
type Reader struct {
	// Session is the id of the reading session, which always sees that it follows an ask or a thread.
	Session string
	// Sees answers for one project. An empty name asks for what no project is recorded for.
	Sees func(project string) bool
	// SeesUnplaced answers for a session or a referenced item whose project the event does not name,
	// and SeesUnknownQuote for such a quoted reply. Nil is no.
	SeesUnplaced, SeesUnknownQuote func() bool
	// SeesResult answers for the project that recorded a check's result. An empty name asks for a
	// result whose project the event does not say, unless KeepsUnsourced leaves such an event whole.
	// Nil answers as Sees does, and leaves it whole.
	SeesResult     func(project string) bool
	KeepsUnsourced bool
}

func (r Reader) seesUnplaced() bool { return r.SeesUnplaced != nil && r.SeesUnplaced() }

const (
	messageAccepted             = "message.accepted"
	subscriptionRemoveRequested = "subscription.remove_requested"
)

var followerEventTypes = []string{
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
	subscriptionRemoveRequested, "subscription.removed",
}

// Cut returns the message without what its Dispatch event holds that the reader may not see, and
// the text itself where there is nothing to cut.
//
// On an error the message is not to be shown: it can hold what the reader may not see.
func (t Text) Cut(reader Reader) ([]byte, error) {
	if t.SourceErr != nil {
		return nil, t.SourceErr
	}
	if t.EventErr != nil {
		return nil, t.EventErr
	}
	if t.Event == nil {
		return t.Data, nil
	}
	event := maps.Clone(t.Event)
	kind, source := roleframe.JSONText(event["type"]), roleframe.JSONText(event["project"])
	actorHidden, err := hideActor(event, source, reader.Sees)
	if err != nil {
		return nil, err
	}
	payload, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return nil, err
	}
	followerEvent := slices.Contains(followerEventTypes, kind)
	var follower json.RawMessage
	if followerEvent {
		follower = payload["session_id"]
	}
	originalBody, sessions := payload["body"], payload["ask_sessions"]
	projected, err := contracts.ProjectableDispatchEvent(kind).Apply(event["payload"], payload, source, reader.Sees,
		reader.SeesUnknownQuote, func(string, string) bool { return reader.seesUnplaced() })
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	followersChanged, err := reader.keepOwnFollower(payload, follower, sessions)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	recipientsChanged, err := reader.keepOwnDelivery(kind, payload)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	// Who accepts a message is the session that got it, so its name leaves with session_id.
	if recipientsChanged && kind == messageAccepted {
		event["actor"] = json.RawMessage(`{"kind":"system","id":"` + contracts.DispatchHiddenWorkflowActorID + `"}`)
		actorHidden = true
	}
	resultsChanged := false
	if kind == CheckStateEventType {
		sees, keepsUnsourced := reader.SeesResult, reader.KeepsUnsourced
		if sees == nil {
			sees, keepsUnsourced = reader.Sees, true
		}
		if resultsChanged, err = contracts.HideDispatchCheckResults(payload, sees, keepsUnsourced); err != nil {
			return nil, ErrDispatchProjectUnread
		}
	}
	if followersChanged || recipientsChanged || resultsChanged {
		if projected, err = contracts.EncodeInStoredOrder(event["payload"], payload); err != nil {
			return nil, ErrDispatchProjectUnread
		}
	}
	if projected != nil {
		event["payload"] = projected
	}
	redacted, payloadActorHidden, err := contracts.RedactDispatchActors(event["payload"], source, reader.Sees)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	if !actorHidden && projected == nil && !payloadActorHidden {
		return t.Data, nil
	}
	event["payload"] = redacted
	return t.encode(event, func(envelope map[string]json.RawMessage) {
		if actorHidden {
			delete(envelope, "source_session")
		}
		if body := payload["body"]; followerEvent || !bytes.Equal(body, originalBody) {
			owner := roleframe.JSONText(event["issue_key"])
			if slug := roleframe.JSONText(payload["artifact_slug"]); slug != "" {
				owner = source + "/" + slug
			}
			detail := roleframe.JSONText(body)
			if followerEvent && kind != subscriptionRemoveRequested {
				detail = roleframe.JSONText(payload["session_id"])
			}
			envelope["payload_summary"], _ = json.Marshal(contracts.DispatchPayloadSummary(owner, kind, detail))
		}
	})
}

// WithoutListenerFields returns a message without what its Dispatch event stores for the listener
// alone (contracts.ListenerFields), and the message itself where there is none of it.
//
// On an error the message is not to be shown: it can hold what no session may read.
func WithoutListenerFields(data []byte) ([]byte, error) {
	fields := contracts.ListenerFields()
	if !slices.ContainsFunc(fields, func(field string) bool { return bytes.Contains(data, []byte(field)) }) {
		return data, nil
	}
	if source, _, err := roleframe.Field(data, "source"); err == nil && source != "dispatch" {
		return data, nil
	}
	event, delivery, err := dispatchFrameEvent(data)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return data, nil
	}
	payload, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return nil, err
	}
	held := len(payload)
	maps.DeleteFunc(payload, func(name string, _ json.RawMessage) bool { return slices.Contains(fields, name) })
	if len(payload) == held {
		return data, nil
	}
	if event["payload"], err = contracts.EncodeInStoredOrder(event["payload"], payload); err != nil {
		return nil, ErrDispatchProjectUnread
	}
	return Text{Data: data, Delivery: delivery}.encode(event, func(map[string]json.RawMessage) {})
}

// encode returns the message with event in the place of its own, and with what alter changes in its
// envelope.
func (t Text) encode(event map[string]json.RawMessage, alter func(envelope map[string]json.RawMessage)) ([]byte, error) {
	document := roleframe.TrimBOM(t.Data)
	envelope, err := roleframe.JSONObject(document)
	if err != nil {
		return nil, err
	}
	if envelope == nil {
		return nil, ErrDispatchProjectUnread
	}
	if envelope["payload"], err = t.encodePayload([]byte(roleframe.JSONText(envelope["payload"])), event); err != nil {
		return nil, err
	}
	alter(envelope)
	encoded, err := contracts.EncodeInStoredOrder(document, envelope)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	return encoded, nil
}

func (t Text) encodePayload(stored []byte, event map[string]json.RawMessage) (json.RawMessage, error) {
	storedEvent := stored
	if t.Delivery != nil {
		targeted, err := roleframe.JSONObject(stored)
		if err != nil {
			return nil, err
		}
		storedEvent = targeted["event"]
	}
	payload, err := contracts.EncodeInStoredOrder(storedEvent, event)
	if err == nil && t.Delivery != nil {
		payload, err = contracts.EncodeInStoredOrder(stored, map[string]json.RawMessage{"event": payload, "delivery": t.Delivery})
	}
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	encoded, _ := json.Marshal(string(payload))
	return encoded, nil
}

func hideActor(event map[string]json.RawMessage, source string, sees func(string) bool) (bool, error) {
	fields, err := roleframe.JSONObject(event["actor"])
	if err != nil {
		return false, err
	}
	if _, err := roleframe.JSONObject(fields["act"]); err != nil {
		return false, err
	}
	actor, hidden, err := contracts.RedactDispatchActors(event["actor"], source, sees)
	if err != nil {
		return false, ErrDispatchProjectUnread
	}
	if hidden {
		event["actor"] = actor
	}
	return hidden, nil
}

func (r Reader) keepOwnFollower(payload map[string]json.RawMessage, follower, sessions json.RawMessage) (bool, error) {
	changed := false
	if follower != nil {
		_, shown := payload["session_id"]
		own := roleframe.JSONText(follower) == r.Session
		if own && !shown {
			payload["session_id"] = follower
			changed = true
		} else if !own && shown && !r.seesUnplaced() {
			delete(payload, "session_id")
			changed = true
		}
	}
	if sessions == nil {
		return changed, nil
	}
	var followers []string
	if err := json.Unmarshal(sessions, &followers); err != nil {
		return false, err
	}
	own := slices.DeleteFunc(followers, func(id string) bool { return id != r.Session })
	if len(own) != len(followers) {
		if r.seesUnplaced() {
			return changed, nil
		}
		sessions, _ = json.Marshal(own)
	}
	if bytes.Equal(payload["ask_sessions"], sessions) {
		return changed, nil
	}
	payload["ask_sessions"] = sessions
	return true, nil
}

const hiddenDeliveryErrorJSON = `"the delivery failed"`

// keepOwnDelivery holds the sessions that a post was delivered to by the rule of keepOwnFollower. A hidden one
// takes the shape that a delivery without a session has, and the state of the delivery stays.
func (r Reader) keepOwnDelivery(kind string, payload map[string]json.RawMessage) (bool, error) {
	shown := maps.Clone(payload)
	changed, err := r.hideDeliveries(kind, payload)
	if err != nil || !changed {
		return false, err
	}
	if r.seesUnplaced() {
		maps.Copy(payload, shown)
		return false, nil
	}
	return true, nil
}

func (r Reader) hideDeliveries(kind string, payload map[string]json.RawMessage) (bool, error) {
	switch {
	case kind == "message.delivery" || kind == messageAccepted || kind == "message.withdrawn":
		return r.hideDelivery(payload, `""`), nil
	case kind == "comment.delivery":
		return r.hideDelivery(payload, `null`), nil
	case !strings.HasPrefix(kind, "comment.") && !strings.HasPrefix(kind, "suggestion.") && !strings.HasPrefix(kind, "message."):
		return false, nil
	}
	changed := false
	if session := roleframe.JSONText(payload["suppressed_route_session_id"]); session != "" && session != r.Session {
		delete(payload, "suppressed_route_session_id")
		changed = true
	}
	none := `null`
	if strings.HasPrefix(kind, "message.") {
		none = `""`
	}
	deliveriesHidden, err := r.hideEach(payload, "deliveries", none, func(map[string]json.RawMessage) bool { return true })
	if err != nil {
		return false, err
	}
	mentionsHidden, err := r.hideEach(payload, "mentions", `null`, func(mention map[string]json.RawMessage) bool {
		return strings.HasPrefix(roleframe.JSONText(mention["target"]), "role:")
	})
	return changed || deliveriesHidden || mentionsHidden, err
}

func (r Reader) hideEach(payload map[string]json.RawMessage, field, none string, holds func(map[string]json.RawMessage) bool) (bool, error) {
	var entries []json.RawMessage
	if raw := payload[field]; raw == nil || json.Unmarshal(raw, &entries) != nil {
		return false, nil
	}
	changed := false
	for index, raw := range entries {
		entry, err := roleframe.JSONObject(raw)
		if err != nil {
			return false, err
		}
		if !holds(entry) || !r.hideDelivery(entry, none) {
			continue
		}
		if entries[index], err = contracts.EncodeInStoredOrder(raw, entry); err != nil {
			return false, err
		}
		changed = true
	}
	if changed {
		payload[field], _ = json.Marshal(entries)
	}
	return changed, nil
}

func (r Reader) hideDelivery(delivery map[string]json.RawMessage, none string) bool {
	if session := roleframe.JSONText(delivery["session_id"]); session != "" && session == r.Session {
		return false
	}
	changed := false
	hide := func(field, shape string) {
		if raw, held := delivery[field]; held && string(raw) != shape {
			delivery[field] = json.RawMessage(shape)
			changed = true
		}
	}
	hide("session_id", none)
	hide("title", `""`)
	hide("envelope_id", `null`)
	for _, field := range [...]string{"error", "resolve_error"} {
		if roleframe.JSONText(delivery[field]) != "" {
			hide(field, hiddenDeliveryErrorJSON)
		}
	}
	return changed
}
