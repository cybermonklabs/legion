package reviewer

import (
	"encoding/json"
)

// The JSON schemas of the replies, built for the text's kind. agentloop holds every schema a call
// sends to the structured-output subset both providers enforce, and sends it on openai-chat in
// OpenAI's strict mode, so each keeps that subset's rules: every object closed, every property
// required, and no keyword outside the subset. A structured reply writes an object's properties
// in the order its schema gives them, so each object gives them in the order the prompt names
// them.

type property struct {
	name   string
	schema any
}

// properties are an object schema's properties, which encode as one JSON object in their order.
type properties []property

func (p properties) MarshalJSON() ([]byte, error) {
	encoded := []byte{'{'}
	for i, prop := range p {
		if i > 0 {
			encoded = append(encoded, ',')
		}
		name, err := json.Marshal(prop.name)
		if err != nil {
			return nil, err
		}
		schema, err := json.Marshal(prop.schema)
		if err != nil {
			return nil, err
		}
		encoded = append(append(append(encoded, name...), ':'), schema...)
	}
	return append(encoded, '}'), nil
}

// object is a JSON schema of an object with properties, in their order, each of them required,
// and no other property.
func object(props ...property) map[string]any {
	required := make([]string, len(props))
	for i, prop := range props {
		required[i] = prop.name
	}
	return map[string]any{"type": "object", "properties": properties(props), "required": required, "additionalProperties": false}
}

// arrayOf is a JSON schema of an array of items.
func arrayOf(items any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

var (
	stringSchema  = map[string]any{"type": "string"}
	booleanSchema = map[string]any{"type": "boolean"}
)

// textSchema is a text of kind as a reply writes it: an ask's or a decision block's question,
// options and choice, an issue's title and spec, and any other kind's body. An option is its
// label and its description, with no id: an option's id is the server's (OptionWords).
func textSchema(kind Kind) map[string]any {
	switch {
	case kind.asks():
		option := object(property{"label", stringSchema}, property{"description", stringSchema})
		return object(property{"body", stringSchema}, property{"options", arrayOf(option)}, property{"multiple", booleanSchema})
	case kind == KindIssue:
		return object(property{"title", stringSchema}, property{"body", stringSchema})
	default:
		return object(property{"body", stringSchema})
	}
}

// rewriteSchema is a rewrite's reply: the text.
func rewriteSchema(kind Kind) json.RawMessage {
	return mustJSON(textSchema(kind))
}

// defineSchema is a definition's reply: one definition for each item of the words.
var defineSchema = mustJSON(object(
	property{"definitions", arrayOf(object(
		property{"words", stringSchema},
		property{"meaning", stringSchema},
		property{"links", arrayOf(stringSchema)},
	))},
))

// mustJSON is v as JSON; every schema here is maps and properties of plain values, which always
// encode.
func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}
