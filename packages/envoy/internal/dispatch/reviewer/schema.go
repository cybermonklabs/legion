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

// textProperties are the properties of a text of kind as a reply writes it, in their order: an
// ask's or a decision block's question, options and choice, an issue's title and spec, and any
// other kind's body. An option is its label and its description, with no id: an option's id is
// the server's (OptionWords).
func textProperties(kind Kind) []property {
	switch {
	case kind.asks():
		option := object(property{"label", stringSchema}, property{"description", stringSchema})
		return []property{{"body", stringSchema}, {"options", arrayOf(option)}, {"multiple", booleanSchema}}
	case kind == KindIssue:
		return []property{{"title", stringSchema}, {"body", stringSchema}}
	default:
		return []property{{"body", stringSchema}}
	}
}

// rewriteSchema is a rewrite's reply: the text, and, for a call with the reader's instructions,
// after it, "kept": the rules of what a rewrite keeps of the text's kind (KeepsOf) that an
// instruction asked the rewrite to change and it kept, each by its name. A call with no
// instructions has the text's schema alone.
func rewriteSchema(kind Kind, instructions bool) json.RawMessage {
	props := textProperties(kind)
	if instructions {
		names := make([]string, 0, len(KeepsOf(kind)))
		for _, keep := range KeepsOf(kind) {
			names = append(names, string(keep))
		}
		props = append(props, property{"kept", arrayOf(map[string]any{"type": "string", "enum": names})})
	}
	return mustJSON(object(props...))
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
