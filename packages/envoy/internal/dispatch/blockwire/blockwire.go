// Package blockwire defines the values shared by Dispatch's block schema and wire responses.
package blockwire

import (
	"encoding/json"
	"fmt"
)

// BlockAttributeValue is one attribute a typed block carries: the name its type declares it
// under, the value the block holds, as its opening line writes it with no escape and no quotes
// (pmdoc.TypedBlockAttributes), and the kind the block schema declares that attribute
// (pmdoc.BlockAttributeSchema.Kind). A reader follows a block[] attribute's value as the block
// references it holds, reads a minutes attribute's value as the whole number of minutes its JSON
// number holds (MarshalJSON), and reads every other kind as text, rather than taking a value for a
// pointer because it reads like one: a check's run may quote a dispatch:// URL.
type BlockAttributeValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Kind  string `json:"kind"`
	// Minutes is a minutes attribute's whole number of minutes as plain base-10 digits, the count
	// pmdoc read from the value (pmdoc.TypedBlockAttributes, pmdoc.VersionSource), which MarshalJSON
	// writes as the JSON number in Value's place. It is "" for every other kind, and for a value
	// UnmarshalJSON read, which holds the number as Value's text.
	Minutes string `json:"-"`
}

// blockAttributeWire is the JSON of a BlockAttributeValue, its value held raw: a JSON number for a
// minutes attribute and a JSON string for every other kind.
type blockAttributeWire struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	Kind  string          `json:"kind"`
}

// MarshalJSON writes the count a minutes attribute's producer read (Minutes) as the JSON number of
// its value, so each route that lists a block's attributes gives the estimate as a number, and
// every other value as the JSON string Value holds, as the fields say.
func (v BlockAttributeValue) MarshalJSON() ([]byte, error) {
	if v.Minutes == "" {
		type fields BlockAttributeValue
		return json.Marshal(fields(v))
	}
	return json.Marshal(blockAttributeWire{Name: v.Name, Value: json.RawMessage(v.Minutes), Kind: v.Kind})
}

// UnmarshalJSON reads what MarshalJSON writes: a value that is a JSON number is held as the text
// of that number, so a Go reader of a route that lists a block's attributes holds a minutes value
// as the decimal text of the number the route served. An absent value or a null is held as "".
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

// JSONSchemaBytes is the schema the OpenAPI emitter writes for this type, which jsonschema-go asks
// a type that describes itself for (its RawExposer): MarshalJSON, not the fields, decides the JSON
// type of the value. The bytes are built per call, since the emitter writes on the schema it takes.
func (BlockAttributeValue) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"value": map[string]any{
				"type": []any{"string", "integer"},
				"description": "the value as the block's opening line writes it, unescaped and unquoted, " +
					"as a JSON string; a minutes attribute's value is the whole number of minutes it holds, " +
					"as a JSON number",
			},
			"kind": map[string]any{"type": "string"},
		},
		"required":             []any{"name", "value", "kind"},
		"additionalProperties": false,
	})
}

// GraphEdgeKinds is every structural edge kind graph_edges emits: the kinds its arms over the
// projections write, and the six the node and tuple store states with no projection row behind
// them (graphstore.TupleChangedByRun and the four beside it, and graphstore.TupleAuthoredBy of an
// interaction, a lens, a finding, a risk and a constraint), which the view answers from the tuples
// alone. A typed block's `block[]` attribute makes edges of a kind named by the attribute
// (pmdoc.LinkKinds), which is never one of these: a schema name equal to one would merge silently
// with it in every reader.
var GraphEdgeKinds = []string{"mentions", "child_of", "blocked_by", "attached_to", "anchored_to", "owned_by", "replies_to", "answers", "followed_by", "part_of", "depends_on", "affects",
	"changed_by_run", "has_kind", "triggered_by", "constrained_by", "prevented_by", "authored_by"}
