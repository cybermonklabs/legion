package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The engine's writer takes engineWriteJSON's bytes for a document: Node.JSON's bytes for the same
// tree without the attributes its nodes and marks carry outside their declared fields, so no answer
// of the engine and no key made of those bytes changes with the encoder. Each tree is a reading of
// a corpus file (testdata/corpus and testdata/corpus-display), a fixture's tree
// (testdata/fixtures.json), a document of the written cases (writtenCases, one of which carries an
// attribute), tables laid out on spans, and a table whose cells carry what encoding/json spells
// otherwise than plainly: a non-finite number in a core attribute, fractions and numbers past 1e21,
// text holding `<`, `>`, `&`, controls, quotes, U+2028 and invalid UTF-8, and text whose only
// escapes are a quote, a backslash, a carriage return, a line feed and a tab.
func TestEngineWriteJSONIsNodeJSON(t *testing.T) {
	t.Parallel()
	trees := map[string]*Node{}
	for _, dir := range []string{"corpus", "corpus-display"} {
		files, err := filepath.Glob(filepath.Join("testdata", dir, "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatalf("testdata/%s holds no markdown", dir)
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if doc, err := Parse(string(raw)); err == nil {
				trees[file] = doc
			}
		}
	}
	for _, fixture := range loadFixtures(t) {
		doc, err := FromJSON(fixture.PMJSON)
		if err != nil {
			t.Fatalf("fixture %s: %v", fixture.Name, err)
		}
		trees["fixture "+fixture.Name] = doc
	}
	for name, doc := range writtenCases() {
		trees["written case "+name] = doc
	}
	trees["spans"] = &Node{Type: "doc", Children: []*Node{
		spanTable([][2]int{{1, 1}}, [][2]int{{3, 1}}),
		spanTable([][2]int{{2, 2}, {1, 1}}, [][2]int{{1, 1}}),
	}}
	cell := func(kind string, attrs map[string]any, text string) *Node {
		return &Node{Type: kind, Attrs: decodeNodeAttrs(kind, attrs, false, false), Children: []*Node{
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}},
		}}
	}
	trees["spelled otherwise"] = &Node{Type: "doc", Children: []*Node{{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{
			cell("table_header", map[string]any{"colwidth": []any{1.5, 1e21, 1e-7, math.Copysign(0, -1)}}, "a <b> & \"c\" \\ \u2028 \x01\t"),
			cell("table_header", map[string]any{"colspan": math.NaN()}, "\xff\xfe broken"),
		}},
		{Type: "table_row", Children: []*Node{
			cell("table_cell", map[string]any{"rowspan": math.Inf(-1)}, "\u2029 plain"),
			cell("table_cell", nil, "\"q\" \\ \r\n\tonly short escapes"),
		}},
	}}}}

	if len(trees) < 400 {
		t.Fatalf("%d trees, want the corpus, the fixtures and the written cases", len(trees))
	}
	for name, doc := range trees {
		plain := doc
		if holdsCarriedAttrs(doc) {
			plain = cloneNode(doc)
			Walk(plain, func(node *Node) bool {
				node.Attrs.carried = nil
				for index := range node.Marks {
					node.Marks[index].Attrs.carried = nil
				}
				return true
			})
		}
		want, wantErr := plain.JSON()
		if wantErr != nil {
			t.Errorf("%s: Node.JSON: %v", name, wantErr)
			continue
		}
		got, err := engineWriteJSON(doc)
		if err != nil {
			t.Errorf("%s: engineWriteJSON: %v", name, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: engineWriteJSON wrote\n\t%s\nNode.JSON\n\t%s", name, got, want)
		}
	}
}

// The writer reads only each type's declared attributes, so the engine's input leaves out every
// attribute a node or mark carries outside them: an annotation a Yjs peer set (here a channel,
// which no JSON can hold, and a number), a malformed value of a declared attribute (a heading's
// level as a string) and a mark's unknown key. Node.JSON keeps them all and still refuses the
// channel. A typed block's declared attributes are its own and stay.
func TestEngineWriteJSONLeavesOutAttributesTheWriterDoesNotRead(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	callout := func() *Node {
		return &Node{Type: "callout", Attrs: decodeNodeAttrs("callout", map[string]any{BlockIDAttr: "c1", "kind": "warning", "title": "T"}, false, false), Children: []*Node{
			{Type: "paragraph", Children: []*Node{text("inside")}},
		}}
	}
	annotated := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: decodeNodeAttrs("paragraph", map[string]any{BlockIDAttr: "p1", "weight": make(chan int), "rank": 2.0}, false, false), Children: []*Node{
			text("link", Mark{Type: "link", Attrs: decodeMarkAttrs("link", map[string]any{"href": "https://x.test", "title": nil, "rel": "nofollow"}, false)}),
		}},
		{Type: "heading", Attrs: decodeNodeAttrs("heading", map[string]any{BlockIDAttr: "h1", "level": "two", "id": ""}, false, false), Children: []*Node{text("Title")}},
		callout(),
	}}
	plain := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("p1")}, Children: []*Node{
			text("link", Mark{Type: "link", Attrs: decodeMarkAttrs("link", map[string]any{"href": "https://x.test", "title": nil}, false)}),
		}},
		{Type: "heading", Attrs: decodeNodeAttrs("heading", map[string]any{BlockIDAttr: "h1", "id": ""}, false, false), Children: []*Node{text("Title")}},
		callout(),
	}}
	if !holdsCarriedAttrs(annotated) || holdsCarriedAttrs(plain) {
		t.Fatalf("the annotated tree carries attributes: %t, the plain one: %t; want true and false", holdsCarriedAttrs(annotated), holdsCarriedAttrs(plain))
	}
	var unsupported *json.UnsupportedTypeError
	if _, err := annotated.JSON(); !errors.As(err, &unsupported) {
		t.Fatalf("Node.JSON of the tree holding a channel = %v, want encoding/json's refusal of it", err)
	}
	want, err := plain.JSON()
	if err != nil {
		t.Fatal(err)
	}
	got, err := engineWriteJSON(annotated)
	if err != nil {
		t.Fatalf("engineWriteJSON of the annotated tree: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("engineWriteJSON wrote\n\t%s\nwant the tree without its carried attributes\n\t%s", got, want)
	}
	if !bytes.Contains(got, []byte(`"kind":"warning"`)) || !bytes.Contains(got, []byte(`"title":"T"`)) {
		t.Errorf("engineWriteJSON dropped the callout's declared attributes: %s", got)
	}
	if markdown, err := Render(annotated); err != nil {
		t.Errorf("Render of the annotated tree: %v", err)
	} else if back, err := Render(plain); err != nil || back != markdown {
		t.Errorf("Render of the annotated tree = %q, of the plain one %q (%v); want the same writing", markdown, back, err)
	}
}

// holdsCarriedAttrs reports whether a node or mark of doc carries an attribute outside its type's
// declared fields.
func holdsCarriedAttrs(doc *Node) bool {
	found := false
	Walk(doc, func(node *Node) bool {
		found = found || len(node.Attrs.carried) > 0
		for _, mark := range node.Marks {
			found = found || len(mark.Attrs.carried) > 0
		}
		return !found
	})
	return found
}
