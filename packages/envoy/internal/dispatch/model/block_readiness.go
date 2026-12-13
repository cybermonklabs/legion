package model

import "encoding/json"

// BlockReadiness is what a page needs to draw one block's decision before its document is placed,
// read from one tree of the live document (docs.Service.BlockReadiness): the block's node, its
// ask as the text routes serve it, the content version of that tree, and what the document socket
// would admit the page to.
type BlockReadiness struct {
	Node BlockNode `json:"node"`
	// Ask is the block's entry of the text routes' asks member (TextAsk), nil for a block that
	// is no ask.
	Ask *TextAsk `json:"ask"`
	// Document is "sha256:" and the lowercase hex SHA-256 of the JSON of the whole tree the node
	// was read from, server-owned attributes included, so two answers of one tree carry one value
	// and an answer read after settlement marked a block carries another.
	Document  string         `json:"document"`
	Admission BlockAdmission `json:"admission"`
}

// BlockAdmission is what the document socket decides for a page presenting the read's schema
// numbers, now: writable, read_only, or refused with the code the socket's refusal carries. It is
// a reading, not a grant: the page's own socket is decided again when it opens.
type BlockAdmission struct {
	State string `json:"state" enum:"writable,read_only,refused"`
	Code  string `json:"code,omitempty"`
}

// The states of BlockAdmission.
const (
	AdmissionWritable = "writable"
	AdmissionReadOnly = "read_only"
	AdmissionRefused  = "refused"
)

// BlockNode is one block of a live document as ProseMirror's JSON writes a node, with every
// attribute the tree holds, server-owned ones included, held as the bytes the document service
// wrote.
type BlockNode json.RawMessage

func (n BlockNode) MarshalJSON() ([]byte, error) {
	return json.RawMessage(n).MarshalJSON()
}

func (n *BlockNode) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(n).UnmarshalJSON(data)
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for the node, which jsonschema-go asks a
// type that describes itself for (its RawExposer).
func (BlockNode) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"type": map[string]any{"type": "string"}},
		"required":             []any{"type"},
		"additionalProperties": true,
		"description": "one block of the live document as ProseMirror's JSON writes a node: its `type`, " +
			"its `attrs` with every attribute the document holds, server-owned ones such as an ask's " +
			"`invalid` included, and its `content`",
	})
}

// InlineJSONSchema marks the schema to be written where the node stands (jsonschema-go's
// SchemaInliner).
func (BlockNode) InlineJSONSchema() {}
