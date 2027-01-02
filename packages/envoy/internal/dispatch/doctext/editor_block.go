package doctext

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// EditorBlock is a block in the JSON of the document editor's code. It refuses one of which pmdoc
// would leave something out: a field, a mark, or an attribute with a value. It checks no other rule
// of the schema.
func EditorBlock(encoded json.RawMessage) (*pmdoc.Node, error) {
	list := slices.Concat([]byte("["), encoded, []byte("]"))
	blocks, err := pmdoc.DecodeBlocks(list)
	if err != nil {
		return nil, err
	}
	if len(blocks) != 1 {
		return nil, fmt.Errorf("doctext: %d blocks stand where one belongs", len(blocks))
	}
	kept, err := pmdoc.EncodeBlocks(blocks)
	if err != nil {
		return nil, err
	}
	var given, held []editorBlock
	decoder := json.NewDecoder(bytes.NewReader(list))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		return nil, fmt.Errorf("doctext: decode a block of the editor: %w", err)
	}
	if err := json.Unmarshal(kept, &held); err != nil {
		return nil, fmt.Errorf("doctext: decode a block of the server: %w", err)
	}
	if lost := given[0].lostIn(held[0]); lost != "" {
		return nil, fmt.Errorf("doctext: the server would not keep %s", lost)
	}
	return blocks[0], nil
}

type editorMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
}

type editorBlock struct {
	editorMark
	Content []editorBlock `json:"content"`
	Marks   []editorMark  `json:"marks"`
	Text    string        `json:"text"`
}

func (b editorBlock) lostIn(held editorBlock) string {
	if lost := b.editorMark.lostIn(held.editorMark); lost != "" {
		return lost
	}
	if b.Text != held.Text || len(b.Content) != len(held.Content) {
		return fmt.Sprintf("the content of a %q", b.Type)
	}
	for _, mark := range b.Marks {
		if !slices.ContainsFunc(held.Marks, func(own editorMark) bool { return mark.lostIn(own) == "" }) {
			return fmt.Sprintf("the mark %q of a %q", mark.Type, b.Type)
		}
	}
	for index, child := range b.Content {
		if lost := child.lostIn(held.Content[index]); lost != "" {
			return lost
		}
	}
	return ""
}

func (m editorMark) lostIn(held editorMark) string {
	if m.Type != held.Type {
		return fmt.Sprintf("the type %q", m.Type)
	}
	for name, value := range m.Attrs {
		if value != nil && !reflect.DeepEqual(value, held.Attrs[name]) {
			return fmt.Sprintf("the attribute %q of a %q", name, m.Type)
		}
	}
	return ""
}
