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

	"github.com/sjawhar/envoy/dispatchbody/lineending"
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

func TestEnsureBlockIDsSparseCopiesOnlyRepairedPaths(t *testing.T) {
	t.Parallel()
	tree, census := liveBlockIDCensus(t, &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("same")}},
		{Type: "blockquote", Attrs: Attrs{BlockID: Some("quote")}, Children: []*Node{
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("same")}},
			{Type: "paragraph"},
		}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("kept")}},
	}})
	first, nested, kept := tree.Children[0], tree.Children[1], tree.Children[2]
	duplicate, missing := nested.Children[0], nested.Children[1]
	repaired, stamped, err := ensureBlockIDsSparse(WholeDocument(tree), census, counterBlockIDs())
	if err != nil || stamped != 2 {
		t.Fatalf("the repair stamped %d ids, %v; want 2", stamped, err)
	}
	next := repaired.node()
	if next == tree || next.Children[1] == nested || next.Children[1].Children[0] == duplicate || next.Children[1].Children[1] == missing {
		t.Fatal("an id repair kept a mutated node or ancestor shared with the input")
	}
	if first.ID() != "same" || duplicate.ID() != "same" || missing.ID() != "" || BlockIDRepairCount(tree) != 2 {
		t.Fatal("an id repair changed the input tree")
	}
	if next.Children[0] != first || next.Children[2] != kept || next.Children[1].ID() != "quote" {
		t.Fatal("an id repair copied an untouched sibling or changed a kept id")
	}
	if repairs := BlockIDRepairCount(next); repairs != 0 {
		t.Fatalf("the repaired tree needs %d further repairs, want none", repairs)
	}
	settled, census := liveBlockIDCensus(t, next)
	again := WholeDocument(settled)
	if out, stamped, err := ensureBlockIDsSparse(again, census, counterBlockIDs()); err != nil || stamped != 0 || out != again {
		t.Fatalf("an already repaired tree was copied or stamped %d ids: %v", stamped, err)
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

func commentedText(text string, ids ...string) *Node {
	node := &Node{Type: "text", Text: text}
	for _, id := range ids {
		node.Marks = append(node.Marks, Mark{Type: "proofComment", Attrs: decodeMarkAttrs("proofComment", map[string]any{"id": id}, false)})
	}
	return node
}

func TestABatchOfRangesGetsTheBlockIDsEachRangeGetsAlone(t *testing.T) {
	t.Parallel()
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("b")}, Children: []*Node{commentedText("Alpha", "alpha", "across")}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("b")}, Children: []*Node{commentedText("Beta", "beta", "across")}},
		{Type: "bullet_list", Attrs: Attrs{BlockID: Some("list")}, Children: []*Node{{
			Type: "list_item", Attrs: Attrs{BlockID: Some("item")}, Children: []*Node{
				{Type: "paragraph", Children: []*Node{commentedText("Gamma", "gamma", "nested")}},
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("delta")}, Children: []*Node{commentedText("Delta", "nested")}},
			},
		}}},
		{Type: "paragraph", Children: []*Node{commentedText("Epsilon", "epsilon")}},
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

func TestTextblocksForRangesAnswersEachRangeInItsOwnPlace(t *testing.T) {
	t.Parallel()
	paragraph := func(text *Node) *Node { return &Node{Type: "paragraph", Children: []*Node{text}} }
	item := func(text *Node) *Node { return &Node{Type: "list_item", Children: []*Node{paragraph(text)}} }
	tree := &Node{Type: "doc", Children: []*Node{
		paragraph(commentedText("Alpha", "alpha", "wide")),
		{Type: "bullet_list", Children: []*Node{
			item(commentedText("One", "items", "wide")),
			item(commentedText("Two", "items", "wide", "two")),
		}},
		paragraph(commentedText("Omega", "omega")),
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
		parsed, err := Parse(lineending.ToLF(string(markdown)))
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

func TestStampFreshBlockIDsAvoidsTreeIDsAndRepeatingGenerator(t *testing.T) {
	sequence := []string{"", "bad\x00id", "held-root", "held-nested", "fresh-1", "fresh-1", "held-root", "fresh-2"}
	index := 0
	SetBlockIDGenerator(func() string {
		id := sequence[index]
		index++
		return id
	})
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	first := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("held-root")}}
	second := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("held-root")}}
	tree := &Node{Type: "doc", Children: []*Node{
		first,
		{Type: "blockquote", Attrs: Attrs{BlockID: Some("held-nested")}, Children: []*Node{second}},
	}}

	StampFreshBlockIDs(tree)
	if got, want := blockIDs(tree), []string{"held-root", "held-nested", "held-root"}; !equalStrings(got, want) {
		t.Fatalf("StampFreshBlockIDs with no nodes mutated ids to %q, want %q", got, want)
	}

	StampFreshBlockIDs(tree, nil, first, nil, second)
	if got, want := blockIDs(tree), []string{"fresh-1", "held-nested", "fresh-2"}; !equalStrings(got, want) {
		t.Fatalf("block ids = %q, want %q", got, want)
	}
	if index != len(sequence) {
		t.Fatalf("consumed %d generated ids, want %d", index, len(sequence))
	}

	SetBlockIDGenerator(counterBlockIDs())
	orphan := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("old")}}
	StampFreshBlockIDs(nil, orphan)
	if got := orphan.ID(); got != "b-000001" {
		t.Fatalf("StampFreshBlockIDs(nil, orphan) gave %q, want %q", got, "b-000001")
	}
}

func TestStampMissingBlockIDsPreservesExistingIDsAndReservesTheWholeTree(t *testing.T) {
	sequence := []string{"", "bad\x00id", "held-before", "held-later", "shared", "held-parent", "fresh-1", "fresh-1", "fresh-2"}
	index := 0
	SetBlockIDGenerator(func() string {
		id := sequence[index]
		index++
		return id
	})
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("held-before")}},
		{Type: "blockquote", Attrs: Attrs{BlockID: Some("held-parent")}, Children: []*Node{
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("shared")}},
			{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "Missing"},
				{Type: "hardbreak"},
				{Type: "image"},
				{Type: "html"},
				{Type: "footnote_reference"},
			}},
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("bad\x00id")}},
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("held-later")}},
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("shared")}},
		}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("shared")}},
		{Type: "paragraph"},
	}}

	StampMissingBlockIDs(nil)
	StampMissingBlockIDs(tree)
	if index != 0 {
		t.Fatalf("stamping no nodes consumed %d generated ids, want 0", index)
	}

	StampMissingBlockIDs(tree, nil, tree.Children[1], nil)
	if got, want := blockIDs(tree), []string{
		"held-before", "held-parent", "shared", "fresh-1", "fresh-2", "held-later", "shared", "shared", "",
	}; !equalStrings(got, want) {
		t.Fatalf("block ids = %q, want %q", got, want)
	}
	for _, inline := range tree.Children[1].Children[1].Children {
		if id := inline.ID(); id != "" {
			t.Fatalf("inline node %s was stamped with %q, want empty", inline.Type, id)
		}
	}
	if index != len(sequence) {
		t.Fatalf("consumed %d generated ids, want %d", index, len(sequence))
	}
}
