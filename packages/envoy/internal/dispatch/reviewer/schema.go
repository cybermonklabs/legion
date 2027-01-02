package reviewer

import (
	"encoding/json"
)

type property struct {
	name   string
	schema structuredSchema
}

type properties []property

type structuredSchema struct {
	AdditionalProperties *bool             `json:"additionalProperties,omitempty"`
	Enum                 []string          `json:"enum,omitempty"`
	Items                *structuredSchema `json:"items,omitempty"`
	Properties           *properties       `json:"properties,omitempty"`
	Required             []string          `json:"required,omitempty"`
	Type                 string            `json:"type"`
}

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

func object(props ...property) structuredSchema {
	required := make([]string, len(props))
	for i, prop := range props {
		required[i] = prop.name
	}
	declared := properties(props)
	return structuredSchema{AdditionalProperties: new(false), Properties: &declared, Required: required, Type: "object"}
}

func arrayOf(items structuredSchema) structuredSchema {
	return structuredSchema{Items: &items, Type: "array"}
}

var (
	stringSchema  = structuredSchema{Type: "string"}
	booleanSchema = structuredSchema{Type: "boolean"}
)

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

func rewriteSchema(kind Kind, instructions bool) json.RawMessage {
	props := textProperties(kind)
	if instructions {
		rules := keptRules(kind)
		names := make([]string, 0, len(rules))
		for _, keep := range rules {
			names = append(names, string(keep))
		}
		props = append(props, property{"kept", arrayOf(structuredSchema{Type: "string", Enum: names})})
	}
	return mustJSON(object(props...))
}

var defineSchema = mustJSON(object(
	property{"definitions", arrayOf(object(
		property{"words", stringSchema},
		property{"meaning", stringSchema},
		property{"links", arrayOf(stringSchema)},
	))},
))

// RewriteToolSchema is the input schema of the tool with which a harness run of Rewrite submits its
// rewrite of a text of kind: the schema a model's reply to Rewrite takes (rewriteSchema).
func RewriteToolSchema(kind Kind, instructions bool) json.RawMessage {
	return rewriteSchema(kind, instructions)
}

// DefineToolSchema is the input schema of the tool with which a harness run of Define records its
// definitions: the schema a model's reply to Define takes (defineSchema).
func DefineToolSchema() json.RawMessage { return defineSchema }

func mustJSON(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}
