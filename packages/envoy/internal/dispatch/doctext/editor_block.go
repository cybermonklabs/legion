package doctext

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// EditorBlock is a block in the JSON of the document editor's code. It refuses a field, an element, a
// mark or an attribute that this build does not know, and takes an attribute without a value as absent.
// It checks no other rule of the schema.
func EditorBlock(encoded json.RawMessage) (*pmdoc.Node, error) {
	var given editorBlock
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		return nil, fmt.Errorf("doctext: decode a block of the editor: %w", err)
	}
	given.dropAbsent()
	kept, err := json.Marshal([]editorBlock{given})
	if err != nil {
		return nil, fmt.Errorf("doctext: encode a block of the editor: %w", err)
	}
	blocks, err := pmdoc.DecodeBlocks(kept)
	if err != nil {
		return nil, err
	}
	if unknown := blocks[0].Unknown(); unknown != "" {
		return nil, fmt.Errorf("doctext: this build does not know %s", unknown)
	}
	return blocks[0], nil
}

type editorMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

func (m editorMark) dropAbsent() {
	maps.DeleteFunc(m.Attrs, func(_ string, value any) bool { return value == nil })
}

type editorBlock struct {
	editorMark
	Content []editorBlock `json:"content,omitempty"`
	Marks   []editorMark  `json:"marks,omitempty"`
	Text    string        `json:"text,omitempty"`
}

func (b editorBlock) dropAbsent() {
	b.editorMark.dropAbsent()
	for _, mark := range b.Marks {
		mark.dropAbsent()
	}
	for _, child := range b.Content {
		child.dropAbsent()
	}
}
