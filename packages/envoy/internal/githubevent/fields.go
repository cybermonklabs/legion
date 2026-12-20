package githubevent

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// BOM is the byte order mark a writer may put before a frame's JSON. The plugins' shared
// transport reads a frame through TextDecoder, which drops it, so the listener reads past it too.
var BOM = []byte("\xef\xbb\xbf")

// ErrAmbiguousKey is ExactField's answer for a field that a frame names under more than
// one top-level key, or under a key that differs from the field's name only in case.
var ErrAmbiguousKey = errors.New("a frame names the field under more than one key, or under a key that differs from its name in case")

// ErrPrototypeKey is ExactField's answer for a frame with a top-level key that reads as
// "__proto__", however its escapes spell it. The plugin's envelope read
// (packages/envoy-client/src/delivery.ts, InboundEnvelopeSchema, a zod object with .passthrough())
// copies each key the schema does not name onto the envelope by assignment, so that key's value
// becomes the envelope's prototype, and every field the frame does not hold itself - the topic, the
// payload - is read through it: a field no reader of the frame's own keys can see.
var ErrPrototypeKey = errors.New(`a frame holds a "__proto__" key, whose fields the plugin reads as the envelope's own`)

// IsJSON reports whether data, past one leading byte order mark, is JSON encoding/json reads
// (json.Valid). A frame it is not is either text JSON.parse refuses too, such as an object with
// text after it or a misspelt literal, or a document nested deeper than 10,000. The edge withholds
// such a frame on an agent subject unless the relay's read tells it a role message whose topic is
// a role lane or an agent subject, which is judged by its role (cmd/listener's readRoleFrame and
// roleFrameVerdict), and names no repository for such a GitHub event, as it did when it read both
// with encoding/json; on any other subject it judges such a frame by the topic cmd/listener's
// exactFrameTopic reads, or by its subject when it names none, as it judged it then.
func IsJSON(data []byte) bool {
	return json.Valid(bytes.TrimPrefix(data, BOM))
}

// ExactField is the string value of the top-level field key of the JSON object that data
// holds past one leading byte order mark, as the plugins read a frame, and whether data names it
// (ExactString).
func ExactField(data []byte, key string) (string, bool, error) {
	return ExactString(bytes.TrimPrefix(data, BOM), key)
}

// ExactPayload is the JSON document a frame's payload holds: the string under its exact
// top-level "payload" key (ExactField), and false for a frame that names none or whose
// payload is no JSON encoding/json reads (json.Valid: text JSON.parse refuses too, which the plugin
// shows raw for a GitHub event and only as unrecognised for a Dispatch one, or a document nested
// deeper than 10,000). A GitHub event's and a Dispatch event's payloads are each such a document
// (Repository, cmd/listener's dispatchFrameEvent).
func ExactPayload(data []byte) (json.RawMessage, bool, error) {
	payload, named, err := ExactField(data, "payload")
	if err != nil || !named {
		return nil, false, err
	}
	doc := json.RawMessage(payload)
	if !json.Valid(doc) {
		return nil, false, nil
	}
	return doc, true, nil
}

// ExactString is the string value of the top-level field key of the JSON object doc, read by
// its exact key as JSON.parse reads one (exactJSONField), and whether doc names it: false for a doc
// that is no JSON object, that has no key, or whose value under it is null, empty or no string.
func ExactString(doc []byte, key string) (string, bool, error) {
	value, found, err := exactJSONField(doc, key)
	if err != nil || !found {
		return "", false, err
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil || text == "" {
		return "", false, nil
	}
	return text, true, nil
}

// exactJSONField is the raw value of the top-level field key of the JSON object doc, read by its
// exact key as JSON.parse reads one, and whether doc names it: false for a doc that is no JSON
// object (TopLevelFields, the reader cmd/listener's readRoleFrame reads through too) or that has
// no key. It reads the fields of an object with text after it, which IsJSON judges. A doc
// whose top-level keys hold key more than once, or hold a key that equals key ignoring case as
// encoding/json matches a key into a struct field (strings.EqualFold) and is not key, is
// ErrAmbiguousKey whatever its values: JSON.parse takes the last key, encoding/json the last
// of any case, and another reader the first, so no read of such a field is the one every reader
// of the frame makes. A doc with a top-level "__proto__" key is ErrPrototypeKey, whichever
// field is asked for.
func exactJSONField(doc []byte, key string) (json.RawMessage, bool, error) {
	var value json.RawMessage
	found, ambiguous, prototype := false, false, false
	_, err := TopLevelFields(doc, func(token, raw []byte) {
		name := Key(token)
		if name == "__proto__" {
			prototype = true
			return
		}
		if !strings.EqualFold(name, key) {
			return
		}
		if name != key || found {
			ambiguous = true
			return
		}
		found, value = true, raw
	})
	switch {
	case err != nil:
		return nil, false, nil
	case prototype:
		return nil, false, ErrPrototypeKey
	case ambiguous:
		return nil, false, ErrAmbiguousKey
	}
	return value, found, nil
}
