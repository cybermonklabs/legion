package blockwire

import (
	"encoding/json"
	"fmt"

	"github.com/danielgtaylor/huma/v2"
)

const attributeValueText = "the value as the block's opening line writes it, unescaped and unquoted, " +
	"as a JSON string; a minutes attribute's value is the whole number of minutes it holds, " +
	"as a JSON number"

type BlockAttributeValue struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Kind    string `json:"kind"`
	Minutes string `json:"-"`
}

type blockAttributeWire struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	Kind  string          `json:"kind"`
}

func (v BlockAttributeValue) MarshalJSON() ([]byte, error) {
	if v.Minutes == "" {
		type fields BlockAttributeValue
		return json.Marshal(fields(v))
	}
	return json.Marshal(blockAttributeWire{Name: v.Name, Value: json.RawMessage(v.Minutes), Kind: v.Kind})
}

func (v *BlockAttributeValue) UnmarshalJSON(data []byte) error {
	var wire blockAttributeWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	var text string
	if len(wire.Value) > 0 {
		if err := json.Unmarshal(wire.Value, &text); err != nil {
			var number json.Number
			if json.Unmarshal(wire.Value, &number) != nil {
				return fmt.Errorf("attribute %q holds %s, which is neither a JSON string nor a JSON number", wire.Name, wire.Value)
			}
			text = number.String()
		}
	}
	*v = BlockAttributeValue{Name: wire.Name, Value: text, Kind: wire.Kind}
	return nil
}

func (BlockAttributeValue) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"value": map[string]any{
				"type":        []any{"string", "integer"},
				"description": attributeValueText,
			},
			"kind": map[string]any{"type": "string"},
		},
		"required":             []any{"name", "value", "kind"},
		"additionalProperties": false,
	})
}

// TransformSchema states the value's two types, as JSONSchemaBytes does, where Huma reads the type.
func (BlockAttributeValue) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["value"] = &huma.Schema{Description: attributeValueText, Extensions: map[string]any{"type": []string{"string", "integer"}}}
	return schema
}

var GraphEdgeKinds = []string{"mentions", "child_of", "blocked_by", "attached_to", "anchored_to", "owned_by", "replies_to", "answers", "followed_by", "part_of", "depends_on", "affects",
	"changed_by_run", "has_kind", "triggered_by", "constrained_by", "prevented_by", "authored_by", "needs"}
