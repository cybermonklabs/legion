package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestEnsureBlockIDsStampsMissingBlocksInPreorder(t *testing.T) {
	installCounterBlockIDs(t)
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "heading", Children: []*Node{{Type: "text", Text: "Title"}}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("kept")}, Children: []*Node{{Type: "text", Text: "Body"}}},
		{Type: "hr"},
	}}

	changed := EnsureBlockIDs(tree)
	if !changed {
		t.Fatal("EnsureBlockIDs() changed = false, want true")
	}
	if got, want := blockIDs(tree), []string{"b-000001", "kept", "b-000002"}; !equalStrings(got, want) {
		t.Fatalf("block ids = %q, want %q", got, want)
	}
}

func TestEnsureBlockIDsRemintsDuplicateAfterFirstOccurrence(t *testing.T) {
	installCounterBlockIDs(t)
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("same")}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("same")}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("other")}},
	}}

	changed := EnsureBlockIDs(tree)
	if !changed {
		t.Fatal("EnsureBlockIDs() changed = false, want true")
	}
	if got, want := blockIDs(tree), []string{"same", "b-000001", "other"}; !equalStrings(got, want) {
		t.Fatalf("block ids = %q, want %q", got, want)
	}
}

func TestBlockIDForRangeUsesTheLowestContainingBlock(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tree *Node
		r    Range
		want string
	}{
		{
			name: "within one block",
			tree: &Node{Type: "doc", Children: []*Node{{
				Type: "paragraph", Attrs: Attrs{BlockID: Some("paragraph")},
				Children: []*Node{{Type: "text", Text: "Anchored text"}},
			}}},
			r:    Range{From: 1, To: 9},
			want: "paragraph",
		},
		{
			name: "siblings under one list item",
			tree: &Node{Type: "doc", Children: []*Node{{
				Type: "bullet_list", Attrs: Attrs{BlockID: Some("list")}, Children: []*Node{{
					Type: "list_item", Attrs: Attrs{BlockID: Some("item")}, Children: []*Node{
						{Type: "paragraph", Attrs: Attrs{BlockID: Some("first")}, Children: []*Node{{Type: "text", Text: "One"}}},
						{Type: "paragraph", Attrs: Attrs{BlockID: Some("second")}, Children: []*Node{{Type: "text", Text: "Two"}}},
					},
				}},
			}}},
			r:    Range{From: 3, To: 11},
			want: "item",
		},
		{
			name: "siblings under document root",
			tree: &Node{Type: "doc", Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("first")}, Children: []*Node{{Type: "text", Text: "One"}}},
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("second")}, Children: []*Node{{Type: "text", Text: "Two"}}},
			}},
			r:    Range{From: 1, To: 9},
			want: "",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			blockID, err := BlockIDForRange(test.tree, test.r)
			if err != nil {
				t.Fatalf("BlockIDForRange: %v", err)
			}
			if blockID != test.want {
				t.Fatalf("BlockIDForRange = %q, want %q", blockID, test.want)
			}
		})
	}
}

// markedText is a text node carrying one comment mark of each id, which gives the test a range
// for each case without counting positions: FindMarks reads the range the mark covers.
func markedText(text string, ids ...string) *Node {
	node := &Node{Type: "text", Text: text}
	for _, id := range ids {
		node.Marks = append(node.Marks, Mark{Type: "proofComment", Attrs: decodeMarkAttrs("proofComment", map[string]any{"id": id}, false)})
	}
	return node
}

// A batch of ranges gets the block id each range gets alone (BlockIDForRange), and the one walk
// reads beside it what tells a second holder's range from the first holder's and a range no block
// holds from one in a block that carries no id. The batch reads its ranges in the order of their
// starts, so it is given them in document order and in the reverse of it, and answers each range
// in its own place either way.
func TestABatchOfRangesGetsTheBlockIDsEachRangeGetsAlone(t *testing.T) {
	t.Parallel()
	// Two top-level paragraphs hold one id, as a peer's split leaves them until the settlement
	// repairs it; the list item carries an id its paragraphs do not; the last paragraph carries
	// none, as a peer's new paragraph does until the settlement stamps it.
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("b")}, Children: []*Node{markedText("Alpha", "alpha", "across")}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("b")}, Children: []*Node{markedText("Beta", "beta", "across")}},
		{Type: "bullet_list", Attrs: Attrs{BlockID: Some("list")}, Children: []*Node{{
			Type: "list_item", Attrs: Attrs{BlockID: Some("item")}, Children: []*Node{
				{Type: "paragraph", Children: []*Node{markedText("Gamma", "gamma", "nested")}},
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("delta")}, Children: []*Node{markedText("Delta", "nested")}},
			},
		}}},
		{Type: "paragraph", Children: []*Node{markedText("Epsilon", "epsilon")}},
	}}
	tests := []struct {
		mark        string
		id          string
		firstHolder bool
		insideBlock bool
	}{
		{mark: "alpha", id: "b", firstHolder: true, insideBlock: true},
		{mark: "beta", id: "b", firstHolder: false, insideBlock: true},
		{mark: "across", id: "", firstHolder: false, insideBlock: false},
		{mark: "gamma", id: "item", firstHolder: true, insideBlock: true},
		{mark: "nested", id: "item", firstHolder: true, insideBlock: true},
		{mark: "epsilon", id: "", firstHolder: false, insideBlock: true},
	}
	keys := make([]MarkRef, len(tests))
	for index, test := range tests {
		keys[index] = MarkRef{Type: "proofComment", ID: test.mark}
	}
	found := FindMarks(tree, keys)
	ranges := make([]Range, len(tests))
	for index, key := range keys {
		hit, ok := found[key]
		if !ok {
			t.Fatalf("the mark %s is not in the tree", key.ID)
		}
		ranges[index] = hit.Range
	}

	for _, reversed := range []bool{false, true} {
		given := slices.Clone(ranges)
		if reversed {
			slices.Reverse(given)
		}
		blocks, ids, err := BlockIDsForRanges(tree, given)
		if err != nil {
			t.Fatalf("BlockIDsForRanges: %v", err)
		}
		if reversed {
			slices.Reverse(blocks)
		}
		if want := map[string]struct{}{"b": {}, "list": {}, "item": {}, "delta": {}}; !reflect.DeepEqual(ids, want) {
			t.Errorf("the tree's block ids = %v, want %v", ids, want)
		}
		for index, test := range tests {
			alone, err := BlockIDForRange(tree, ranges[index])
			if err != nil {
				t.Fatalf("BlockIDForRange of %s: %v", test.mark, err)
			}
			if alone != test.id {
				t.Errorf("BlockIDForRange of %s = %q, want %q", test.mark, alone, test.id)
			}
			got := blocks[index]
			if got.ID != alone {
				t.Errorf("the batch (reversed %t) gives %s the block %q, want %q, the id it gets alone", reversed, test.mark, got.ID, alone)
			}
			if got.FirstHolder != test.firstHolder || got.InsideBlock != test.insideBlock {
				t.Errorf("the batch (reversed %t) reads %s as first holder %t inside a block %t, want %t and %t",
					reversed, test.mark, got.FirstHolder, got.InsideBlock, test.firstHolder, test.insideBlock)
			}
		}
	}

	if _, _, err := BlockIDsForRanges(nil, ranges); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("BlockIDsForRanges of no document = %v, want %v, the refusal BlockIDForRange gives", err, ErrTargetNotFound)
	}
}

// TextblocksForRanges answers each range with the textblocks it lies in, the one that holds it
// whole or else each one it covers in document order, whatever order the ranges are given in: its
// one walk reads them in the order of their starts.
func TestTextblocksForRangesAnswersEachRangeInItsOwnPlace(t *testing.T) {
	t.Parallel()
	paragraph := func(text *Node) *Node { return &Node{Type: "paragraph", Children: []*Node{text}} }
	item := func(text *Node) *Node { return &Node{Type: "list_item", Children: []*Node{paragraph(text)}} }
	tree := &Node{Type: "doc", Children: []*Node{
		paragraph(markedText("Alpha", "alpha", "wide")),
		{Type: "bullet_list", Children: []*Node{
			item(markedText("One", "items", "wide")),
			item(markedText("Two", "items", "wide", "two")),
		}},
		paragraph(markedText("Omega", "omega")),
	}}
	tests := []struct {
		mark string
		lies []string
	}{
		{mark: "alpha", lies: []string{"Alpha"}},
		{mark: "wide", lies: []string{"Alpha", "One", "Two"}},
		{mark: "items", lies: []string{"One", "Two"}},
		{mark: "two", lies: []string{"Two"}},
		{mark: "omega", lies: []string{"Omega"}},
	}
	keys := make([]MarkRef, len(tests))
	for index, test := range tests {
		keys[index] = MarkRef{Type: "proofComment", ID: test.mark}
	}
	found := FindMarks(tree, keys)
	ranges := make([]Range, len(tests))
	for index, key := range keys {
		hit, ok := found[key]
		if !ok {
			t.Fatalf("the mark %s is not in the tree", key.ID)
		}
		ranges[index] = hit.Range
	}
	for _, reversed := range []bool{false, true} {
		given := slices.Clone(ranges)
		if reversed {
			slices.Reverse(given)
		}
		blocks := TextblocksForRanges(tree, given)
		if reversed {
			slices.Reverse(blocks)
		}
		for index, test := range tests {
			var lies []string
			for _, block := range blocks[index] {
				lies = append(lies, TextContent(block.Node))
			}
			if !slices.Equal(lies, test.lies) {
				t.Errorf("the ranges given reversed %t: %s lies in %q, want %q", reversed, test.mark, lies, test.lies)
			}
		}
	}
}

func TestEnsureBlockIDsStampsNestedStructuralBlocks(t *testing.T) {
	tree := &Node{Type: "doc", Children: []*Node{{
		Type: "bullet_list", Children: []*Node{{
			Type: "list_item", Children: []*Node{{
				Type: "paragraph", Children: []*Node{{Type: "text", Text: "Nested"}},
			}},
		}},
	}}}
	installCounterBlockIDs(t)
	EnsureBlockIDs(tree)
	if got, want := blockIDs(tree), []string{"b-000001", "b-000002", "b-000003"}; !equalStrings(got, want) {
		t.Fatalf("block ids = %q, want %q", got, want)
	}
}

func TestParseStampsBlocksWithInjectedGenerator(t *testing.T) {
	installCounterBlockIDs(t)

	tree, err := Parse("# Title\n\n- Nested\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := blockIDs(tree), []string{"b-000001", "b-000002", "b-000003", "b-000004"}; !equalStrings(got, want) {
		t.Fatalf("parsed block ids = %q, want %q", got, want)
	}
}

// ParseWithBlockIDs stamps every block from the generator its caller hands it and from nothing
// else: two parses running at once, each with a counter of its own, each number their blocks 1,
// 2, … in document order under their own prefix, and each tree is Parse's apart from its ids.
// A generator installed for the whole process (SetBlockIDGenerator) fails this.
func TestParseWithBlockIDsStampsFromItsCallersGeneratorAlone(t *testing.T) {
	t.Parallel()
	var builder strings.Builder
	builder.WriteString("# Title\n\n")
	for index := range 200 {
		fmt.Fprintf(&builder, "Paragraph %d.\n\n- item %d\n\n", index, index)
	}
	markdown := builder.String()
	want, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	blocks := len(blockIDs(want))

	const parses = 25
	start := make(chan struct{})
	var group sync.WaitGroup
	for _, prefix := range []string{"first", "second"} {
		group.Go(func() {
			<-start
			for parse := range parses {
				minted := 0
				tree, err := ParseWithBlockIDs(markdown, func() string {
					minted++
					return fmt.Sprintf("%s-%d", prefix, minted)
				})
				if err != nil {
					t.Errorf("parse %d under the %s counter: %v", parse+1, prefix, err)
					return
				}
				ids := blockIDs(tree)
				if len(ids) != blocks {
					t.Errorf("parse %d under the %s counter stamped %d blocks, not %d", parse+1, prefix, len(ids), blocks)
					return
				}
				for index, id := range ids {
					if own := fmt.Sprintf("%s-%d", prefix, index+1); id != own {
						t.Errorf("parse %d under the %s counter stamped block %d %q, not %q", parse+1, prefix, index+1, id, own)
						return
					}
				}
				if !reflect.DeepEqual(withoutBlockIDs(tree), withoutBlockIDs(want)) {
					t.Errorf("parse %d under the %s counter is not Parse's tree apart from its ids", parse+1, prefix)
					return
				}
			}
		})
	}
	close(start)
	group.Wait()
}

func installCounterBlockIDs(t *testing.T) {
	t.Helper()
	SetBlockIDGenerator(counterBlockIDs())
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
}

func counterBlockIDs() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("b-%06d", n)
	}
}
func blockIDs(tree *Node) []string {
	var ids []string
	walk(tree, func(node *Node, _ []int, _, _ int) bool {
		if node.Type != "doc" && !isInlineNodeType(node.Type) {
			ids = append(ids, node.ID())
		}
		return true
	})
	return ids
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// A document that names no block id twice parses under ParseForWrite exactly as Parse reads it
// with line feeds alone (LineFeeds): the same tree, the same ids and the same rendering, for every
// corpus document, typed blocks with and without an explicit id included.
func TestParseForWriteParsesADocumentWithoutRepeatsAsParseDoes(t *testing.T) {
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		SetBlockIDGenerator(counterBlockIDs())
		parsed, err := Parse(LineFeeds(string(markdown)))
		if err != nil {
			t.Fatalf("%s: Parse: %v", path, err)
		}
		SetBlockIDGenerator(counterBlockIDs())
		written, err := ParseForWrite(string(markdown), nil)
		if err != nil {
			t.Fatalf("%s: ParseForWrite: %v", path, err)
		}
		if !reflect.DeepEqual(written, parsed) {
			t.Fatalf("%s: ParseForWrite and Parse differ:\n%#v\n%#v", path, written, parsed)
		}
	}
}

// A write is judged by what it adds to the live document, never by a repeat the live document
// already carries: a browser write can leave one until settlement repairs it, and an insert, an
// accept or an upload beside it is not the one repeating anything. Only an id the stored document
// would carry on more blocks than the live one does is refused, and the refusal names it.
func TestRepeatedBlockIDJudgesOnlyWhatTheWriteAdds(t *testing.T) {
	t.Parallel()
	parse := func(markdown string, ids ...string) *Node {
		t.Helper()
		tree, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		for index, id := range ids {
			if id != "" {
				tree.Children[index].Attrs.BlockID = Some(id)
			}
		}
		return tree
	}
	const two = "First.\n\nSecond.\n"
	const note = ":::callout{#note}\nA note.\n:::\n"
	repeated := parse(two, "p1", "p1")
	for _, test := range []struct {
		name              string
		live, next, named *Node
		want              string
	}{
		{name: "a fresh typed block beside a live repeat", live: repeated,
			next: parse(two+"\n"+":::callout{#fresh}\nA note.\n:::\n", "p1", "p1")},
		{name: "the live repeat carried back whole", live: repeated, next: parse(two, "p1", "p1")},
		{name: "a third block under the live repeat's id", live: repeated,
			next: parse(two+"\nThird.\n", "p1", "p1", "p1"), want: "p1"},
		{name: "a new block under a held id", live: parse(two, "p1", "p2"),
			next: parse("Zero.\n\n"+two, "p1", "p1", "p2"), want: "p1"},
		{name: "a new block under a held typed block's id", live: parse(note+"\n"+two, "", "p1", "p2"),
			next: parse(note+"\n"+note+"\n"+two, "note", "note", "p1", "p2"), want: "note"},
		{name: "a held block replaced by one naming its id", live: parse(note+"\n"+two, "", "p1", "p2"),
			next: parse(":::callout{#note kind=\"warning\"}\nReworded.\n:::\n\n"+two, "", "p1", "p2")},
		{name: "markdown naming one id twice, with no live document",
			next: parse(note+"\n"+note, "note", "note"), want: "note"},
		{name: "a split block's id on both halves, which the write never named", live: parse(two, "p1", "p2"),
			next: parse("Fir\n\n"+note+"\nst.\n\nSecond.\n", "p1", "", "p1", "p2"), named: parse(note)},
		{name: "a named id beside a split block's halves", live: parse(note+"\n"+two, "", "p1", "p2"),
			next:  parse(note+"\n"+"Fir\n\n"+note+"\nst.\n\nSecond.\n", "note", "p1", "note", "p1", "p2"),
			named: parse(note, "note"), want: "note"},
	} {
		t.Run(test.name, func(t *testing.T) {
			named := test.named
			if named == nil {
				named = test.next
			}
			err := RepeatedBlockID(test.live, test.next, named)
			if test.want == "" {
				if err != nil {
					t.Fatalf("RepeatedBlockID = %v, want nil", err)
				}
				return
			}
			if want := fmt.Sprintf("block id %q would name two blocks", test.want); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("RepeatedBlockID = %v, want %q", err, want)
			}
		})
	}
}

// ParseWrittenAsReplacement is the parse a replacement makes over a live document that holds what
// its markdown holds. It makes neither refusal such a document relaxes - a block id named on two
// blocks and an element this build cannot create yet - which ParseWritten over no live document
// makes, and which ParseWritten over a live document holding the same does not make either. A
// repeated id stays on its first block and the next is minted another, as any write's ids are
// (EnsureBlockIDs), and an element this build cannot create is rendered as it is written. Every
// other refusal of ParseWritten it makes alike: the read-back's among them, which the relaxed
// refusal no longer comes before.
func TestParseWrittenAsReplacementMakesNoRefusalALiveDocumentRelaxes(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	t.Cleanup(restore)
	const note = ":::callout{#note}\nA note.\n:::\n"
	const future = ":::future{#future-1}\nBody.\n:::\n"
	const misread = "2. [^N]:\n       12. *\n       --\n"
	repeated, err := Parse(note + "\n" + ":::callout{#other}\nA note.\n:::\n")
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	repeated.Children[1].Attrs.BlockID = Some("note")
	held, err := Parse(future)
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	for _, test := range []struct {
		name, markdown, refusal, rendering string
		live                               *Node
	}{
		{name: "a block id named on two blocks", markdown: note + "\n" + note, refusal: `block id "note" would name two blocks`,
			rendering: ":::callout{#note kind=\"note\" title=\"\"}\nA note.\n:::\n\n:::callout{#b-000002 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			live:      repeated},
		{name: "an element this build cannot create yet", markdown: future, refusal: "cannot write it yet", rendering: future, live: held},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, _, err := ParseWritten(test.markdown, nil); err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ParseWritten over no live document = %v, want the refusal a live document relaxes, naming %q", err, test.refusal)
			}
			if _, _, _, err := ParseWritten(test.markdown, test.live); err != nil {
				t.Fatalf("ParseWritten over a live document holding the same = %v, want it taken", err)
			}
			installCounterBlockIDs(t)
			if _, read, err := ParseWrittenAsReplacement(test.markdown); err != nil || read.Markdown != test.rendering {
				t.Fatalf("ParseWrittenAsReplacement = %q, %v; want %q", read.Markdown, err, test.rendering)
			}
			_, _, err := ParseWrittenAsReplacement(test.markdown + "\n" + misread)
			if !errors.Is(err, ErrRenderingRefused) || strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ParseWrittenAsReplacement beside a rendering no reader reads back = %v, want ErrRenderingRefused", err)
			}
		})
	}
}
