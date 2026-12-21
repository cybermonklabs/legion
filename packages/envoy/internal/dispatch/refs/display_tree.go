package refs

import "encoding/json"

// DisplayTree is the display tree of a candidate's first line (Candidate.FirstLineTree), held as
// the bytes pmdoc.ReadForDisplay wrote. Its methods must stay displaymodel.DisplayTree's, byte for
// byte, so that it encodes, decodes and describes itself as that type does, and every codec that
// chooses by type (pgx's JSON codec among them) treats the two alike; api's
// TestTheCandidatesTreeTypeAnswersAsDisplayTreeDoes fails where they answer differently. The API
// fills it through a pointer converted to *displaymodel.DisplayTree.
//
// It is declared here rather than imported so that this package does not import displaymodel,
// whose changes would otherwise reach the tests of every package that reaches refs.
type DisplayTree json.RawMessage

func (t DisplayTree) MarshalJSON() ([]byte, error) {
	return json.RawMessage(t).MarshalJSON()
}

// UnmarshalJSON keeps the bytes as they came, so a Go client of this package reads the tree the
// server wrote rather than a re-encoding of it.
func (t *DisplayTree) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(t).UnmarshalJSON(data)
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for every field of this type, which
// jsonschema-go asks a type that describes itself for (its RawExposer). The bytes are built per
// call rather than shared, since each property takes the schema as its own and the emitter
// writes on it.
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

// InlineJSONSchema marks the schema to be written where each tree field stands rather than
// declared under a name of its own (jsonschema-go's SchemaInliner). The name a client imports
// for a tree is the hand-written `DisplayTree` of @legion/contracts (dispatch-api-core.ts),
// which this schema matches; a declaration here would export a second name for the same shape.
func (DisplayTree) InlineJSONSchema() {}
