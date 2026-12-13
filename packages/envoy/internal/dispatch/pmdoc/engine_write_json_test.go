package pmdoc

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The engine's writer takes engineWriteJSON's bytes for a document, and they are Node.JSON's, so
// no answer of the engine and no key made of those bytes changes with the encoder. Each tree is a
// reading of a corpus file (testdata/corpus and testdata/corpus-display), a fixture's tree
// (testdata/fixtures.json), a document of the written cases (writtenCases), tables laid out on
// spans, and a table whose cells carry what encoding/json spells otherwise than plainly: a
// non-finite number in a core attribute, in a carried list and in a carried object, fractions and
// numbers past 1e21, and text holding `<`, `>`, `&`, controls, quotes, U+2028 and invalid UTF-8.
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
	cell := func(attrs map[string]any, text string) *Node {
		return &Node{Type: "table_cell", Attrs: decodeNodeAttrs("table_cell", attrs, false, true), Children: []*Node{
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}},
		}}
	}
	trees["spelled otherwise"] = &Node{Type: "doc", Children: []*Node{{Type: "table", Children: []*Node{
		{Type: "table_row", Children: []*Node{
			{Type: "table_header", Attrs: decodeNodeAttrs("table_header", map[string]any{"colwidth": []any{1.5, 1e21, 1e-7, -0.0}}, false, true), Children: []*Node{
				{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a <b> & \"c\" \\ \u2028 \x01\t"}}},
			}},
			cell(map[string]any{"colspan": math.NaN(), "x-list": []any{math.Inf(1), "<&>", 2.5}}, "\xff\xfe broken"),
			cell(map[string]any{"rowspan": math.Inf(-1), "x-object": map[string]any{"n": math.NaN(), "s": "\u2029"}}, "plain"),
		}},
	}}}}

	if len(trees) < 400 {
		t.Fatalf("%d trees, want the corpus, the fixtures and the written cases", len(trees))
	}
	for name, doc := range trees {
		want, wantErr := doc.JSON()
		got, gotErr := engineWriteJSON(doc)
		if (wantErr == nil) != (gotErr == nil) {
			t.Errorf("%s: engineWriteJSON error %v, Node.JSON error %v", name, gotErr, wantErr)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: engineWriteJSON wrote\n\t%s\nNode.JSON\n\t%s", name, got, want)
		}
	}
	var decoded any
	if err := json.Unmarshal(mustEngineWriteJSON(t, trees["spelled otherwise"]), &decoded); err != nil {
		t.Fatalf("the table spelled otherwise is no JSON: %v", err)
	}
}

func mustEngineWriteJSON(t *testing.T, doc *Node) []byte {
	t.Helper()
	raw, err := engineWriteJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
