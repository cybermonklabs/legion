package pmdoc

import (
	"bytes"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestSettingListSpreadReplacesAMalformedValue(t *testing.T) {
	t.Parallel()
	tree, err := Parse("* item\n")
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, tree)
	raw := frag.Children()[0]
	list, ok := raw.(*crdt.YXmlElement)
	if !ok || list.NodeName != "bullet_list" {
		t.Fatalf("first Yjs child = %T, want a bullet list element", raw)
	}
	doc.Transact(func(txn *crdt.Transaction) { list.SetAttributeValue(txn, "spread", "yes") })
	read := readAttributeTestTree(t, frag)
	setListSpread(read.Children[0], Some(true))

	token, err := EncodeTokenJSON(read, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The item has its own spread. Compare just the list opener, before its content.
	listToken := bytes.SplitN(token, []byte(`"type":"bullet_list"`), 2)
	if len(listToken) != 2 {
		t.Fatalf("token has no bullet list: %s", token)
	}
	attrs, _, _ := bytes.Cut(listToken[1], []byte(`,"content"`))
	if bytes.Count(attrs, []byte(`"spread":`)) != 1 || !bytes.Contains(attrs, []byte(`"spread":true`)) {
		t.Errorf("list token has attributes %s, want one spread set to true", attrs)
	}
	writeUpdate(t, doc, frag, read)
	if got := list.GetAttributeValues()["spread"]; got != true {
		t.Errorf("Yjs spread = %#v, want true", got)
	}
}

func TestReadOwnsCarriedNodeAndMarkValues(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	paragraph := crdt.NewYXmlElement("paragraph")
	paragraph.SetAttributeValue(nil, "futureList", []any{"original"})
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, "link", crdt.Attributes{
		"link": map[string]any{"href": "https://example.com/", "futureMap": map[string]any{"label": "original"}},
	})
	paragraph.InsertText(nil, 0, text)
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, paragraph) })

	first := readAttributeTestTree(t, frag).Children[0]
	first.Attrs.carried["futureList"].([]any)[0] = "edited"
	first.Children[0].Marks[0].Attrs.carried["futureMap"].(map[string]any)["label"] = "edited"
	next := readAttributeTestTree(t, frag).Children[0]
	if value := next.Attrs.carried["futureList"].([]any)[0]; value != "original" {
		t.Errorf("later read's carried node list = %q, want original", value)
	}
	if value := next.Children[0].Marks[0].Attrs.carried["futureMap"].(map[string]any)["label"]; value != "original" {
		t.Errorf("later read's carried mark map = %q, want original", value)
	}
}
