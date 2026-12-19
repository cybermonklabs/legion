package pmdoc

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// decodedStamp is what the answer carried before the JSON stamp, and still carries where a tree
// has anchor marks to draw or the JSON stamp declines it: tree decoded, its top-level IDs and its
// segments stamped and the nodes encoded again, or tree itself where it does not decode or encode.
func decodedStamp(tree []byte, sources DisplaySources, blocks []BlockOffset, segments []AnchorMarkSegment, warn func(string, ...any)) []byte {
	var served Node
	if err := UnmarshalServedTree(tree, &served); err != nil {
		return tree
	}
	StampTopLevelBlockIDs(&served, sources, blocks, warn)
	StampAnchorMarks(&served, sources, blocks, segments, warn)
	encoded, err := MarshalServedTree(&served)
	if err != nil {
		return tree
	}
	return encoded
}

func recordStampWarnings(into *[]string) func(string, ...any) {
	return func(message string, args ...any) {
		*into = append(*into, fmt.Sprintf("%s %v", message, args))
	}
}

func firstStampDifference(got, want []byte) string {
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	from := max(at-60, 0)
	return fmt.Sprintf("%d bytes differ from the decoded stamp's %d at byte %d: got …%s…, want …%s…",
		len(got), len(want), at, got[from:min(at+60, len(got))], want[from:min(at+60, len(want))])
}

// liveBlocksProvingEachID is a live block for each served child its source range draws, each
// under an ID of its own and of that child's type, in the order the live offsets keep.
func liveBlocksProvingEachID(served *Node, sources DisplaySources) []BlockOffset {
	var blocks []BlockOffset
	for i, span := range sources.Blocks {
		if i < len(served.Children) && span.From < span.To {
			blocks = append(blocks, BlockOffset{ID: fmt.Sprintf("live-%d", i), Type: served.Children[i].Type, From: span.From, To: span.To})
		}
	}
	slices.SortStableFunc(blocks, func(a, b BlockOffset) int { return cmp.Compare(a.To, b.To) })
	return blocks
}

type liveBlockVariant struct {
	name   string
	blocks []BlockOffset
}

func liveBlockVariants(proving []BlockOffset) []liveBlockVariant {
	variants := []liveBlockVariant{{"each block proving its ID", proving}}
	if len(proving) > 1 {
		repeated := slices.Clone(proving)
		repeated[1].ID = repeated[0].ID
		variants = append(variants, liveBlockVariant{"two blocks sharing an ID", repeated})
	}
	if len(proving) > 0 {
		variants = append(variants, liveBlockVariant{"the first range missing", slices.Clone(proving[1:])})
		mismatched := slices.Clone(proving)
		last := len(mismatched) - 1
		mismatched[last].Type = "not_" + mismatched[last].Type
		variants = append(variants, liveBlockVariant{"the last block of another type", mismatched})
	}
	return variants
}

func topLevelStampIDs(t *testing.T, tree []byte) (ids []any, held []bool) {
	t.Helper()
	var served Node
	if err := UnmarshalServedTree(tree, &served); err != nil {
		t.Fatalf("decode %s: %v", tree, err)
	}
	ids, held = make([]any, len(served.Children)), make([]bool, len(served.Children))
	for i, child := range served.Children {
		ids[i], held[i] = child.Attrs.asMap(child.Type, false)[BlockIDAttr]
	}
	return ids, held
}

// Every corpus document's stored tree, in every display mode, takes the same bytes and the same
// warnings from the JSON stamp as from decoding, stamping and encoding it: against live blocks
// that each prove an ID, and against live blocks that share an ID, lack a range or name another
// type. The tree the first of those answered is stamped again under each, so the copy keeps,
// replaces and removes IDs a tree already holds as well as writing new ones.
func TestStampTopLevelBlockIDsJSONWritesTheDecodedStampsBytes(t *testing.T) {
	t.Parallel()
	const unpaired, undrawn = "served block has no matching live range", "served block does not draw one live block of its type"
	var sets, keeps, removes, unpairedWarnings, undrawnWarnings int
	for _, dir := range []string{"corpus", "corpus-display"} {
		paths, err := filepath.Glob(filepath.Join("testdata", dir, "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: %d Markdown documents, %v", dir, len(paths), err)
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			markdown := string(raw)
			for _, mode := range []struct {
				name string
				mode DisplayMode
			}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
				name := dir + "/" + filepath.Base(path) + " " + mode.name
				stored, sources, _ := DisplayTreeWithSourcesToStore(TextSum(markdown), markdown, mode.mode)
				if len(stored) == 0 {
					continue
				}
				var served Node
				if err := UnmarshalServedTree(stored, &served); err != nil {
					t.Errorf("%s: decode the stored tree: %v", name, err)
					continue
				}
				proving := liveBlocksProvingEachID(&served, sources)
				stamped := decodedStamp(stored, sources, proving, nil, nil)
				for _, input := range []struct {
					name string
					tree []byte
				}{{"stored", stored}, {"stamped", stamped}} {
					for _, live := range liveBlockVariants(proving) {
						label := name + ", " + input.name + " tree, " + live.name
						var want, got []string
						wantTree := decodedStamp(input.tree, sources, live.blocks, nil, recordStampWarnings(&want))
						gotTree, ok := StampTopLevelBlockIDsJSON(input.tree, sources, live.blocks, recordStampWarnings(&got))
						if !ok {
							t.Errorf("%s: the JSON stamp did not read the tree", label)
							continue
						}
						if !bytes.Equal(gotTree, wantTree) {
							t.Errorf("%s: %s", label, firstStampDifference(gotTree, wantTree))
						}
						if !slices.Equal(got, want) {
							t.Errorf("%s: warnings %q, want %q", label, got, want)
						}
						for _, warning := range want {
							switch {
							case strings.HasPrefix(warning, unpaired):
								unpairedWarnings++
							case strings.HasPrefix(warning, undrawn):
								undrawnWarnings++
							}
						}
						before, heldBefore := topLevelStampIDs(t, input.tree)
						after, heldAfter := topLevelStampIDs(t, wantTree)
						for i := range after {
							switch {
							case heldBefore[i] && !heldAfter[i]:
								removes++
							case heldAfter[i] && heldBefore[i] && before[i] == after[i]:
								keeps++
							case heldAfter[i]:
								sets++
							}
						}
					}
				}
			}
		}
	}
	if sets == 0 || keeps == 0 || removes == 0 || unpairedWarnings == 0 || undrawnWarnings == 0 {
		t.Errorf("the corpus set %d IDs, kept %d and removed %d, and warned %d times of an unpaired block and %d of an undrawn one; each must happen",
			sets, keeps, removes, unpairedWarnings, undrawnWarnings)
	}
}

// A tree in a form other than the encoder's is written as the decoded stamp writes it, or
// declined, with no warning, so that the caller takes the decoded path: the JSON stamp never
// answers other bytes.
func TestStampTopLevelBlockIDsJSONWritesOtherFormsAsTheDecodedStampOrDeclines(t *testing.T) {
	t.Parallel()
	sources := DisplaySources{
		Blocks:     []DisplaySourceRange{{0, 5}, {5, 10}, {10, 15}},
		Textblocks: [][]DisplaySourceRun{{{0, 0, 1, false}}, {{0, 5, 1, false}}, {{0, 10, 1, false}}},
	}
	proving := []BlockOffset{
		{ID: "one", Type: "paragraph", From: 0, To: 5},
		{ID: "two", Type: "heading", From: 5, To: 10},
		{ID: "three", Type: "paragraph", From: 10, To: 15},
	}
	repeated := slices.Clone(proving)
	repeated[2].ID = repeated[0].ID
	const text = `"content":[{"type":"text","text":"x"}]`
	const paragraph = `{"type":"paragraph",` + text + `}`
	const heading = `{"type":"heading","attrs":{"level":2},` + text + `}`
	doc := func(first, second, third string) string {
		return `{"type":"doc","content":[` + first + "," + second + "," + third + `]}`
	}
	withAttrs := func(attrs string) string { return `{"type":"paragraph","attrs":` + attrs + "," + text + `}` }
	for _, row := range []struct {
		name     string
		tree     string
		blocks   []BlockOffset
		ok       bool
		segments []AnchorMarkSegment
		// decoded and its warnings are the decoded stamp's answer to a tree the JSON stamp declines.
		decoded         string
		decodedWarnings []string
	}{
		{name: "the encoder's form", tree: doc(paragraph, heading, paragraph), ok: true},
		{name: "strings escaped as encoding/json escapes them", ok: true,
			tree: doc(`{"type":"paragraph","content":[{"type":"text","text":"a \u003c b \u0026 c \u003e d \u2028 \ufffd \/ \u0041"}]}`, heading, paragraph)},
		{name: "names written with escapes", ok: true, tree: `{"typ\u0065":"doc","content":[` + paragraph + "," + heading + `,{"type":"paragraph","\u0061ttrs":{"bl\u006fckId":"x"},` + text + `}]}`},
		{name: "whitespace", ok: true, tree: "{ \"type\" : \"doc\",\n\t\"content\" : [ " + paragraph + " ,\n" + heading + ",\r\n" + paragraph + " ] }\n"},
		{name: "numbers in other spellings", ok: true,
			tree: doc(withAttrs(`{"a":2.50,"b":1e2,"c":-0,"d":1E-7,"e":123456789012345678901234}`), `{"type":"heading","attrs":{"level":2.0},`+text+`}`, paragraph)},
		{name: "attribute values holding objects and arrays", ok: true,
			tree: doc(withAttrs(`{"items":["b","a"],"meta":{"a":null,"b":[true,{},[]],"c":false}}`), heading, paragraph)},
		{name: "a blockId that is no string", ok: true, tree: doc(withAttrs(`{"blockId":7}`), heading, paragraph)},
		{name: "a blockId replaced between other attributes", ok: true, tree: doc(withAttrs(`{"align":"x","blockId":"old","zz":1}`), heading, paragraph)},
		{name: "a blockId written between other attributes", ok: true, tree: doc(withAttrs(`{"align":"x","zz":1}`), heading, paragraph)},
		{name: "a blockId written after the other attributes", ok: true, tree: doc(withAttrs(`{"align":"x"}`), heading, paragraph)},
		{name: "a blockId written before the other attributes", ok: true, tree: doc(withAttrs(`{"zz":"x"}`), heading, paragraph)},
		{name: "a blockId removed as the only attribute", blocks: repeated, ok: true, tree: doc(withAttrs(`{"blockId":"one"}`), heading, paragraph)},
		{name: "a blockId removed before other attributes", blocks: repeated, ok: true, tree: doc(withAttrs(`{"blockId":"one","zz":1}`), heading, paragraph)},
		{name: "a blockId removed after other attributes", blocks: repeated, ok: true, tree: doc(withAttrs(`{"align":"x","blockId":"one"}`), heading, paragraph)},
		{name: "a blockId removed between other attributes", blocks: repeated, ok: true, tree: doc(withAttrs(`{"align":"x","blockId":"one","zz":1}`), heading, paragraph)},
		{name: "a blockId kept", ok: true, tree: doc(withAttrs(`{"blockId":"one"}`), heading, paragraph)},
		{name: "an ID to write that needs an escape", ok: true, tree: doc(paragraph, heading, paragraph),
			blocks: []BlockOffset{{ID: "o\"ne<", Type: "paragraph", From: 0, To: 5}, proving[1], proving[2]}},
		{name: "fewer children than ranges", ok: true, tree: `{"type":"doc","content":[` + paragraph + `]}`},
		{name: "no children", ok: true, tree: `{"type":"doc"}`},
		{name: "marks and inline nodes", ok: true, tree: doc(`{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"em"},{"type":"link","attrs":{"href":"h","title":null}}]},{"type":"image","attrs":{"src":"s"},"marks":[{"type":"strong"}]}]}`, heading, paragraph)},
		{name: "content before marks", tree: doc(`{"type":"paragraph","content":[{"type":"image","content":[{"type":"text","text":"x"}],"marks":[{"type":"em"}]}]}`, heading, paragraph)},
		{name: "content before text", tree: doc(`{"type":"paragraph","content":[{"type":"text","content":[{"type":"text","text":"x"}],"text":"y"}]}`, heading, paragraph)},
		{name: "attributes after content", tree: doc(`{"type":"paragraph",`+text+`,"attrs":{"a":1}}`, heading, paragraph)},
		{name: "type after attributes", tree: doc(`{"attrs":{"a":1},"type":"paragraph",`+text+`}`, heading, paragraph)},
		{name: "no type", tree: doc(`{`+text+`}`, heading, paragraph)},
		{name: "a type that is no string", tree: doc(`{"type":null,`+text+`}`, heading, paragraph)},
		{name: "an unknown member", tree: `{"type":"doc","extra":1,"content":[` + paragraph + "," + heading + "," + paragraph + `]}`},
		{name: "a member named in another case", tree: doc(`{"type":"paragraph","Content":[{"type":"text","text":"x"}]}`, heading, paragraph)},
		{name: "empty attributes", tree: doc(withAttrs(`{}`), heading, paragraph)},
		{name: "attributes that are null", tree: doc(withAttrs(`null`), heading, paragraph)},
		{name: "empty text", tree: doc(`{"type":"paragraph","content":[{"type":"text","text":""}]}`, heading, paragraph)},
		{name: "empty content", tree: doc(`{"type":"paragraph","content":[]}`, heading, paragraph)},
		{name: "empty marks", tree: doc(`{"type":"paragraph","content":[{"type":"text","text":"x","marks":[]}]}`, heading, paragraph)},
		{name: "a mark with no type", tree: doc(`{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"attrs":{"a":1}}]}]}`, heading, paragraph)},
		{name: "attributes out of order", tree: doc(withAttrs(`{"zz":1,"align":"x"}`), heading, paragraph)},
		{name: "nested keys out of order", tree: doc(withAttrs(`{"meta":{"b":1,"a":2}}`), heading, paragraph)},
		{name: "an attribute name holding an escape", tree: doc(withAttrs(`{"a\"b":1}`), heading, paragraph)},
		{name: "a repeated attribute", tree: doc(withAttrs(`{"a":1,"a":1}`), heading, paragraph)},
		{name: "a repeated member", tree: `{"type":"doc","type":"doc","content":[` + paragraph + `]}`},
		{name: "a number too large for a float", tree: doc(withAttrs(`{"a":1e400}`), heading, paragraph)},
		{name: "a lone surrogate", tree: doc(`{"type":"paragraph","content":[{"type":"text","text":"\ud800"}]}`, heading, paragraph)},
		// A null child proves no ID and holds no textblock the sources can count, so the decoded
		// stamp warns of it, gives its neighbours their IDs, draws the marks before it and refuses
		// those after it.
		{name: "a null child", tree: doc(paragraph, "null", paragraph),
			segments: []AnchorMarkSegment{
				{Mark: Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("before")}}}, Range: RenderSourceRange{From: 0, To: 1, OK: true}},
				{Mark: Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("after")}}}, Range: RenderSourceRange{From: 10, To: 11, OK: true}},
			},
			decoded: `{"type":"doc","content":[{"type":"paragraph","attrs":{"blockId":"one"},"content":[{"type":"text","text":"x","marks":[{"type":"proofComment","attrs":{"id":"before"}}]}]},` +
				`null,{"type":"paragraph","attrs":{"blockId":"three"},"content":[{"type":"text","text":"x"}]}]}`,
			decodedWarnings: []string{
				"served block is null [index 1]",
				"anchor mark does not map to served text [mark_id after offset 10 block_id three]",
			}},
		{name: "a root that is an array", tree: "[" + paragraph + "]"},
		{name: "a root that is null", tree: "null"},
		{name: "a value after the root", tree: doc(paragraph, heading, paragraph) + " {}"},
		{name: "a truncated tree", tree: doc(paragraph, heading, paragraph)[:40]},
	} {
		blocks := row.blocks
		if blocks == nil {
			blocks = proving
		}
		var got []string
		gotTree, ok := StampTopLevelBlockIDsJSON([]byte(row.tree), sources, blocks, recordStampWarnings(&got))
		if ok != row.ok {
			t.Errorf("%s: the JSON stamp read the tree: %t, want %t", row.name, ok, row.ok)
			continue
		}
		if !ok {
			if len(got) != 0 {
				t.Errorf("%s: the JSON stamp declined the tree after warning %q", row.name, got)
			}
			if row.decoded != "" {
				var want []string
				if answer := decodedStamp([]byte(row.tree), sources, blocks, row.segments, recordStampWarnings(&want)); string(answer) != row.decoded {
					t.Errorf("%s: the decoded stamp answered %s, want %s", row.name, answer, row.decoded)
				}
				if !slices.Equal(want, row.decodedWarnings) {
					t.Errorf("%s: the decoded stamp warned %q, want %q", row.name, want, row.decodedWarnings)
				}
			}
			continue
		}
		var want []string
		wantTree := decodedStamp([]byte(row.tree), sources, blocks, row.segments, recordStampWarnings(&want))
		if !bytes.Equal(gotTree, wantTree) {
			t.Errorf("%s: %s", row.name, firstStampDifference(gotTree, wantTree))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: warnings %q, want %q", row.name, got, want)
		}
	}
}
