package pmdoc

import (
	"fmt"
	"slices"
	"testing"
)

func TestTouchedReadbackDeclinesUncontainedVerbatimChanges(t *testing.T) {
	t.Parallel()
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	for _, row := range []struct {
		name   string
		before *Node
		after  *Node
	}{
		{
			name:   "multiline HTML changes a following block",
			before: &Node{Type: "doc", Children: []*Node{paragraph("before"), paragraph("after")}},
			after:  &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{html("<div>\nopened")}}, paragraph("after")}},
		},
		{
			name:   "code language opens another fence",
			before: &Node{Type: "doc", Children: []*Node{paragraph("before"), paragraph("after")}},
			after:  &Node{Type: "doc", Children: []*Node{{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("go\n```\n<div>")}}, Children: []*Node{{Type: "text", Text: "body"}}}, paragraph("after")}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, layout := measuredReadbackLayout(t, row.before)
			if layout.WriteReadsBackFromBlocks(WholeDocument(row.before), WholeDocument(row.after), []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}) {
				t.Fatal("uncontained raw writer accepted without the whole verdict")
			}
			compareBlockReadback(t, row.before, row.after, []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}})
		})
	}
}

func TestTouchedReadbackRequiresStoredParserSuccess(t *testing.T) {
	t.Parallel()
	before := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "[**x**]: /u"}}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "harmless "}, {Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<span>")}}}, {Type: "text", Text: " after"}}},
		paragraph("last"),
	}}
	after := replaceBlocks(before, map[int]*Node{2: paragraph("changed last")})
	compareBlockReadback(t, before, after, changedRuns(3, []int{2}))
}

func TestTouchedReadbackAcceptsOrdinaryParagraphWithoutWholeRead(t *testing.T) {
	t.Parallel()
	before := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two"), paragraph("three")}}
	_, _, layout := measuredReadbackLayout(t, before)
	after := replaceBlocks(before, map[int]*Node{1: paragraph("changed")})
	if !layout.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), changedRuns(3, []int{1})) {
		t.Fatal("an ordinary paragraph needs a whole read-back")
	}
}

func TestTouchedReadbackLeavesUnalignedKeptBlocksToTheWholeCheck(t *testing.T) {
	t.Parallel()
	before := &Node{Type: "doc", Children: []*Node{paragraph(""), paragraph("\n")}}
	after := documentAdding(before, paragraph("new"))
	runs := []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}}
	want := RefuseMisreadWrite(before, after)
	if want == nil {
		t.Fatal("the fixture needs the whole check's refusal of the kept newline paragraph")
	}
	_, _, now := measuredReadbackLayout(t, after)
	_, _, measured := measuredReadbackLayout(t, before)
	_, _, carried := partialReadbackLayout(t, before)
	for _, row := range []struct {
		name string
		from *Layout
	}{
		{"measured records", measured},
		{"carried totals", carried},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.from.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs) {
				t.Error("kept blocks of unproved alignment were accepted from block records")
			}
			if row.from.WriteReadsBackWithLayout(now, WholeDocument(before), WholeDocument(after), runs) {
				t.Error("the candidate's blocks hid kept blocks of unproved alignment")
			}
			if got := row.from.RefuseMisreadWrite(WholeDocument(before), WholeDocument(after), runs); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("block write %v, whole write %v", got, want)
			}
		})
	}
}

func TestTouchedReadbackAcceptsKeptEmptyParagraphWithoutWholeRead(t *testing.T) {
	t.Parallel()
	for _, before := range []*Node{
		{Type: "doc", Children: []*Node{paragraph("")}},
		{Type: "doc", Children: []*Node{paragraph(""), paragraph("kept")}},
	} {
		after := documentAdding(before, paragraph("new"))
		runs := []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}}
		if err := RefuseMisreadWrite(before, after); err != nil {
			t.Fatalf("%d kept blocks: the fixture needs a write the whole check accepts: %v", len(before.Children), err)
		}
		_, _, measured := measuredReadbackLayout(t, before)
		_, _, carried := partialReadbackLayout(t, before)
		for _, row := range []struct {
			name string
			from *Layout
		}{
			{"measured records", measured},
			{"carried totals", carried},
		} {
			if !row.from.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs) {
				t.Errorf("%d kept blocks, %s: a kept idless empty paragraph needs a whole read-back", len(before.Children), row.name)
			}
		}
	}
}

func TestTouchedStoredReadbackExcusesAnUnchangedStaleSpread(t *testing.T) {
	t.Parallel()
	before, err := Parse("- one\n- two\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	item := before.Children[0].Children[1]
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Spread = Some(true)
	item.Attrs.Core = core
	previous, _, from := measuredReadbackLayout(t, before)
	after := &Node{Type: "doc", Children: append(slices.Clone(before.Children), paragraph("new"))}
	markdown, _, now := measuredReadbackLayout(t, after)
	whole, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || whole.Refusal != nil || len(whole.Excused) == 0 {
		t.Fatalf("fixture needs an excused old difference: %+v, %v", whole, err)
	}
	got, cause := now.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(after))
	if cause != "" || got.Refusal != nil || !slices.Equal(got.Excused, whole.Excused) {
		t.Fatalf("stored block verdict %+v cause=%q, whole %+v", got, cause, whole)
	}
	changed := cloneNode(after)
	changed.Children[0].Children[1].Attrs.BlockID = Some("new-item")
	_, _, fresh := measuredReadbackLayout(t, changed)
	if _, cause := fresh.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(changed)); cause == "" {
		t.Fatal("a stale difference with a new identity was excused")
	}
}

func TestReadbackFingerprintAlignmentMatchesWholePairing(t *testing.T) {
	t.Parallel()
	palette := []*Node{paragraph("a"), paragraph("b"), paragraph("a"), bulletList(false, listItem(false, paragraph("x")))}
	for trial := range 96 {
		var written, back []*Node
		for index := range 1 + trial%11 {
			written = append(written, palette[(trial+index)%len(palette)])
			for range (trial + index) % 4 {
				back = append(back, palette[(trial+index*3)%len(palette)])
			}
		}
		wh, rh := make([]storedFingerprint, len(written)), make([]storedFingerprint, len(back))
		for index, node := range written {
			wh[index] = fingerprint(node, true)
		}
		for index, node := range back {
			rh[index] = fingerprint(node, false)
		}
		for _, aside := range []bool{false, true} {
			ignore := skip{}
			if aside {
				ignore = spreadAside
			}
			pairs, bad := alignChildren("doc", written, back, ignore)
			gotPairs, gotBad := fingerprintAlignment(wh, rh, aside)
			var indexes []int
			for index := range bad {
				indexes = append(indexes, index)
			}
			slices.Sort(indexes)
			if !slices.Equal(pairs, gotPairs) || !slices.Equal(indexes, gotBad) {
				t.Fatalf("trial %d aside=%v: %s", trial, aside, fmt.Sprint(pairs, indexes, " != ", gotPairs, gotBad))
			}
		}
	}
}
