package pmdoc

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"os"
	"reflect"
	"regexp"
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

type editorAttributes struct {
	Type      string         `json:"type"`
	Defaults  map[string]any `json:"defaults"`
	Documents []struct {
		Attrs  map[string]any `json:"attrs"`
		Update []byte         `json:"yjs_update_v1_b64"`
	} `json:"documents"`
}

func readEditorAttributes(t *testing.T) (nodes, marks []editorAttributes) {
	t.Helper()
	var browser struct {
		Nodes []editorAttributes `json:"nodes"`
		Marks []editorAttributes `json:"marks"`
	}
	readAttributeCaptureJSON(t, "testdata/browser-attributes.json", &browser)
	if len(browser.Nodes) == 0 || len(browser.Marks) == 0 {
		t.Fatalf("browser attributes fixture has %d node types and %d mark types", len(browser.Nodes), len(browser.Marks))
	}
	return browser.Nodes, browser.Marks
}

func TestAServerWriteKeepsEveryAttributeTheEditorWrote(t *testing.T) {
	t.Parallel()
	nodes, marks := readEditorAttributes(t)
	markHash := regexp.MustCompile(`--[a-zA-Z0-9+/=]{8}":`)
	written := func(doc *crdt.Doc) string {
		return markHash.ReplaceAllString(attributeJSON(t, rawAttributeXML(t, doc.GetXmlFragment("prosemirror"))), `":`)
	}
	for _, typ := range slices.Concat(nodes, marks) {
		for _, document := range typ.Documents {
			editor, server := crdt.New(crdt.WithClientID(2)), crdt.New(crdt.WithClientID(3))
			if err := crdt.ApplyUpdateV1(editor, document.Update, nil); err != nil {
				t.Fatal(err)
			}
			writeAttributeTree(t, server, readAttributeTree(t, editor))
			if got, want := written(server), written(editor); got != want {
				t.Errorf("%s: the server wrote\n\t%s\nthe editor wrote\n\t%s", typ.Type, got, want)
			}
		}
	}
}

func TestANestedValueKeepsItsTypeBetweenYjsAndATree(t *testing.T) {
	t.Parallel()
	const integer = int64(1)<<60 + 1
	object := map[string]any{"integer": integer, "list": []any{integer, "a"}}
	inMark := map[string]any{"futureInteger": integer, "futureObject": object, "futureList": []any{integer, object}}
	inBlock := maps.Clone(inMark)
	inBlock["futureNamed"], inBlock["futureNamedList"] = crdt.Attributes(object), []any{crdt.Attributes(object)}
	link := maps.Clone(inMark)
	link["href"] = "https://example.com/"

	paragraph := crdt.NewYXmlElement("paragraph")
	for name, value := range inBlock {
		paragraph.SetAttributeValue(nil, name, value)
	}
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, "link", crdt.Attributes{"link": link})
	paragraph.InsertText(nil, 0, text)
	editor, server := crdt.New(crdt.WithClientID(2)), crdt.New(crdt.WithClientID(3))
	fragment := editor.GetXmlFragment("prosemirror")
	editor.Transact(func(txn *crdt.Transaction) { fragment.InsertElement(txn, 0, paragraph) })
	tree := readAttributeTree(t, editor)
	writeAttributeTree(t, server, tree)

	written := yChildElement(t, server.GetXmlFragment("prosemirror"), 0)
	mark, ok := yOnlyTextRun(t, written).Attributes["link"].(map[string]any)
	if !ok {
		t.Fatalf("the written link is a %T, want a map[string]any", yOnlyTextRun(t, written).Attributes["link"])
	}
	for _, place := range []struct {
		name      string
		got, want map[string]any
	}{{"block", written.GetAttributeValues(), inBlock}, {"mark", mark, inMark}} {
		for name, want := range place.want {
			if got := place.got[name]; !reflect.DeepEqual(got, want) {
				t.Errorf("the %s holds %s = %#v, want %#v", place.name, name, got, want)
			}
		}
	}
	if read := readAttributeTree(t, server); !reflect.DeepEqual(read, tree) {
		t.Errorf("the written document reads as %#v, want the tree that was written, %#v", read.Children[0], tree.Children[0])
	}
}

func TestEveryAttributeHasTheEditorsNameAndItsOwnField(t *testing.T) {
	t.Parallel()
	nodes, marks := readEditorAttributes(t)
	checkAttributeCodecs(t, nodes, nodeAttrCodecs)
	checkAttributeCodecs(t, marks, markAttrCodecs)
}

func checkAttributeCodecs[I any](t *testing.T, types []editorAttributes, codecs map[string]attrCodec[I]) {
	t.Helper()
	editor := make(map[string]editorAttributes)
	for _, typ := range types {
		editor[typ.Type] = typ
	}
	if got, want := slices.Sorted(maps.Keys(codecs)), slices.Sorted(maps.Keys(editor)); !slices.Equal(got, want) {
		t.Fatalf("Go reads attributes of %q, the editor's schema has them for %q", got, want)
	}
	for name, codec := range codecs {
		attrs := editor[name].Documents[0].Attrs
		if got, want := slices.Sorted(maps.Keys(codec.byName)), slices.Sorted(maps.Keys(attrs)); !slices.Equal(got, want) {
			t.Errorf("%s has the attributes %q, the editor's schema has %q", name, got, want)
		}
		for attr, value := range attrs {
			read, _ := codec.decode(map[string]any{attr: value}, false, false, false)
			if got := presentAttributes(read); !slices.Equal(got, []string{attr}) {
				t.Errorf("%s: the attribute %s alone is read into the fields of %q", name, attr, got)
			}
		}
		var empty I
		for _, attr := range presentAttributes(codec.fill(empty, nil)) {
			if _, ok := editor[name].Defaults[attr]; !ok {
				t.Errorf("%s: the display may leave out %s, for which the editor's schema has no default", name, attr)
			}
		}
	}
}

func presentAttributes(core any) []string {
	var present []string
	for field, value := range reflect.ValueOf(core).Fields() {
		if value.Interface().(interface{ Present() bool }).Present() {
			present = append(present, field.Tag.Get("attr"))
		}
	}
	return present
}

func TestTheDisplayLeavesOutOnlyDefaultsTheEditorFillsBack(t *testing.T) {
	t.Parallel()
	nodes, marks := readEditorAttributes(t)
	kept := make(map[string]map[string]any)
	check := func(typ editorAttributes, display func(attrs map[string]any) map[string]any) {
		kept[typ.Type] = display(typ.Defaults)
		for _, document := range typ.Documents {
			filled := maps.Clone(typ.Defaults)
			maps.Copy(filled, display(document.Attrs))
			if got, want := attributeJSON(t, filled), attributeJSON(t, document.Attrs); got != want {
				t.Errorf("%s: the display with the editor's defaults filled back is\n\t%s\nwant\n\t%s", typ.Type, got, want)
			}
		}
	}
	for _, typ := range nodes {
		check(typ, func(attrs map[string]any) map[string]any {
			return (&jsonNode{Type: typ.Type, Attrs: attrs}).toNode().toDisplayJSON().Attrs
		})
	}
	for _, typ := range marks {
		check(typ, func(attrs map[string]any) map[string]any {
			text := &jsonNode{Type: "text", Text: "text", Marks: []jsonMark{{Type: typ.Type, Attrs: attrs}}}
			return text.toNode().toDisplayJSON().Marks[0].Attrs
		})
	}

	const path = "testdata/display-defaults.json"
	next, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	next = append(next, '\n')
	if os.Getenv("PMDOC_WRITE_DISPLAY") != "" {
		if err := os.WriteFile(path, next, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(next, want) {
		t.Errorf("the defaults that the display writes changed:\n%s\n%s has\n%s\nif that is meant, run with PMDOC_WRITE_DISPLAY=1, and raise DisplayTreeVersion where a tree read from Markdown can hold a changed attribute", next, path, want)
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
