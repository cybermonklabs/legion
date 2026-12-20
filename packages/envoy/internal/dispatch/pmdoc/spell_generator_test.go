package pmdoc

import (
	"bytes"
	"encoding/json"
	"testing"
)

// BaseBytesWithOffsets writes each seeded tree as the release before does: its bytes and block
// offsets are the golden's, which RenderWithBlockOffsets wrote at commit 3161ca6b
// (TestWriteBaseBytesGoldens).
func TestBaseBytesWithOffsetsIsTheReleaseBeforesRender(t *testing.T) {
	t.Parallel()
	for _, golden := range readSeededGoldens(t) {
		tree, err := FromJSON(golden.Tree)
		if err != nil {
			t.Fatalf("%s: %v", golden.Name, err)
		}
		markdown, offsets, err := BaseBytesWithOffsets(tree)
		if err != nil || markdown != golden.Markdown {
			t.Errorf("%s: BaseBytesWithOffsets() = %q, %v, want the release before's %q", golden.Name, markdown, err, golden.Markdown)
			continue
		}
		if got := seededJSON(t, offsets); !bytes.Equal(got, golden.Offsets) {
			t.Errorf("%s: BaseBytesWithOffsets() offsets %s, want the release before's %s", golden.Name, got, golden.Offsets)
		}
	}
}

// Each seeded tree is stored as Spell writes it. Both parses read Spell's bytes back as Spell's
// tree, and no block that read back on its own was read otherwise in its document. Spell of that
// tree loses nothing and writes the same bytes. Each node Spell writes in a lossy spelling is one
// that no faithful spelling of its ladder reads back. And in the room of the release before's bytes
// for the document, in the form a write the bound refuses is written again in (BaseForm), Spell
// fits, both parses read its bytes back as its tree, and each top-level block holding a node the
// bound took a step from is no longer than the release before's bytes for it.
func TestEachSeededTreeIsStoredAsItReadsBackWithinTheReleaseBeforesBytes(t *testing.T) {
	t.Parallel()
	for _, golden := range readSeededGoldens(t) {
		t.Run(golden.Name, func(t *testing.T) {
			t.Parallel()
			tree, err := FromJSON(golden.Tree)
			if err != nil {
				t.Fatal(err)
			}
			spelling, s, missed := spelledWith(t, tree, 0)
			stored, _ := seededStored(t, tree, spelling)
			t.Run("both parses read it back", func(t *testing.T) {
				requireReadsBack(t, stored, spelling.Tree)
				if len(missed) != 0 {
					t.Fatalf("Spell() read the top-level blocks %v back on their own but otherwise in %q", missed, stored)
				}
			})
			t.Run("spelled again it loses nothing", func(t *testing.T) {
				again, err := ValidateDocument(spelling.Tree, "test")
				if err != nil {
					t.Fatal(err)
				}
				respelled, err := Spell(again, 0)
				if err != nil {
					t.Fatal(err)
				}
				if len(respelled.Losses) != 0 {
					t.Fatalf("Spell(Spell().Tree) lost %v, want nothing", respelled.Losses)
				}
				if markdown, _ := seededStored(t, spelling.Tree, respelled); markdown != stored {
					t.Fatalf("Spell(Spell().Tree) writes %q, want Spell()'s %q", markdown, stored)
				}
			})
			t.Run("no listed spelling reads back", func(t *testing.T) {
				requireNoListedSpellingReadsBack(t, s)
			})
			t.Run("within the release before's bytes", func(t *testing.T) {
				requireWithinTheReleaseBeforesBytes(t, tree, golden)
			})
			t.Run("a spelling that took no fallback is the render", func(t *testing.T) {
				requireSpellingAsRendered(t, tree, len(golden.Markdown))
			})
		})
	}
}

// seededStored is the markdown a write stores tree as, and its block offsets: spelling's rendering,
// or Render's where Spell rendered nothing.
func seededStored(t *testing.T, tree *Node, spelling DocumentSpelling) (string, []BlockOffset) {
	t.Helper()
	if spelling.Rendered {
		return spelling.Markdown, spelling.Offsets
	}
	markdown, offsets, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown, offsets
}

// requireWithinTheReleaseBeforesBytes holds tree spelled in BaseForm within the release before's
// bytes for it: the spelling fits, both parses read it back as its tree, each top-level block
// holding a node the bound took a step from is no longer than golden's span for that block, and R4
// holds near the bound too: no node lossy for its own reading has a listed spelling that reads back
// (requireNoListedSpellingReadsBack), and the bound needed the earliest node it took
// (requireTheBoundNeededItsEarliestNode).
func requireWithinTheReleaseBeforesBytes(t *testing.T, tree *Node, golden seededGolden) {
	t.Helper()
	room := len(golden.Markdown)
	spelling, s, missed := spelledWith(t, BaseForm.Tree(tree), room)
	if len(missed) != 0 {
		t.Fatalf("Spell() within %d bytes read the top-level blocks %v back on their own but otherwise", room, missed)
	}
	requireNoListedSpellingReadsBack(t, s)
	_, unbound, _ := spelledWith(t, BaseForm.Tree(tree), 0)
	requireTheBoundNeededItsEarliestNode(t, s, unbound, room)
	markdown, offsets := seededStored(t, BaseForm.Tree(tree), spelling)
	if !spelling.Fits || len(markdown) > room {
		t.Errorf("Spell() within %d bytes writes %d, fits %v, want it within them", room, len(markdown), spelling.Fits)
	}
	var base []BlockOffset
	if err := json.Unmarshal(golden.Offsets, &base); err != nil {
		t.Fatal(err)
	}
	measured := map[string]bool{}
	for _, loss := range spelling.Losses {
		if loss.Cause != CauseBound {
			continue
		}
		block := seededTopLevelBlock(tree, loss.BlockID)
		if block == "" {
			t.Errorf("Spell() lost %v in a block the tree does not hold", loss)
			continue
		}
		if measured[block] {
			continue
		}
		measured[block] = true
		if spelled, before := seededSpan(offsets, block), seededSpan(base, block); spelled > before {
			t.Errorf("Spell() within %d bytes writes the block %s, which holds %v, in %d bytes, past the release before's %d: %q", room, block, loss, spelled, before, markdown)
		}
	}
	requireReadsBack(t, markdown, spelling.Tree)
}

// seededTopLevelBlock is the id of tree's top-level block that is the block id names or holds it,
// or "" where none does.
func seededTopLevelBlock(tree *Node, id string) string {
	if id == "" {
		return ""
	}
	for _, block := range tree.Children {
		held := false
		Walk(block, func(node *Node) bool {
			held = node.ID() == id
			return !held
		})
		if held {
			return block.ID()
		}
	}
	return ""
}

// seededSpan is the bytes offsets give the block id names, 0 for a block they do not hold.
func seededSpan(offsets []BlockOffset, id string) int {
	for _, offset := range offsets {
		if offset.ID == id {
			return offset.To - offset.From
		}
	}
	return 0
}
