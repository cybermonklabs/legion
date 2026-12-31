package frameprojects

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Reader is who a message is cut for. SeesSession, where it is set, tells which agents the reader
// sees beside its own: every agent that the text places in no project is then judged by it, also one
// that has a place for its project.
type Reader struct {
	Session           string
	SeesSession       func(id string) bool
	Sees              func(project string) bool
	SeesUnplaced      func() bool
	SeesUnknownQuote  func() bool
	SeesCutReferences func() bool
	SeesResult        func(project string) bool
	KeepsUnsourced    bool
}

func (r Reader) seesUnplaced() bool { return r.SeesUnplaced != nil && r.SeesUnplaced() }

func (r Reader) knowsSession(id string) bool {
	return id == r.Session || r.SeesSession != nil && r.SeesSession(id)
}

func (r Reader) seesSession(id string) bool { return r.knowsSession(id) || r.seesUnplaced() }

func (r Reader) hideAgents(encoded []byte, source string) ([]byte, bool, error) {
	if r.SeesSession == nil {
		return contracts.RedactDispatchActors(encoded, source, r.Sees, r.seesSession)
	}
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, false, err
	}
	shown, changed := agents.Hide(func(agent contracts.DispatchWorkflowActor) bool {
		return agent.HiddenFrom(source, r.Sees) || len(agent.Projects()) == 0 && !r.seesSession(agent.ID)
	})
	return shown, changed, nil
}

// Failure is a panic of the code that cuts a Dispatch event, with the event that it was cutting.
// It goes to a log, so EventID is a whole number or a fixed text, and Kind a type of
// contracts.DispatchEventTypes or a fixed text.
type Failure struct {
	EventID, Kind string
	Cause         any
	Stack         []byte
}

func (f *Failure) Error() string {
	return fmt.Sprintf("cutting the Dispatch event %s (%s) failed: %v", f.EventID, f.Kind, f.Cause)
}

func recoverCut(event *map[string]json.RawMessage, err *error) {
	if cause := recover(); cause != nil {
		failure := &Failure{EventID: "not-a-number", Kind: "not-a-known-type", Cause: cause, Stack: debug.Stack()}
		var id *int64
		if json.Unmarshal((*event)["id"], &id) == nil && id != nil {
			failure.EventID = strconv.FormatInt(*id, 10)
		}
		if kind := roleframe.JSONText((*event)["type"]); slices.Contains(contracts.DispatchEventTypes, kind) {
			failure.Kind = kind
		}
		*err = failure
	}
}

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
func (t Text) Cut(reader Reader) (shown []byte, err error) {
	defer recoverCut(&t.Event, &err)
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
	cut, err := reader.cutEvent(event)
	if err != nil {
		return nil, err
	}
	mentionKeys, mentionKeysHidden, err := reader.keepOwnMentionKey(t.Data)
	if err != nil {
		return nil, err
	}
	if !cut.actorHidden && !cut.payloadHidden && !mentionKeysHidden {
		return t.Data, nil
	}
	kind := roleframe.JSONText(event["type"])
	return t.encode(event, func(envelope map[string]json.RawMessage) {
		if cut.actorHidden {
			delete(envelope, "source_session")
		}
		if mentionKeysHidden {
			if len(mentionKeys) == 0 {
				delete(envelope, "mention_dedupe_keys")
			} else {
				envelope["mention_dedupe_keys"], _ = json.Marshal(mentionKeys)
			}
		}
		followerEvent := slices.Contains(followerEventTypes, kind)
		if body := cut.payload["body"]; followerEvent || !bytes.Equal(body, cut.originalBody) {
			owner := roleframe.JSONText(event["issue_key"])
			if slug := roleframe.JSONText(cut.payload["artifact_slug"]); slug != "" {
				owner = roleframe.JSONText(event["project"]) + "/" + slug
			}
			detail := roleframe.JSONText(body)
			if followerEvent && kind != subscriptionRemoveRequested {
				detail = roleframe.JSONText(cut.payload["session_id"])
			}
			envelope["payload_summary"], _ = json.Marshal(contracts.DispatchPayloadSummary(owner, kind, detail))
		}
	})
}

// CutEvent takes out of a Dispatch event what it holds that reader may not see, in event itself, and
// reports whether that changed it. It judges no event as a whole: who may read it decides its caller.
//
// On an error the event is not to be shown: it can hold what the reader may not see.
func CutEvent(event map[string]json.RawMessage, reader Reader) (changed bool, err error) {
	defer recoverCut(&event, &err)
	cut, err := reader.cutEvent(event)
	return cut.actorHidden || cut.payloadHidden, err
}

type eventCut struct {
	actorHidden, payloadHidden bool
	payload                    map[string]json.RawMessage
	originalBody               json.RawMessage
}

func (r Reader) cutEvent(event map[string]json.RawMessage) (cut eventCut, err error) {
	kind, source := roleframe.JSONText(event["type"]), roleframe.JSONText(event["project"])
	if cut.actorHidden, err = r.hideActor(event, source); err != nil {
		return cut, err
	}
	payload, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return cut, err
	}
	cut.payload, cut.originalBody = payload, payload["body"]
	projected, err := contracts.ProjectableDispatchEvent(kind).Apply(event["payload"], payload, r.Sees,
		r.SeesUnknownQuote, r.SeesCutReferences, r.seesUnplaced)
	if err != nil {
		return cut, ErrDispatchProjectUnread
	}
	sessionsHidden, err := r.hideSessions(kind, payload)
	if err != nil {
		return cut, ErrDispatchProjectUnread
	}
	resultsHidden := false
	if kind == CheckStateEventType {
		sees, keepsUnsourced := r.SeesResult, r.KeepsUnsourced
		if sees == nil {
			sees, keepsUnsourced = r.Sees, true
		}
		if resultsHidden, err = contracts.HideDispatchCheckResults(payload, sees, keepsUnsourced); err != nil {
			return cut, ErrDispatchProjectUnread
		}
	}
	recipientsHidden, err := r.keepOwnDelivery(kind, payload)
	if err != nil {
		return cut, ErrDispatchProjectUnread
	}
	if recipientsHidden && kind == messageAccepted {
		event["actor"] = json.RawMessage(`{"kind":"system","id":"` + contracts.DispatchHiddenWorkflowActorID + `"}`)
		cut.actorHidden = true
	}
	if sessionsHidden || resultsHidden || recipientsHidden {
		if projected, err = contracts.EncodeInStoredOrder(event["payload"], payload); err != nil {
			return cut, ErrDispatchProjectUnread
		}
	}
	if projected != nil {
		event["payload"] = projected
	}
	shown, agentsHidden, err := r.hideAgents(event["payload"], source)
	if err != nil {
		return cut, ErrDispatchProjectUnread
	}
	event["payload"], cut.payloadHidden = shown, projected != nil || agentsHidden
	return cut, nil
}

func (r Reader) keepOwnMentionKey(data []byte) (kept map[string]string, hidden bool, err error) {
	var keys map[string]string
	raw, _, err := roleframe.JSONField(roleframe.TrimBOM(data), "mention_dedupe_keys")
	if err == nil && len(raw) != 0 {
		err = json.Unmarshal(raw, &keys)
	}
	own, named := keys[r.Session]
	if err == nil && (len(keys) == 0 || named && len(keys) == 1) || r.seesUnplaced() {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if named {
		kept = map[string]string{r.Session: own}
	}
	return kept, true, nil
}

// WithoutListenerFields returns a message without what its Dispatch event holds for the servers alone
// (contracts.WithoutReferenceProjects), and the message itself where there is none of it.
//
// On an error the message is not to be shown: it can hold what no session may read.
func WithoutListenerFields(data []byte) (shown []byte, err error) {
	var event map[string]json.RawMessage
	defer recoverCut(&event, &err)
	if !contracts.MayHoldReferenceProjects(data) {
		return data, nil
	}
	if source, _, sourceErr := roleframe.Field(data, "source"); sourceErr == nil && source != "dispatch" {
		return data, nil
	}
	var delivery json.RawMessage
	if event, delivery, err = dispatchFrameEvent(data); err != nil {
		return nil, err
	}
	if event == nil {
		return data, nil
	}
	if _, err = roleframe.JSONObject(event["payload"]); err != nil {
		return nil, err
	}
	payload, err := contracts.WithoutReferenceProjects(event["payload"])
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	if bytes.Equal(payload, event["payload"]) {
		return data, nil
	}
	event["payload"] = payload
	return Text{Data: data, Delivery: delivery}.encode(event, func(map[string]json.RawMessage) {})
}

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

func (r Reader) hideActor(event map[string]json.RawMessage, source string) (bool, error) {
	fields, err := roleframe.JSONObject(event["actor"])
	if err != nil {
		return false, err
	}
	if _, err := roleframe.JSONObject(fields["act"]); err != nil {
		return false, err
	}
	actor, hidden, err := r.hideAgents(event["actor"], source)
	if err != nil {
		return false, ErrDispatchProjectUnread
	}
	if hidden {
		event["actor"] = actor
	}
	return hidden, nil
}

const approvalFollowers = "approval_followers"

var sessionMembers = map[string][]string{
	"project.controller_changed": {"session", "previous_session"},
	"step.recorded":              {"session"},
}

type heldRole struct {
	Session string `json:"session"`
}

func (r Reader) hideSessions(kind string, payload map[string]json.RawMessage) (bool, error) {
	changed, err := r.hideApprovalFollowers(payload)
	if err != nil {
		return false, err
	}
	others := func(id string) bool { return !r.knowsSession(id) }
	if follower, named := payload["session_id"]; named && slices.Contains(followerEventTypes, kind) &&
		others(roleframe.JSONText(follower)) && !r.seesUnplaced() {
		delete(payload, "session_id")
		changed = true
	}
	for _, member := range sessionMembers[kind] {
		id := string(payload[member])
		if id != "" && id != "null" && id != `""` && others(roleframe.JSONText(payload[member])) && !r.seesUnplaced() {
			payload[member] = json.RawMessage(`""`)
			changed = true
		}
	}
	if kind == "issue.role_holders_changed" {
		for _, member := range []string{"holders", "previous_holders"} {
			var holders []heldRole
			if raw := payload[member]; raw != nil {
				if err := json.Unmarshal(raw, &holders); err != nil {
					return false, err
				}
			}
			if slices.ContainsFunc(holders, func(role heldRole) bool { return others(role.Session) }) && !r.seesUnplaced() {
				delete(payload, member)
				changed = true
			}
		}
	}
	if raw := payload["ask_sessions"]; raw != nil {
		var followers []string
		if err := json.Unmarshal(raw, &followers); err != nil {
			return false, err
		}
		if slices.ContainsFunc(followers, others) && !r.seesUnplaced() {
			payload["ask_sessions"], _ = json.Marshal(slices.DeleteFunc(followers, others))
			changed = true
		}
	}
	return changed, nil
}

func (r Reader) hideApprovalFollowers(payload map[string]json.RawMessage) (bool, error) {
	raw, named := payload[approvalFollowers]
	if !named || r.SeesSession == nil {
		delete(payload, approvalFollowers)
		return named, nil
	}
	var followers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &followers); err != nil {
		return false, err
	}
	count := len(followers)
	maps.DeleteFunc(followers, func(id string, _ json.RawMessage) bool { return !r.seesSession(id) })
	if len(followers) == count {
		return false, nil
	}
	payload[approvalFollowers], _ = json.Marshal(followers)
	return true, nil
}

const hiddenDeliveryErrorJSON = `"the delivery failed"`

var errListEntry = errors.New("an entry of a list is no object")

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
	for _, member := range [...]string{"suppressed_route_session_id", "suppressed_route"} {
		session, addressed := strings.CutPrefix(roleframe.JSONText(payload[member]), "session:")
		if session != "" && !r.knowsSession(session) && (addressed || member != "suppressed_route") {
			delete(payload, member)
			changed = true
		}
	}
	if raw := payload["suppressed_authors"]; raw != nil {
		var authors []string
		if err := json.Unmarshal(raw, &authors); err != nil {
			return false, err
		}
		kept := slices.DeleteFunc(authors, func(session string) bool { return !r.knowsSession(session) })
		if len(kept) != len(authors) {
			payload["suppressed_authors"], _ = json.Marshal(kept)
			changed = true
		}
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
	raw := payload[field]
	if raw == nil {
		return false, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return false, err
	}
	changed := false
	for index, raw := range entries {
		entry, err := roleframe.JSONObject(raw)
		if err != nil {
			return false, err
		}
		if entry == nil {
			return false, errListEntry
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
	if session := roleframe.JSONText(delivery["session_id"]); session != "" && r.knowsSession(session) {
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
