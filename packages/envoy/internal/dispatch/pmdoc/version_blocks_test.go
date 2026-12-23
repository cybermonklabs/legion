package pmdoc

import "testing"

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
