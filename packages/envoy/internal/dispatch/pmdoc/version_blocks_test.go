package pmdoc

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

// The blocks a version's row stores cut from its text the same bytes the whole measure reads of
// each block (measureRecords): the row's block ends, encoded and decoded as the row keeps them,
// on documents whose multi-byte text, lists, tables, code and quotes come before and after the
// blocks a load cuts.
func TestAVersionsStoredBlocksCutTheBytesTheWholeMeasureReads(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"Ünïcödé — ✓ 😀 opens the document.\n\nAlpha paragraph.\n\nBravo 中文 paragraph.\n\nCharlie paragraph.\n",
		"# Title\n\n- one\n- two\n\n- three\n\nA paragraph between.\n\n1. first\n2. second\n\n> quoted\n>\n> > nested quote\n",
		"Lead 中文 text.\n\n| a | b |\n| - | - |\n| ü | 2 |\n\n```go\nfunc main() {}\n```\n\n- [ ] open task\n- [x] done task\n\n## Closing heading ✓\n",
		"Only one block of 😀.\n",
	} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		rendered, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("render %q: %v", markdown, err)
		}
		blocks, held := layout.VersionBlocks(rendered)
		if !held {
			t.Fatalf("the layout of %q records no blocks of its rendering", rendered)
		}
		stored, err := DecodeVersionBlocks(blocks.Encode())
		if err != nil {
			t.Fatalf("decode the blocks of %q: %v", rendered, err)
		}
		if stored.Blocks() != len(layout.ends) {
			t.Fatalf("the row of %q holds %d blocks, want %d", rendered, stored.Blocks(), len(layout.ends))
		}
		for ordinal := range stored.Blocks() {
			from, length := stored.Cut(ordinal)
			if cut, measured := rendered[from:from+length], rendered[layout.start(ordinal):layout.ends[ordinal]]; cut != measured {
				t.Errorf("block %d of %q: the row cuts %q, the whole measure reads %q", ordinal, rendered, cut, measured)
			}
		}
	}
}

// TestALoadAheadOfAVersionKeepsItsTotalsWhereAByteOrderMarkMoves holds a load ahead of a version
// (Layout.WithTotalsSince) to taking its totals from the version's where the change leaves a kept
// block whose text starts with U+FEFF first, or no longer first: they are the totals a whole
// measure of the load's rendering gives, and no block is read but the ones the change wrote or
// moved.
func TestALoadAheadOfAVersionKeepsItsTotalsWhereAByteOrderMarkMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		version, load *Node
		runs          []BlockRun
		read          []int
	}{{
		name:    "the block after a deleted first block becomes the first",
		version: document(paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")),
		load:    document(paragraph("\ufeffSecond."), paragraph("Third.")),
		runs:    []BlockRun{{Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
		read:    []int{0},
	}, {
		name:    "the first block stops being the first behind an inserted one",
		version: document(paragraph("\ufeffFirst."), paragraph("Second.")),
		load:    document(paragraph("New."), paragraph("\ufeffFirst."), paragraph("Second.")),
		runs:    []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
		read:    []int{0, 1},
	}} {
		version := renderingOf(t, row.version)
		blocks, held := version.layout.VersionBlocks(version.markdown)
		totals, counted := version.layout.DocumentTotals()
		if !held || !counted {
			t.Fatalf("%s: the version records its blocks %t and its totals %t", row.name, held, counted)
		}
		markdown, _, layout, err := RenderWithLayout(row.load)
		if err != nil {
			t.Fatalf("%s: render the load: %v", row.name, err)
		}
		read := map[int]bool{}
		got, cause := layout.WithTotalsSince(markdown, func(index int) (*Node, error) {
			read[index] = true
			return row.load.Children[index], nil
		}, blocks, totals, row.runs, func(ordinal int) (string, bool) {
			from, length := blocks.Cut(ordinal)
			return version.markdown[from : from+length], true
		})
		if cause != "" {
			t.Errorf("%s: the load declines with cause %q, want the version's totals carried", row.name, cause)
			continue
		}
		gotTotals, gotHeld := got.DocumentTotals()
		want, _ := renderingOf(t, row.load).layout.DocumentTotals()
		if !gotHeld || !reflect.DeepEqual(gotTotals, want) {
			t.Errorf("%s: the load holds totals %+v (%t), a whole measure gives %+v", row.name, gotTotals, gotHeld, want)
		}
		if reads := slices.Sorted(maps.Keys(read)); !slices.Equal(reads, row.read) {
			t.Errorf("%s: the load reads blocks %v, want %v", row.name, reads, row.read)
		}
	}
}
