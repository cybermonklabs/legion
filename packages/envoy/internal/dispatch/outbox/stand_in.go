package outbox

import (
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func routedEnvelope(send *chainSend) contracts.Envelope {
	routed := send.envelope()
	if send.standIn != nil {
		routed = *send.standIn
	}
	routed.Topic = send.dest.subject
	if send.intentKey != "" {
		routed.DedupeKey = send.intentKey
	}
	if send.dest.followsThread {
		routed.Payload = followerFrame(routed.Payload)
	}
	return classifyPlannedSessionCopy(send, routed)
}

func (d Deps) replaceRefused(send *chainSend, err error) {
	d.countPublishFailure("refused")
	slog.Error("dispatch outbox: destination refused", "event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
	standIn := standInEnvelope(send.envelope())
	send.standIn = &standIn
}

// standInPayloadFieldBytes is the most one top-level field of an event's payload may encode to
// for a stand-in to keep it, unless standInWholeFields names it. It is small on purpose: a
// stand-in exists because the event was too large to send, so it keeps the fields that name the
// item - its id, its issue, its author, when it was written - and drops the body and the lists
// that made the event too large.
const standInPayloadFieldBytes = 256

// standInWholeFields names the top-level payload fields a stand-in keeps whatever they encode to:
// each is one a reader's card needs to say what the event is to that reader or how to answer it,
// and grows with something other than what made the event too large to send.
//
//   - ask_sessions, on a reply in an ask's thread, is the sessions that own the ask: each reader's
//     card tells from it whether the reply is on that reader's own ask, and so whether it carries
//     the command that answers the ask and whose turn it is (packages/envoy-client's
//     ownsRepliedAsk). It grows by one session id with each of the ask's owners, not with the
//     reply's body, and seven 36-character ids are already past standInPayloadFieldBytes.
//   - project_key and artifact_slug, on a comment on a project document, address that document:
//     a reply command posts into it (packages/envoy-client's dispatchCommentReplyWith), and a
//     reader on its own topic, which names no document, learns it from these alone. They grow
//     with the document's name, not with the comment's body: a new document's slug may run to
//     maxNewArtifactKeyBytes (api/artifacts.go) and an older one's has no bound.
//   - named_targets, on an ask.answered, is each agent and role the answer's text names: the
//     outbox sends the answer to each of them (addAnswerParties), and a named Legion
//     controller's plugin reads it to know the answer is addressed to it (packages/pi-envoy's
//     controllerInbound), which drops an agent's answer that names it nowhere. It grows by one
//     route with each party the text names, not with the answer's text, and eight session routes
//     are already past standInPayloadFieldBytes.
var standInWholeFields = map[string]bool{
	"ask_sessions": true, "project_key": true, "artifact_slug": true, "named_targets": true,
}

// standInEnvelope is item with the event's payload left out: the same topic, event id and
// payload_summary, and in place of the payload an object holding every top-level field of it
// whose encoded value is at most standInPayloadFieldBytes, and every field standInWholeFields
// names whatever its size, plus payload_omitted: true. A reader then learns which event it is
// and reads the item itself for the rest, where today it learns nothing at all.
//
// A payload that is not a JSON object - an array, a string, a number, a boolean, null, or no
// payload at all - has no field to keep, so its stand-in's payload is {"payload_omitted":true}.
// So every event has a stand-in.
func standInEnvelope(item contracts.Envelope) contracts.Envelope {
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &event) != nil || event == nil {
		// envelope encodes every event as an object, so this is an envelope it did not build.
		event = map[string]json.RawMessage{}
	}
	if string(event["type"]) == `"`+model.ControllerFeedEventType+`"` {
		manifest, _, err := contracts.DispatchControllerFeedManifest(item)
		if err == nil {
			return manifest
		}
		return item
	}
	// A payload that is not a JSON object does not decode here, and payload stays empty.
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(event["payload"], &payload)
	kept := make(map[string]json.RawMessage, len(payload)+1)
	for name, value := range payload {
		if len(value) <= standInPayloadFieldBytes || standInWholeFields[name] {
			kept[name] = value
		}
	}
	kept["payload_omitted"] = json.RawMessage("true")
	// Neither encoding can fail: every value in them is one that json.Unmarshal read whole.
	event["payload"], _ = json.Marshal(kept)
	encoded, _ := json.Marshal(event)
	item.Payload = string(encoded)
	return item
}

// followerFrame is an event's frame as the copy sent to a follower of its comment's thread carries
// it: the frame, a JSON object with at least one member (envelope, standInEnvelope), and
// follows_thread, from which the recipient's card says why it got the comment.
func followerFrame(frame string) string {
	return strings.TrimSuffix(frame, "}") + `,"follows_thread":true}`
}
