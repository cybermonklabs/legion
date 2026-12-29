package model

import "encoding/json"

// StandInFieldBytes is the most that one field of an event's payload may encode to for a stand-in to keep
// it (StandInFrame), but for the fields that a reader needs whole.
const StandInFieldBytes = 256

var standInWholeFields = map[string]bool{
	"ask_sessions": true, "project_key": true, "artifact_slug": true, "named_targets": true,
	"author": true, "target": true, "artifact_name": true,
}

// StandInFrame is frame, which NATS or the listener refused for its size, with the event's payload left
// out, so that a reader learns which event it is and reads the item itself. In place of the payload it
// carries payload_omitted: true and the payload's fields of at most StandInFieldBytes. It keeps some
// fields whatever their size, since they grow with names and not with what the event says: those that tell
// who wrote the post and where, whose ask it answers (ask_sessions) and whom an answer names
// (named_targets).
//
// frame is an event, or a delivery that holds one under event. A delivery's reader takes only a complete
// post, so what is left out of one stands there in short: the body empty and marked cut (body_truncated),
// as a body to read from the item is, no mentions, and the first of its deliveries, since a comment with
// none reads as a question that wants no answer. A payload that is no JSON object has no field to keep.
func StandInFrame(frame string) string {
	fields := jsonObject([]byte(frame))
	if _, isDelivery := fields["delivery"]; !isDelivery {
		return string(encodedObject(standInEvent(fields, false)))
	}
	fields["event"] = encodedObject(standInEvent(jsonObject(fields["event"]), true))
	return string(encodedObject(fields))
}

func standInEvent(event map[string]json.RawMessage, inDelivery bool) map[string]json.RawMessage {
	kept := jsonObject(event["payload"])
	for name, value := range kept {
		if len(value) <= StandInFieldBytes || standInWholeFields[name] {
			continue
		}
		delete(kept, name)
		if !inDelivery {
			continue
		}
		switch name {
		case "body":
			kept[name], kept["body_truncated"] = json.RawMessage(`""`), json.RawMessage("true")
		case "mentions":
			kept[name] = json.RawMessage("[]")
		case "deliveries":
			kept[name] = firstOf(value)
		}
	}
	kept["payload_omitted"] = json.RawMessage("true")
	event["payload"] = encodedObject(kept)
	return event
}

func firstOf(list json.RawMessage) json.RawMessage {
	var entries []json.RawMessage
	if json.Unmarshal(list, &entries) != nil || len(entries) == 0 {
		return json.RawMessage("[]")
	}
	first, _ := json.Marshal(entries[:1])
	return first
}

func jsonObject(encoded []byte) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(encoded, &fields) != nil || fields == nil {
		return map[string]json.RawMessage{}
	}
	return fields
}

func encodedObject(fields map[string]json.RawMessage) json.RawMessage {
	encoded, _ := json.Marshal(fields)
	return encoded
}
