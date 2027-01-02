package pmdoc

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestTheDisplayEncodingLeavesOutOnlyWhatTheSchemaFillsBack(t *testing.T) {
	t.Parallel()
	for _, path := range displayEncodingCorpus(t) {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".md")
		for _, mode := range []struct {
			name string
			mode DisplayMode
		}{{"latest", DisplayLatest}, {"version", DisplayVersion}} {
			t.Run(name+"/"+mode.name, func(t *testing.T) {
				want := ReadForDisplay(string(markdown), mode.mode)
				encoded, err := json.Marshal(want.toDisplayJSON())
				if err != nil {
					t.Fatalf("encode the display tree: %v", err)
				}
				got, err := FromJSON(encoded)
				if err != nil {
					t.Fatalf("decode the display tree: %v", err)
				}
				fillSchemaDefaults(got)
				if !got.EqualWithBlockIDs(want) {
					wanted, _ := want.JSON()
					t.Errorf("the encoding filled back is\n\t%s\nwant the display read's\n\t%s", encoded, wanted)
				}
			})
		}
	}
}

func TestTheDisplayEncodingWritesNoDefaultAttribute(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(ReadForDisplay("# Title\n\n- one\n- two\n", DisplayLatest).toDisplayJSON())
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{`"blockId"`, `"label"`, `"listType"`, `"checked"`, `"id":""`, `"level":1`} {
		if strings.Contains(string(encoded), gone) {
			t.Errorf("the encoding still writes %s:\n\t%s", gone, encoded)
		}
	}
	if !strings.Contains(string(encoded), `"spread":false`) {
		t.Errorf("the encoding dropped a tight list item's spread, which the schema defaults to true:\n\t%s", encoded)
	}
}

func TestTheDisplayEncodingWritesATypedBlockWhole(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(ReadForDisplay(":::callout{kind=\"note\"}\nBody.\n:::\n", DisplayLatest).toDisplayJSON())
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{`"kind":"note"`, `"title":""`} {
		if !strings.Contains(string(encoded), kept) {
			t.Errorf("the encoding left %s out of a callout, which the callout schema defaults:\n\t%s", kept, encoded)
		}
	}
}

func TestTheDisplayWireOfAnImage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ markdown, want string }{
		{"![x](i.png)\n", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"alt":"x","src":"i.png","title":null}}]}]}`},
		{"![x](i.png \"t\")\n", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"alt":"x","src":"i.png","title":"t"}}]}]}`},
		{"[![x](i.png \"t\")](https://u.com \"lt\")\n", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"alt":"x","link":"https://u.com","linkTitle":"lt","src":"i.png","title":"t"}}]}]}`},
		{"[![x](i.png)](https://u.com)\n", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"alt":"x","link":"https://u.com","src":"i.png","title":null}}]}]}`},
	} {
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
			encoded, err := json.Marshal(ReadForDisplay(test.markdown, mode).toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != test.want {
				t.Errorf("the display wire of %q in mode %d is\n\t%s\nwant\n\t%s", test.markdown, mode, encoded, test.want)
			}
		}
		if wire := DisplayJSONWithout(test.markdown, DisplayLatest, nil); string(wire) != test.want {
			t.Errorf("DisplayJSONWithout(%q) = %s, want %s", test.markdown, wire, test.want)
		}
	}
}

func displayEncodingCorpus(t *testing.T) []string {
	t.Helper()
	var paths []string
	for _, corpus := range []string{"corpus", "corpus-display"} {
		found, err := filepath.Glob(filepath.Join("testdata", corpus, "*.md"))
		if err != nil || len(found) == 0 {
			t.Fatalf("testdata/%s: %d documents, %v", corpus, len(found), err)
		}
		paths = append(paths, found...)
	}
	return paths
}

func fillSchemaDefaults(tree *Node) {
	Walk(tree, func(node *Node) bool {
		if c, ok := nodeAttrCodecs[node.Type]; ok {
			node.Attrs.Core = c.fill(node.Attrs.Core, node.Attrs.carried)
		}
		for index := range node.Marks {
			mark := &node.Marks[index]
			if c, ok := markAttrCodecs[mark.Type]; ok {
				mark.Attrs.Core = c.fill(mark.Attrs.Core, mark.Attrs.carried)
			}
		}
		return true
	})
}

func TestNodeDisplayJSONBoundedPreservesAttributeEncoding(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		node *Node
	}{
		{"defaults", &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(1.0)}}}},
		{"null", &Node{Type: "image", Attrs: Attrs{BlockID: Null[string](), Core: ImageAttrs{Src: Null[string](), Title: Null[string]()}}}},
		{"overrides", &Node{Type: "heading", Attrs: Attrs{
			BlockID: Some("original"),
			Core:    HeadingAttrs{ID: Some("id"), Level: Some(2.0)},
			Block:   BlockValues{"level": 3.0, "blockId": "block"},
			carried: carriedAttrs{"level": nil, "blockId": "carried"},
		}}},
		{"escaped", &Node{Type: "text", Text: "\"\\\b\f\n\r\t\x00<&>\u2028\u2029é\xff", Attrs: Attrs{carried: carriedAttrs{"\xff<&>": "\xff<&>"}}, Marks: []Mark{{
			Type: "link",
			Attrs: MarkAttrs{
				Core:    LinkAttrs{Href: Some("https://example.test/?a=1&b=2"), Title: Null[string]()},
				carried: carriedAttrs{"href": "\"<&>\xff", "title": nil},
			},
		}}}},
		{"numbers", &Node{Type: "table_cell", Attrs: Attrs{Core: TableCellAttrs{
			Colspan:   Some(math.Inf(1)),
			Rowspan:   Some(math.NaN()),
			Colwidth:  Some([]float64{1, math.Inf(-1), 1e-7, 1e-6, 1e20, 1e21, math.Copysign(0, -1)}),
			Alignment: Some("none"),
		}}}},
		{"carried", &Node{Type: "paragraph", Attrs: Attrs{carried: carriedAttrs{
			"values":  []any{nil, true, false, int(-7), int8(-8), int16(-16), int32(-32), int64(math.MaxInt64), uint(7), uint8(8), uint16(16), uint32(32), uint64(math.MaxUint64), float32(1e-7), float32(1e-6), float32(1e21), json.Number("12.50"), []byte("<&>")},
			"strings": []string{"<&>", "\xff"},
			"empty":   []any{},
			"nil":     []string(nil),
			"bytes":   []byte(nil),
			"floats":  []float64(nil),
			"object":  map[string]any(nil),
			"nested":  map[string]any{"x": []any{math.NaN(), BlockValues{"n": math.Inf(1)}, crdt.Attributes{"n": float32(math.Inf(-1))}}},
		}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			want, err := json.Marshal(test.node.toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			for _, limit := range []int{len(want), math.MaxInt} {
				got, fits := test.node.DisplayJSONBounded(limit)
				if !fits || string(got) != string(want) {
					t.Fatalf("limit %d: got %s, fits %v; want %s", limit, got, fits, want)
				}
			}
			if got, fits := test.node.DisplayJSONBounded(len(want) - 1); fits || got != nil {
				t.Fatalf("one byte short: got %s, fits %v", got, fits)
			}
		})
	}
}

type displayWork struct{ nodes, bytes int }

func boundedWithWork(n *Node, maxBytes int) (json.RawMessage, bool, displayWork) {
	before := displayWorkSoFar()
	tree, fits := n.DisplayJSONBounded(maxBytes)
	after := displayWorkSoFar()
	return tree, fits, displayWork{nodes: after.nodes - before.nodes, bytes: after.bytes - before.bytes}
}

//nolint:paralleltest // boundedWithWork reads the whole process's count of display work.
func TestNodeDisplayJSONBoundedCountsEscapedStyledLinkExactly(t *testing.T) {
	const markdown = "[**x**](https://example.test/?a=1&b=2)"
	const want = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"https://example.test/?a=1\u0026b=2"}},{"type":"strong","attrs":{"marker":"*"}}]}]}]}`
	const exactBytes = 25 + 31 + 35 + 69 + 1 + 40 + 6
	doc := ReadForDisplay(markdown, DisplayLatest)
	got, fits, work := boundedWithWork(doc, exactBytes)
	if !fits || string(got) != want || len(got) != exactBytes {
		t.Fatalf("exact fit: got %s (%d bytes), fits %v; want %s (%d bytes)", got, len(got), fits, want, exactBytes)
	}
	if displayWorkCounted && (work.nodes != 3 || work.bytes != exactBytes) {
		t.Fatalf("fitting projection visited %d nodes and emitted %d bytes; want 3 and %d", work.nodes, work.bytes, exactBytes)
	}
	got, fits, work = boundedWithWork(doc, exactBytes-1)
	if fits || got != nil {
		t.Fatalf("one byte short: got %s, fits %v", got, fits)
	}
	if work.nodes != 0 || work.bytes != 0 {
		t.Fatalf("refusal visited %d projection nodes and emitted %d bytes", work.nodes, work.bytes)
	}
}

//nolint:paralleltest // testing.AllocsPerRun and boundedWithWork require no parallel tests.
func TestNodeDisplayJSONBoundedRefusesBeforeExpandedConversion(t *testing.T) {
	destination := "https://example.test/?" + strings.Repeat("x", 255) + "&"
	fitting := ReadForDisplay("[a **b** *c* ]("+destination+")", DisplayLatest)
	complete, err := json.Marshal(fitting.toDisplayJSON())
	if err != nil {
		t.Fatal(err)
	}
	got, fits, fitWork := boundedWithWork(fitting, 4096)
	if !fits || string(got) != string(complete) || displayWorkCounted && (fitWork.nodes == 0 || fitWork.bytes != len(complete)) {
		t.Fatalf("one triplet: got %d bytes, fits %v, work %+v; want complete %d bytes", len(got), fits, fitWork, len(complete))
	}
	markdown := "[" + strings.Repeat("a **b** *c* ", 32) + "](" + destination + ")"
	doc := ReadForDisplay(markdown, DisplayLatest)
	normal, err := json.Marshal(doc.toDisplayJSON())
	if err != nil {
		t.Fatal(err)
	}
	if len(normal) <= 4096 {
		t.Fatalf("styled destination did not expand past the private budget: %d bytes", len(normal))
	}
	for _, limit := range []int{4096, len(normal) - 1} {
		got, fits, work := boundedWithWork(doc, limit)
		if fits || got != nil {
			t.Fatalf("limit %d: got %d bytes, fits %v", limit, len(got), fits)
		}
		if work.nodes != 0 || work.bytes != 0 {
			t.Fatalf("limit %d: refusal visited %d projection nodes and emitted %d bytes", limit, work.nodes, work.bytes)
		}
	}
	refusedAllocs := testing.AllocsPerRun(10, func() {
		if got, fits := doc.DisplayJSONBounded(4096); fits || got != nil {
			t.Fatalf("private budget: got %d bytes, fits %v", len(got), fits)
		}
	})
	expandedAllocs := testing.AllocsPerRun(10, func() {
		if _, err := json.Marshal(doc.toDisplayJSON()); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("refused allocation count %.0f; full conversion allocation count %.0f", refusedAllocs, expandedAllocs)
	if refusedAllocs >= expandedAllocs/2 {
		t.Fatalf("refusal allocated %.0f times, full conversion %.0f; refusal must stop before expanded conversion", refusedAllocs, expandedAllocs)
	}
}
