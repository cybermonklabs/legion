package model

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// StandInFieldBytes is the most that one field of an event's payload may encode to for a stand-in to keep
// it (StandInFrame), but for the fields that a reader needs whole, which StandInWholeFieldBytes bounds.
const StandInFieldBytes = 256

// StandInWholeFieldBytes is the most that a field a reader needs whole may encode to for a stand-in to keep
// it so. The parties that an answer of contracts.DispatchEventBodyMax can name fit in it, and a stand-in
// that holds each of its fields at this size is still a small part of NATS's default max payload.
const StandInWholeFieldBytes = 32 << 10

var standInWholeFields = map[string]bool{
	"ask_sessions": true, "project_key": true, "artifact_slug": true, "named_targets": true,
	"author": true, "target": true, "artifact_name": true, "withdrawn_answer": true,
}

var standInNamedParts = map[string]bool{"anchor": true, "suggestion": true}

// StandInFrame is frame, which NATS or the listener refused for its size, with the event's payload left
// out, so that a reader learns which event it is and reads the item itself. In place of the payload it
// carries payload_omitted: true and the payload's fields of at most StandInFieldBytes. It keeps some
// fields whole up to StandInWholeFieldBytes, since a reader needs them: those that tell who wrote the post
// and where, whose ask it answers (ask_sessions) and whom an answer names (named_targets). Past that size
// a text among them ends in "…" after its first StandInFieldBytes characters, and a list is left out: a
// session that a cut list no longer names would read that the ask is another's, while one that finds no
// list reads nothing of whose it is. The event's actor and the payload's author are held to the same
// bound, text by text, and stand there without their origin, the title and the place that a session gives
// itself. What else they hold stays, since it tells a reader on whose behalf the writer acted, and the
// frame rules which project the writer is of.
//
// left_out names a comment's anchor and its suggestion where they are missing, with the read that answers the
// comment whole. A reader's plugin that reads the body drops payload_omitted, so nothing else would then say
// that they are missing. Only a comment on an issue or a document has it: a listener withholds a person's post
// to one session that holds a field it does not know.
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

// WithoutPreviousAnswer is frame, an event, without the answer that the event's own answer replaced.
func WithoutPreviousAnswer(frame string) string {
	event := jsonObject([]byte(frame))
	payload := jsonObject(event["payload"])
	delete(payload, "previous_answer")
	event["payload"] = encodedObject(payload)
	return string(encodedObject(event))
}

func standInEvent(event map[string]json.RawMessage, inDelivery bool) map[string]json.RawMessage {
	kept := jsonObject(event["payload"])
	var leftOut []string
	for name, value := range kept {
		if name == "author" {
			value = withoutOrigin(value)
		}
		if standInWholeFields[name] {
			keepWithin(kept, name, value, StandInWholeFieldBytes)
			continue
		}
		if len(value) <= StandInFieldBytes {
			continue
		}
		delete(kept, name)
		if standInNamedParts[name] {
			leftOut = append(leftOut, name)
		}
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
	if len(leftOut) > 0 && isPlacedComment(event) {
		slices.Sort(leftOut)
		kept["left_out"], _ = json.Marshal(strings.Join(leftOut, ", ") +
			"; read the comment whole with GET /api/v1/comments/" + jsonText(kept["id"]))
	}
	event["payload"] = encodedObject(kept)
	if actor, named := event["actor"]; named {
		keepWithin(event, "actor", withoutOrigin(actor), StandInWholeFieldBytes)
	}
	return event
}

func isPlacedComment(event map[string]json.RawMessage) bool {
	kind, _, _ := strings.Cut(jsonText(event["type"]), ".")
	return (kind == "comment" || kind == "suggestion") && (jsonText(event["issue_key"]) != "" || jsonText(event["artifact_id"]) != "")
}

func keepWithin(fields map[string]json.RawMessage, name string, value json.RawMessage, limit int) {
	fields[name] = value
	if len(value) <= limit {
		return
	}
	var written string
	if json.Unmarshal(value, &written) == nil {
		if head := text.HeadRunes(written, StandInFieldBytes); head != written {
			fields[name], _ = json.Marshal(head + "…")
		}
		return
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(value, &inner) != nil {
		delete(fields, name)
		return
	}
	for part, held := range inner {
		keepWithin(inner, part, held, StandInFieldBytes)
	}
	fields[name] = encodedObject(inner)
}

func withoutOrigin(actor json.RawMessage) json.RawMessage {
	fields := jsonObject(actor)
	if _, held := fields["origin"]; !held {
		return actor
	}
	delete(fields, "origin")
	return encodedObject(fields)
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

func jsonText(encoded json.RawMessage) string {
	var text string
	_ = json.Unmarshal(encoded, &text)
	return text
}

func encodedObject(fields map[string]json.RawMessage) json.RawMessage {
	encoded, _ := json.Marshal(fields)
	return encoded
}
