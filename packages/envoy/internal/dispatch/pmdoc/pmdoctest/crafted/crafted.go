package crafted

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

type nestedLink struct {
	Href   string `json:"href"`
	Nested any    `json:"nested"`
}

func NestedLinkUpdate(doc *crdt.Doc, nested any) ([]byte, error) {
	text := FirstText(doc.GetXmlFragment("prosemirror"))
	if text == nil {
		return nil, errors.New("the document holds no text to link")
	}
	link := func(nested any) nestedLink {
		return nestedLink{Href: "https://example.com", Nested: nested}
	}
	before := doc.StateVector()
	doc.Transact(func(txn *crdt.Transaction) {
		text.Format(txn, 0, text.Len(), crdt.Attributes{"link": link("placeholder")})
	})
	update := crdt.EncodeStateAsUpdateV1(doc, before)
	written := func(v any) ([]byte, error) {
		text, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("encode map[string]interface {} as JSON: %w", err)
		}
		return encoding.EncodeBytes(func(encoder *encoding.Encoder) { encoder.WriteVarString(string(text)) }), nil
	}
	placeholder, err := written(link("placeholder"))
	if err != nil {
		return nil, err
	}
	if count := bytes.Count(update, placeholder); count != 1 {
		return nil, fmt.Errorf("the link's update holds its placeholder %d times, want once", count)
	}
	replacement, err := written(link(nested))
	if err != nil {
		return nil, err
	}
	return bytes.Replace(update, placeholder, replacement, 1), nil
}

func FirstText(fragment *crdt.YXmlFragment) *crdt.YXmlText {
	for _, child := range fragment.Children() {
		switch node := child.(type) {
		case *crdt.YXmlText:
			return node
		case *crdt.YXmlElement:
			if text := FirstText(&node.YXmlFragment); text != nil {
				return text
			}
		}
	}
	return nil
}

func NestedValue(depth int) any {
	var value any = "x"
	for range depth {
		value = []any{value}
	}
	return value
}

func NestedObjects(name string, depth int, value any) any {
	for range depth {
		value = map[string]any{name: value}
	}
	return value
}

func NestedEmptyArrays(depth int) any {
	var value any = []any{}
	for range depth - 1 {
		value = []any{value}
	}
	return value
}

func WriteDeepChain(txn *crdt.Transaction, fragment *crdt.YXmlFragment, textLevel int, text string) {
	parent := crdt.NewYXmlElement("blockquote")
	fragment.InsertElement(txn, 0, parent)
	for range textLevel - 3 {
		child := crdt.NewYXmlElement("blockquote")
		parent.InsertElement(txn, 0, child)
		parent = child
	}
	paragraph := crdt.NewYXmlElement("paragraph")
	parent.InsertElement(txn, 0, paragraph)
	run := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, text, nil)
}
