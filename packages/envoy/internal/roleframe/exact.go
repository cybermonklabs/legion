package roleframe

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

// ErrAmbiguousKey identifies a message that two readers can read differently.
var ErrAmbiguousKey = errors.New("a frame names the field under more than one key, or under a key that differs from its name in case")

// ErrPrototypeKey identifies a message whose fields a JavaScript reader can take from a nested object.
var ErrPrototypeKey = errors.New(`a frame holds a "__proto__" key, whose fields the plugin reads as the envelope's own`)

// Field reads a top-level text field of a message, past one leading byte order mark.
// It reports false for a field that is absent, empty or no text, and for a message that is no
// JSON object.
func Field(data []byte, key string) (string, bool, error) {
	return JSONString(TrimBOM(data), key)
}

// Payload reads the JSON document that a message's payload field holds as text.
// It reports false for a payload that is absent or no JSON.
func Payload(data []byte) (json.RawMessage, bool, error) {
	payload, named, err := Field(data, "payload")
	if err != nil || !named {
		return nil, false, err
	}
	doc := json.RawMessage(payload)
	if !json.Valid(doc) {
		return nil, false, nil
	}
	return doc, true, nil
}

// JSONString reads a top-level text field of a JSON object as Field does, but takes no byte order
// mark.
func JSONString(doc []byte, key string) (string, bool, error) {
	value, found, err := JSONField(doc, key)
	if err != nil || !found {
		return "", false, err
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil || text == "" {
		return "", false, nil
	}
	return text, true, nil
}

// JSONField finds the raw value of a top-level field of a JSON object. The value borrows from doc.
func JSONField(doc []byte, key string) (json.RawMessage, bool, error) {
	var value json.RawMessage
	found, ambiguous, prototype := false, false, false
	_, err := topLevelJSONFields(doc, func(token, raw []byte) {
		name := JSONKey(token)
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

// JSONObject reads every top-level field of a JSON object. It returns nil for a document that is
// none. The values borrow from doc.
func JSONObject(doc []byte) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	folded := map[string]bool{}
	ambiguous, prototype := false, false
	_, err := topLevelJSONFields(doc, func(token, raw []byte) {
		name := JSONKey(token)
		if name == "__proto__" {
			prototype = true
			return
		}
		fold := FoldedKey(name)
		if folded[fold] {
			ambiguous = true
			return
		}
		folded[fold], fields[name] = true, raw
	})
	switch {
	case err != nil:
		return nil, nil
	case prototype:
		return nil, ErrPrototypeKey
	case ambiguous:
		return nil, ErrAmbiguousKey
	}
	return fields, nil
}

// FoldedKey returns the text that key shares with every key that strings.EqualFold holds equal to it.
func FoldedKey(key string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, key)
}

// JSONText returns the text that raw holds, or nothing where raw is absent or no text.
func JSONText(raw json.RawMessage) string {
	var text string
	if raw == nil || json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}
