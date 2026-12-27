package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

// TestUpdateDocumentBlocksPairsAMinutesValueByItsPlaceInTheDocument holds the block write to the
// whole-document write's judgement of a `minutes` value: a block is paired with the held block of
// its id at its place in the whole document the write stores, not at its place among the blocks
// the write writes. Two plan tasks share one id, as a browser's paste leaves them until a
// settlement stamps them, and the edit changes the second; two rows with unique ids are the
// controls. Each seed is written as a build before size was creatable stored it, since this
// build refuses to set a size outside the bound.
//
//nolint:paralleltest // CreateStagedForTest and UseManifestForTest change what the whole package creates.
func TestUpdateDocumentBlocksPairsAMinutesValueByItsPlaceInTheDocument(t *testing.T) {
	plan := func(id, size, body string) string {
		return ":::plan_task{#" + id + ` size="` + size + `"}` + "\n" + body + ".\n:::\n\n"
	}
	rows := []struct {
		name           string
		repeat, refuse bool
		seed, wanted   string
	}{
		{"unique ids, an out-of-bound size kept", false, false, plan("a", "30m", "A") + plan("b", "0m", "B"), plan("a", "30", "A") + plan("b", "0", "B2")},
		{"unique ids, a size changed to one out of bound", false, true, plan("a", "0m", "A") + plan("b", "30m", "B"), plan("a", "0", "A") + plan("b", "0", "B2")},
		{"a repeated id, its second copy set to the size its first holds, out of bound", true, true, plan("dup", "0m", "A") + plan("b", "30m", "B"), plan("dup", "0", "A") + plan("b", "0", "B2")},
		{"a repeated id, its second copy keeping its out-of-bound size", true, false, plan("dup", "30m", "A") + plan("b", "0m", "B"), plan("dup", "30", "A") + plan("b", "0", "B2")},
	}
	runs := []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}}
	for _, row := range rows {
		seed, err := Parse(row.seed)
		if err != nil {
			t.Fatalf("%s: the seed: %v", row.name, err)
		}
		if row.repeat {
			seed.Children[1].SetID(seed.Children[0].ID())
		}
		var docs [2]*crdt.Doc
		var frags [2]*crdt.YXmlFragment
		restoreManifest, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
		if err != nil {
			t.Fatal(err)
		}
		for i := range docs {
			docs[i] = crdt.New()
			frags[i] = docs[i].GetXmlFragment("prosemirror")
			if err := updateDocument(docs[i], frags[i], seed); err != nil {
				restoreManifest()
				t.Fatalf("%s: writing the seed: %v", row.name, err)
			}
		}
		restoreManifest()
		held, err := Read(frags[0])
		if err != nil || len(held.Children) != 2 {
			t.Fatalf("%s: reading the seed: %v", row.name, err)
		}
		if row.repeat && held.Children[0].ID() != held.Children[1].ID() {
			t.Fatalf("%s: the seed holds ids %q and %q, not one id twice", row.name, held.Children[0].ID(), held.Children[1].ID())
		}
		restore := CreateStagedForTest()
		wanted, err := Parse(row.wanted)
		if err != nil {
			restore()
			t.Fatalf("%s: the edit: %v", row.name, err)
		}
		if row.repeat {
			wanted.Children[1].SetID(wanted.Children[0].ID())
		}
		want, err := ValidateDocument(wanted, "the edit")
		if err != nil {
			restore()
			t.Fatalf("%s: validating the edit: %v", row.name, err)
		}
		whole := docs[0].TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, frags[0], want, held) })
		blocks := docs[1].TransactE(func(txn *crdt.Transaction) error { return UpdateDocumentBlocks(txn, frags[1], want.Sparse(), runs) })
		restore()
		if (whole != nil) != row.refuse {
			t.Errorf("%s: UpdateDocument answers %v; want a refusal: %v", row.name, whole, row.refuse)
		}
		if (blocks != nil) != row.refuse {
			t.Errorf("%s: UpdateDocumentBlocks answers %v; want a refusal: %v (UpdateDocument answers %v)", row.name, blocks, row.refuse, whole)
		}
	}
}
