package reviewer

import (
	"encoding/json"
)

type property struct {
	name   string
	schema any
}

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

func object(props ...property) map[string]any {
	required := make([]string, len(props))
	for i, prop := range props {
		required[i] = prop.name
	}
	return map[string]any{"type": "object", "properties": properties(props), "required": required, "additionalProperties": false}
}

func arrayOf(items any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

var (
	stringSchema  = map[string]any{"type": "string"}
	booleanSchema = map[string]any{"type": "boolean"}
)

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

func rewriteSchema(kind Kind) json.RawMessage {
	return mustJSON(textSchema(kind))
}

var defineSchema = mustJSON(object(
	property{"definitions", arrayOf(object(
		property{"words", stringSchema},
		property{"meaning", stringSchema},
		property{"links", arrayOf(stringSchema)},
	))},
))

func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}
