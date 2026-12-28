package pmdoc

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAnAttributeGoDoesNotReadSurvivesAServerWrite(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/browser-attributes.json")
	if err != nil {
		t.Fatal(err)
	}
	var browser struct {
		Fixtures []struct {
			Name   string `json:"name"`
			Update []byte `json:"yjs_update_v1_b64"`
		} `json:"fixtures"`
	}
	if err := json.Unmarshal(data, &browser); err != nil {
		t.Fatal(err)
	}
	var update []byte
	for _, fixture := range browser.Fixtures {
		if fixture.Name == "suggestion" {
			update = fixture.Update
			break
		}
	}
	if len(update) == 0 {
		t.Fatal("browser attributes fixture has no suggestion update")
	}
	doc := crdt.New(crdt.WithClientID(2))
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatal(err)
	}
	frag := doc.GetXmlFragment("prosemirror")
	first := yChildElement(t, frag, 0)
	doc.Transact(func(tx *crdt.Transaction) {
		first.SetAttributeValue(tx, "futureAnnotation", "editor value")
		frag.InsertElement(tx, 1, attributeTestTextBlock("paragraph", nil, "before the write"))
	})
	tree := readAttributeTestTree(t, frag)
	tree.Children[1].Children[0].Text = "after the write"
	doc.Transact(func(tx *crdt.Transaction) { err = Update(tx, frag, tree) })
	if err != nil {
		t.Fatalf("write the neighboring paragraph: %v", err)
	}

	stored := crdt.New(crdt.WithClientID(3))
	if err := crdt.ApplyUpdateV1(stored, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	readback := stored.GetXmlFragment("prosemirror")
	if got := yOnlyTextRun(t, yChildElement(t, readback, 1)).Insert; got != "after the write" {
		t.Errorf("neighboring paragraph = %q, want %q", got, "after the write")
	}
	first = yChildElement(t, readback, 0)
	if got := first.GetAttributeValues()["futureAnnotation"]; got != "editor value" {
		t.Errorf("paragraph futureAnnotation = %#v, want %q", got, "editor value")
	}
	var suggestion map[string]any
	for key, value := range yOnlyTextRun(t, first).Attributes {
		if strings.HasPrefix(key, "proofSuggestion--") {
			switch value := value.(type) {
			case map[string]any:
				suggestion = value
			case crdt.Attributes:
				suggestion = value
			default:
				t.Fatalf("proofSuggestion attribute object has type %T", value)
			}
		}
	}
	if got := suggestion["content"]; got != "replacement text" {
		t.Errorf("proofSuggestion content = %#v, want %q", got, "replacement text")
	}
	if got := suggestion["status"]; got != "pending" {
		t.Errorf("proofSuggestion status = %#v, want %q", got, "pending")
	}
}

func TestAttributesCompareAsTheBaseCompares(t *testing.T) {
	t.Parallel()
	negativeZero := math.Copysign(0, -1)
	for _, row := range []struct {
		name, kind, key     string
		a, b                map[string]any
		equal, equalWithIDs bool
	}{
		{"colspan-rounded", "table_cell", "colspan", map[string]any{"colspan": int64(1 << 53)}, map[string]any{"colspan": int64(1<<53 + 1)}, true, true},
		{"level-signed-zero", "heading", "level", map[string]any{"level": negativeZero}, map[string]any{"level": int(0)}, true, true},
		{"id-absent-null", "paragraph", "blockId", nil, map[string]any{"blockId": nil}, true, true},
		{"id-absent-empty", "paragraph", "blockId", nil, map[string]any{"blockId": ""}, true, false},
		{"id-empty-empty", "paragraph", "blockId", map[string]any{"blockId": ""}, map[string]any{"blockId": ""}, true, true},
		{"carried-signed-zero", "paragraph", "future", map[string]any{"future": negativeZero}, map[string]any{"future": int(0)}, true, true},
		{"carried-bytes-and-string", "paragraph", "future", map[string]any{"future": []byte("a")}, map[string]any{"future": "YQ=="}, false, false},
		{"carried-number-types", "paragraph", "future", map[string]any{"future": int64(5)}, map[string]any{"future": float64(5)}, true, true},
		{"carried-list-types", "paragraph", "future", map[string]any{"future": []any{"a"}}, map[string]any{"future": []string{"a"}}, true, true},
		{"carried-object-member-types", "paragraph", "future", map[string]any{"future": map[string]any{"n": int64(1)}}, map[string]any{"future": map[string]any{"n": float64(1)}}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := readAttributeTestTree(t, attributeTestFragment(attributeTestBlock(row.kind, row.a)))
			b := readAttributeTestTree(t, attributeTestFragment(attributeTestBlock(row.kind, row.b)))
			if got := a.Equal(b); got != row.equal {
				t.Errorf("Equal with %s values %#v and %#v = %t, want %t", row.key, row.a, row.b, got, row.equal)
			}
			if got := a.EqualWithBlockIDs(b); got != row.equalWithIDs {
				t.Errorf("EqualWithBlockIDs with %s values %#v and %#v = %t, want %t", row.key, row.a, row.b, got, row.equalWithIDs)
			}
		})
	}
	t.Run("nil-and-standin-boundaries", func(t *testing.T) {
		var nilNode *Node
		nonNil := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("p1")}}
		if !nilNode.Equal(nil) || !nilNode.EqualWithBlockIDs(nil) || !nilNode.EqualOutsideServerState(nil) {
			t.Error("nil node must equal nil across Equal, EqualWithBlockIDs and EqualOutsideServerState")
		}
		if nilNode.Equal(nonNil) || nonNil.Equal(nilNode) ||
			nilNode.EqualWithBlockIDs(nonNil) || nonNil.EqualWithBlockIDs(nilNode) ||
			nilNode.EqualOutsideServerState(nonNil) || nonNil.EqualOutsideServerState(nilNode) {
			t.Error("nil node must not equal a non-nil node")
		}
		s0 := newStandIn(0, 5)
		s0Same := newStandIn(0, 5)
		s1 := newStandIn(1, 5)
		if !s0.Equal(s0Same) || s0.Equal(s1) || s0.Equal(nonNil) || s0.Equal(nilNode) {
			t.Error("stand-in equality did not match live index and size boundaries")
		}
	})
}

func TestABlockWithAnEmptyIdIsFoundAndOneWithNoneIsNot(t *testing.T) {
	t.Parallel()
	frag := attributeTestFragment(
		attributeTestTextBlock("paragraph", nil, "No id"),
		attributeTestTextBlock("paragraph", map[string]any{"blockId": ""}, "Empty id"),
	)
	tree := readAttributeTestTree(t, frag)
	if path, _, found := findBlock(tree, ""); !found || !slices.Equal(path, []int{1}) {
		t.Errorf("findBlock for the empty id = %v, found %t; want path [1]", path, found)
	}
	paths, _, err := BlockPathsAndTableRows(tree)
	if err != nil {
		t.Fatal(err)
	}
	if path, ok := paths[""]; len(paths) != 1 || !ok || len(path.Path) != 1 || path.Path[0].Index != 1 {
		t.Errorf("block path index = %+v, want only the empty id at index 1", paths)
	}
}

func attributeTestFragment(blocks ...*crdt.YXmlElement) *crdt.YXmlFragment {
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(tx *crdt.Transaction) {
		for i, block := range blocks {
			frag.InsertElement(tx, i, block)
		}
	})
	return frag
}

func readAttributeTestTree(t *testing.T, frag *crdt.YXmlFragment) *Node {
	t.Helper()
	tree, err := Read(frag)
	if err != nil {
		t.Fatalf("read the Yjs tree: %v", err)
	}
	return tree
}

func attributeTestTextBlock(kind string, attrs map[string]any, words string) *crdt.YXmlElement {
	block := crdt.NewYXmlElement(kind)
	for key, value := range attrs {
		block.SetAttributeValue(nil, key, value)
	}
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, words, nil)
	block.InsertText(nil, 0, text)
	return block
}

func attributeTestBlock(kind string, attrs map[string]any) *crdt.YXmlElement {
	if kind != "table_cell" {
		return attributeTestTextBlock(kind, attrs, "Text")
	}
	table := crdt.NewYXmlElement("table")
	for i, row := range []struct {
		kind, cell string
		attrs      map[string]any
	}{
		{"table_header_row", "table_header", nil},
		{"table_row", "table_cell", attrs},
	} {
		element := crdt.NewYXmlElement(row.kind)
		cell := crdt.NewYXmlElement(row.cell)
		for key, value := range row.attrs {
			cell.SetAttributeValue(nil, key, value)
		}
		cell.InsertElement(nil, 0, attributeTestTextBlock("paragraph", nil, "Text"))
		element.InsertElement(nil, 0, cell)
		table.InsertElement(nil, i, element)
	}
	return table
}

func yChildElement(t *testing.T, frag *crdt.YXmlFragment, index int) *crdt.YXmlElement {
	t.Helper()
	children := frag.Children()
	if index >= len(children) {
		t.Fatalf("Yjs fragment has %d children, want a child at %d", len(children), index)
	}
	element, ok := children[index].(*crdt.YXmlElement)
	if !ok || element.NodeName != "paragraph" {
		t.Fatalf("Yjs child %d = %v, want a paragraph", index, children[index])
	}
	return element
}

func yOnlyTextRun(t *testing.T, element *crdt.YXmlElement) crdt.Delta {
	t.Helper()
	children := element.Children()
	if len(children) != 1 {
		t.Fatalf("Yjs paragraph has %d children, want one", len(children))
	}
	text, ok := children[0].(*crdt.YXmlText)
	if !ok {
		t.Fatalf("Yjs paragraph child has type %T, want *crdt.YXmlText", children[0])
	}
	runs := text.ToDelta()
	if len(runs) != 1 {
		t.Fatalf("Yjs paragraph has %d text runs, want one", len(runs))
	}
	return runs[0]
}
