package displaymodel

import (
	"encoding/json"

	"github.com/danielgtaylor/huma/v2"
)

type DisplayTree json.RawMessage

func (t DisplayTree) MarshalJSON() ([]byte, error) {
	return json.RawMessage(t).MarshalJSON()
}

func (t *DisplayTree) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(t).UnmarshalJSON(data)
}

const treeDescription = "a stored text read as the ProseMirror document a reader is shown " +
	"(pmdoc.ReadForDisplay): a node named by its own `type`, with whatever that node " +
	"type carries beside it. Present only for a caller that sent `Dispatch-Trees: 1`"

func (DisplayTree) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"type": map[string]any{"type": "string"}},
		"required":             []any{"type"},
		"additionalProperties": true,
		"description":          treeDescription,
	})
}

func (DisplayTree) InlineJSONSchema() {}

// Schema is JSONSchemaBytes for an operation of Huma, which would state the bytes of a tree as a string.
func (DisplayTree) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{
		Type:                 huma.TypeObject,
		Properties:           map[string]*huma.Schema{"type": {Type: huma.TypeString}},
		Required:             []string{"type"},
		AdditionalProperties: true,
		Description:          treeDescription,
	}
}
