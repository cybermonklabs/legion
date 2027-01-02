package displaymodel

import (
	"encoding/json"
	"fmt"

	"github.com/danielgtaylor/huma/v2"
)

type DisplayTree json.RawMessage

func (t DisplayTree) MarshalJSON() ([]byte, error) {
	return json.RawMessage(t).MarshalJSON()
}

func (t *DisplayTree) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(t).UnmarshalJSON(data)
}

func (DisplayTree) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"type": map[string]any{"type": "string"}},
		"required":             []any{"type"},
		"additionalProperties": true,
		"description": "a stored text read as the ProseMirror document a reader is shown " +
			"(pmdoc.ReadForDisplay): a node named by its own `type`, with whatever that node " +
			"type carries beside it. Present only for a caller that sent `Dispatch-Trees: 1`",
	})
}

func (DisplayTree) InlineJSONSchema() {}

// Schema is the one that JSONSchemaBytes writes, where Huma reads the type.
func (tree DisplayTree) Schema(huma.Registry) *huma.Schema {
	schema := &huma.Schema{}
	encoded, err := tree.JSONSchemaBytes()
	if err == nil {
		err = json.Unmarshal(encoded, schema)
	}
	if err != nil {
		panic(fmt.Sprintf("the schema of a display tree: %v", err))
	}
	return schema
}
