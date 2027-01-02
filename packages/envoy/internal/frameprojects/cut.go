package frameprojects

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Reader is who a message is cut for. What names a session of Replaced counts as naming the reader.
type Reader struct {
	Session           string
	Replaced          []string
	Sees              func(project string) bool
	SeesUnplaced      func() bool
	SeesUnknownQuote  func() bool
	SeesCutReferences func() bool
	SeesResult        func(project string) bool
	KeepsUnsourced    bool

	seesListed      func(session string) bool
	readsDeliveryOf func(target, session, state string) bool
	ownsAgent       func(session string) bool
	keepsUnheld     bool
}

func (r Reader) seesUnplaced() bool { return r.SeesUnplaced != nil && r.SeesUnplaced() }

// Is reports whether what names session names r.
func (r Reader) Is(session string) bool {
	return session == r.Session || slices.Contains(r.Replaced, session)
}

func (r Reader) seesSession(id string) bool { return r.Is(id) || r.seesUnplaced() }

func (r Reader) knowsSession(id string) bool {
	return r.Is(id) || r.seesListed != nil && r.seesListed(id) && (r.ownsAgent == nil || r.ownsAgent(id))
}

// HideSessions takes out of the payload of an event what it says of a session that seesSession refuses, for a reader of Dispatch's
// event lists or of a page's live socket, and reports whether that changed it. It takes what Cut takes for a session that reads the
// event from the listener, with these differences: a hidden session is blank where Cut leaves the member out, a list of sessions keeps
// those that seesSession takes, a delivery keeps the ids of its session and its envelope and loses its title and its errors alone, also
// where ownsAgent refuses its session. One to a role that names no session loses its title, which can be that of any session that holds
// the role. One that readsDelivery (access.ReadsDelivery, access.ReadsMessageDelivery) refuses reads as KeptForRole. One to
// a role whose holder refused it, and is a session that seesSession or ownsAgent refuses, reads as RefusedByNobody, where keepsUnheld says
// what Dispatch does with one that nobody holds the role for. A failed one of a comment to an agent that ownsAgent refuses reads as
// FailedToNobody. The authors of the event are not its to judge.
func HideSessions(
	kind string, payload map[string]json.RawMessage, sees, seesSession, ownsAgent func(string) bool, keepsUnheld bool,
	readsDelivery func(target, session, state string) bool,
) (bool, error) {
	reader := Reader{Sees: sees, seesListed: seesSession, readsDeliveryOf: readsDelivery, keepsUnheld: keepsUnheld}
	sessionsHidden, err := reader.hideSessions(kind, payload)
	if err != nil {
		return false, err
	}
	reader.ownsAgent = ownsAgent
	deliveriesHidden, err := reader.hideDeliveries(kind, payload)
	return sessionsHidden || deliveriesHidden, err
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
	commentAccepted             = "comment.accepted"
	messageAccepted             = "message.accepted"
	stepRecorded                = "step.recorded"
	subscriptionRemoveRequested = "subscription.remove_requested"
)

var followerEventTypes = []string{
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
	subscriptionRemoveRequested, "subscription.removed",
}

func (t Text) allowsSources(sees func(project string) bool) bool {
	return len(t.SourceProjects) > 0 && !slices.ContainsFunc(t.SourceProjects, func(project string) bool { return !sees(project) })
}

// Cut returns the message without what its Dispatch event holds that the reader may not see, and
// the text itself where there is nothing to cut.
//
// It does not ask whether the reader may see the message at all. So the caller asks Projects first,
// together with Undelivered and the projects of the subject, and nobody who may not see one of them
// gets the text. It leaves what the event holds for the servers alone (WithoutListenerFields).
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
	kind, source := roleframe.JSONText(event["type"]), roleframe.JSONText(event["project"])
	actorHidden, err := reader.hideActor(event, source)
	if err != nil {
		return nil, err
	}
	payload, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return nil, err
	}
	followerEvent := slices.Contains(followerEventTypes, kind)
	originalBody := payload["body"]
	projected, err := contracts.ProjectableDispatchEvent(kind).Apply(event["payload"], payload, reader.Sees,
		reader.SeesUnknownQuote, reader.SeesCutReferences, func(contracts.DispatchReference) bool {
			return t.allowsSources(reader.Sees) || reader.seesUnplaced()
		})
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	sessionsHidden, err := reader.hideSessions(kind, payload)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	resultsHidden := false
	if kind == CheckStateEventType {
		sees, keepsUnsourced := reader.SeesResult, reader.KeepsUnsourced
		if sees == nil {
			sees, keepsUnsourced = reader.Sees, true
		}
		if resultsHidden, err = contracts.HideDispatchCheckResults(payload, sees, keepsUnsourced || t.allowsSources(sees)); err != nil {
			return nil, ErrDispatchProjectUnread
		}
	}
	recipientsHidden, err := reader.keepOwnDelivery(kind, payload)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	if recipientsHidden && (kind == commentAccepted || kind == messageAccepted) {
		event["actor"] = json.RawMessage(`{"kind":"system","id":"` + contracts.DispatchHiddenWorkflowActorID + `"}`)
		actorHidden = true
	}
	attemptHidden := kind == stepRecorded && payload["attempt"] != nil && !reader.seesUnplaced()
	if attemptHidden {
		delete(payload, "attempt")
	}
	if sessionsHidden || resultsHidden || recipientsHidden || attemptHidden {
		if projected, err = contracts.EncodeInStoredOrder(event["payload"], payload); err != nil {
			return nil, ErrDispatchProjectUnread
		}
	}
	if projected != nil {
		event["payload"] = projected
	}
	redacted, payloadActorHidden, err := contracts.RedactDispatchActors(event["payload"], source, reader.Sees, reader.seesSession)
	if err != nil {
		return nil, ErrDispatchProjectUnread
	}
	mentionKeys, mentionKeysHidden, err := reader.keepOwnMentionKey(t.Data)
	if err != nil {
		return nil, err
	}
	if !actorHidden && projected == nil && !payloadActorHidden && !mentionKeysHidden {
		return t.Data, nil
	}
	event["payload"] = redacted
	return t.encode(event, func(envelope map[string]json.RawMessage) {
		if actorHidden {
			delete(envelope, "source_session")
		}
		if mentionKeysHidden {
			if len(mentionKeys) == 0 {
				delete(envelope, "mention_dedupe_keys")
			} else {
				envelope["mention_dedupe_keys"], _ = json.Marshal(mentionKeys)
			}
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

func (r Reader) keepOwnMentionKey(data []byte) (kept map[string]string, hidden bool, err error) {
	var keys map[string]string
	raw, _, err := roleframe.JSONField(roleframe.TrimBOM(data), "mention_dedupe_keys")
	if err == nil && len(raw) != 0 {
		err = json.Unmarshal(raw, &keys)
	}
	kept = maps.Clone(keys)
	maps.DeleteFunc(kept, func(id, _ string) bool { return !r.Is(id) })
	if err == nil && len(kept) == len(keys) || r.seesUnplaced() {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return kept, true, nil
}

// WithoutListenerFields returns a message without what its Dispatch event holds for the servers alone,
// and the message itself where there is none of it: the list of protecting projects beside the payload
// (contracts.ProtectedProjectsField), and what contracts.WithoutReferenceProjects takes out of the payload.
// sources are the projects that the shown text speaks of and no longer names (contracts.SourceProjects).
//
// On an error the message is not to be shown: it can hold what no session may read, or its list of
// protecting projects cannot be read (ErrProtectedProjectsUnread).
func WithoutListenerFields(data []byte) (shown []byte, sources []string, err error) {
	var event map[string]json.RawMessage
	defer recoverCut(&event, &err)
	if !contracts.MayHoldReferenceProjects(data) && !bytes.Contains(data, []byte(contracts.ProtectedProjectsField)) {
		return data, nil, nil
	}
	if source, _, sourceErr := roleframe.Field(data, "source"); sourceErr == nil && source != "dispatch" {
		return data, nil, nil
	}
	var delivery json.RawMessage
	if event, delivery, err = dispatchFrameEvent(data); err != nil {
		return nil, nil, err
	}
	if event == nil {
		return data, nil, nil
	}
	if _, err = protectedProjects(event); err != nil {
		return nil, nil, err
	}
	fields, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return nil, nil, err
	}
	payload, err := contracts.WithoutReferenceProjects(event["payload"])
	if err != nil {
		return nil, nil, ErrDispatchProjectUnread
	}
	if _, listed := event[contracts.ProtectedProjectsField]; !listed && bytes.Equal(payload, event["payload"]) {
		return data, nil, nil
	}
	sources = contracts.SourceProjects(fields, roleframe.JSONText(event["type"]) == CheckStateEventType)
	delete(event, contracts.ProtectedProjectsField)
	event["payload"] = payload
	shown, err = Text{Data: data, Delivery: delivery}.encode(event, func(map[string]json.RawMessage) {})
	return shown, sources, err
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
	actor, hidden, err := contracts.RedactDispatchActors(event["actor"], source, r.Sees, r.seesSession)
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
	"check_in.changed":           {"session_id", "previous_session_id"},
	"check_in.reminded":          {"session_id"},
	"issue.role_failed":          {"session"},
	"project.controller_changed": {"session", "previous_session"},
	stepRecorded:                 {"session"},
}

const blankSession = `""`

func (r Reader) hideSessions(kind string, payload map[string]json.RawMessage) (bool, error) {
	changed, err := r.hideApprovalFollowers(payload)
	if err != nil {
		return false, err
	}
	others := func(id string) bool { return !r.knowsSession(id) }
	if follower, named := payload["session_id"]; named && slices.Contains(followerEventTypes, kind) &&
		others(roleframe.JSONText(follower)) && !r.seesUnplaced() {
		if r.seesListed != nil {
			payload["session_id"] = json.RawMessage(blankSession)
		} else {
			delete(payload, "session_id")
		}
		changed = true
	}
	for _, member := range sessionMembers[kind] {
		id := string(payload[member])
		if id != "" && id != "null" && id != blankSession && others(roleframe.JSONText(payload[member])) && !r.seesUnplaced() {
			payload[member] = json.RawMessage(blankSession)
			changed = true
		}
	}
	if kind == "issue.role_holders_changed" {
		for _, member := range []string{"holders", "previous_holders"} {
			hidden, err := r.hideHolders(payload, member, others)
			if err != nil {
				return false, err
			}
			changed = changed || hidden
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
	if !named || r.seesListed == nil {
		delete(payload, approvalFollowers)
		return named, nil
	}
	var followers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &followers); err != nil {
		return false, err
	}
	count := len(followers)
	maps.DeleteFunc(followers, func(id string, _ json.RawMessage) bool { return !r.knowsSession(id) })
	if len(followers) == count {
		return false, nil
	}
	payload[approvalFollowers], _ = json.Marshal(followers)
	return true, nil
}

func (r Reader) hideHolders(payload map[string]json.RawMessage, member string, others func(id string) bool) (bool, error) {
	var holders []map[string]json.RawMessage
	if raw := payload[member]; raw != nil {
		if err := json.Unmarshal(raw, &holders); err != nil {
			return false, err
		}
	}
	hidden := func(holder map[string]json.RawMessage) bool { return others(roleframe.JSONText(holder["session"])) }
	if !slices.ContainsFunc(holders, hidden) || r.seesUnplaced() {
		return false, nil
	}
	if r.seesListed == nil {
		delete(payload, member)
		return true, nil
	}
	payload[member], _ = json.Marshal(slices.DeleteFunc(holders, hidden))
	return true, nil
}

const hiddenDeliveryErrorJSON = `"` + contracts.HiddenDeliveryCause + `"`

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
	target := roleframe.JSONText(payload["target"])
	switch {
	case contracts.IsDispatchReceiptEvent(kind):
		none := `""`
		if kind == "comment.delivery" {
			none = `null`
		}
		refused, failed := r.refusedUnseen(payload, target), r.failedToNobody(payload, kind, target)
		switch {
		case refused && r.keepsUnheld:
			keptReceipt(payload, none)
		case refused:
			RefusedByNobody(payload, target, none, false)
		}
		return r.hideDelivery(payload, target, none) || refused || failed, nil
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
	hide := func(delivery map[string]json.RawMessage, target, none string) bool {
		if !r.readsDelivery(target, roleframe.JSONText(delivery["session_id"]), roleframe.JSONText(delivery["state"])) {
			return KeptForRole(delivery, none)
		}
		if r.refusedUnseen(delivery, target) {
			return RefusedByNobody(delivery, target, none, r.keepsUnheld)
		}
		failed := r.failedToNobody(delivery, kind, target)
		return r.hideDelivery(delivery, target, none) || failed
	}
	deliveriesHidden, err := r.hideEach(payload, "deliveries", func(delivery map[string]json.RawMessage, target string) bool {
		return hide(delivery, target, none)
	})
	if err != nil {
		return false, err
	}
	mentionsHidden, err := r.hideEach(payload, "mentions", func(mention map[string]json.RawMessage, target string) bool {
		return strings.HasPrefix(roleframe.JSONText(mention["target"]), "role:") && hide(mention, target, `null`)
	})
	return changed || deliveriesHidden || mentionsHidden, err
}

func (r Reader) hideEach(payload map[string]json.RawMessage, field string, hide func(entry map[string]json.RawMessage, target string) bool) (bool, error) {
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
		target := roleframe.JSONText(entry["target"])
		if target == "" {
			target = roleframe.JSONText(payload["target"])
		}
		if !hide(entry, target) {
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

// readsDelivery says that the reader may read what became of a delivery to target that reached session, and is in state. For a reader
// of Dispatch that is access.ReadsDelivery, and the listener judges by the same rule. An edge listener knows nothing of its reader's projects
// beyond those that a frame names, so it gives each (SeesResult is nil there).
func (r Reader) readsDelivery(target, session, state string) bool {
	if r.readsDeliveryOf != nil {
		return r.readsDeliveryOf(target, session, state)
	}
	role, routed := strings.CutPrefix(target, "role:")
	return !routed || r.SeesResult == nil || session != "" && r.Is(session) ||
		!slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return !r.SeesResult(project) })
}

// writtenOfDelivery are the members of a delivery that say what was sent, and nothing of what became of it.
var writtenOfDelivery = []string{"comment_id", "message_id", "target", "attempt", "delivery", "created_at", "requested_by", "body"}

// KeptForRole gives a delivery to a role, or a mention of one, the form of one that Dispatch keeps for whoever holds the role next,
// whatever became of it, so that it doesn't tell whether anybody holds the role. A message to an agent that isn't the reader's own takes the
// same form, so that it doesn't tell whether there is such an agent. none is the session_id of one that reached nobody:
// `""` for a delivery of a message, and `null` for one of a comment, which has no accepted_at and no accepted_as until a session takes
// it. A member that it doesn't know is left out. It reports whether that changed delivery.
func KeptForRole(delivery map[string]json.RawMessage, none string) bool {
	waiting := waitingForRole(none)
	changed := false
	for member, raw := range delivery {
		kept, stays := waiting[member]
		switch {
		case slices.Contains(writtenOfDelivery, member) || stays && string(raw) == kept:
			continue
		case stays:
			delivery[member] = json.RawMessage(kept)
		default:
			delete(delivery, member)
		}
		changed = true
	}
	return changed
}

func (r Reader) failedToNobody(delivery map[string]json.RawMessage, kind, target string) bool {
	agent, direct := strings.CutPrefix(target, "session:")
	return direct && r.ownsAgent != nil && !r.ownsAgent(agent) && !strings.HasPrefix(kind, "message.") && FailedToNobody(delivery)
}

// FailedToNobody gives a failed attempt to tell an agent of a comment the form of one to an id that nobody has, so that it doesn't tell
// whether there is such an agent. It leaves an attempt that did not fail as it is, and reports whether it changed delivery.
func FailedToNobody(delivery map[string]json.RawMessage) bool {
	if roleframe.JSONText(delivery["state"]) != "failed" {
		return false
	}
	_, changed := delivery["first_tried_at"]
	delete(delivery, "first_tried_at")
	for member, nobodys := range map[string]string{
		"session_id": `null`, "envelope_id": `null`, "duplicate": `false`, "reply_id": `null`, "resolve_error": `null`,
		"error": hiddenDeliveryErrorJSON, "title": `""`,
	} {
		if raw, held := delivery[member]; held && string(raw) != nobodys {
			delivery[member], changed = json.RawMessage(nobodys), true
		}
	}
	return changed
}

func waitingForRole(none string) map[string]string {
	waiting := map[string]string{
		"state": `"queued"`, "session_id": none, "envelope_id": `null`, "duplicate": `false`, "error": `null`, "resolve_error": `null`,
		"reply_id": `null`,
	}
	if none != `null` {
		waiting["accepted_at"], waiting["accepted_as"] = `null`, `null`
	}
	return waiting
}

// RefusedByNobody gives a delivery to the role of target that the role's holder refused, or a mention of the role, the form of one to a
// role that nobody holds, so that it doesn't tell that somebody does. kept says that Dispatch sends to roles through the role service, which
// keeps what nobody holds the role for, and the listener refuses it. none is as for KeptForRole. It reports whether that changed delivery.
func RefusedByNobody(delivery map[string]json.RawMessage, target, none string, kept bool) bool {
	if kept {
		return KeptForRole(delivery, none)
	}
	unheld, _ := json.Marshal(contracts.NoRoleHolder(strings.TrimPrefix(target, "role:")))
	changed := false
	for member, nobodys := range map[string]string{
		"session_id": none, "envelope_id": `null`, "duplicate": `false`, "reply_id": `null`, "title": `""`,
		"error": string(unheld), "resolve_error": string(unheld),
	} {
		raw, held := delivery[member]
		if reason := strings.HasSuffix(member, "error"); held && string(raw) != nobodys && (!reason || roleframe.JSONText(raw) != "") {
			delivery[member], changed = json.RawMessage(nobodys), true
		}
	}
	return changed
}

func keptReceipt(payload map[string]json.RawMessage, none string) {
	for member, kept := range waitingForRole(none) {
		if _, held := payload[member]; held {
			payload[member] = json.RawMessage(kept)
		}
	}
	delete(payload, "error")
}

func (r Reader) refusedUnseen(delivery map[string]json.RawMessage, target string) bool {
	if r.seesListed == nil || !strings.HasPrefix(target, "role:") {
		return false
	}
	refuser := contracts.RefusingHolder(cmp.Or(roleframe.JSONText(delivery["error"]), roleframe.JSONText(delivery["resolve_error"])))
	return refuser != "" && !r.knowsSession(refuser)
}

func (r Reader) seesDelivery(session, target string) bool {
	if session != "" || r.seesListed == nil {
		return session != "" && r.knowsSession(session)
	}
	if addressed, direct := strings.CutPrefix(target, "session:"); direct {
		return r.knowsSession(addressed)
	}
	project := contracts.RoleProject(strings.TrimPrefix(target, "role:"))
	return project == contracts.NoProject || r.Sees(project)
}

func (r Reader) hideDelivery(delivery map[string]json.RawMessage, target, none string) bool {
	session := roleframe.JSONText(delivery["session_id"])
	seen := r.seesDelivery(session, target)
	if seen && (r.seesListed == nil || session != "" || strings.HasPrefix(target, "session:")) {
		return false
	}
	changed := false
	hide := func(field, shape string) {
		if raw, held := delivery[field]; held && string(raw) != shape {
			delivery[field] = json.RawMessage(shape)
			changed = true
		}
	}
	if r.seesListed == nil {
		hide("session_id", none)
		hide("envelope_id", `null`)
	}
	hide("title", `""`)
	if seen {
		return changed
	}
	for _, field := range [...]string{"error", "resolve_error"} {
		if roleframe.JSONText(delivery[field]) != "" {
			hide(field, hiddenDeliveryErrorJSON)
		}
	}
	return changed
}
