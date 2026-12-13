package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A delete op's stored text must read back as its tree.
// The blocks of a typed block in a tight list item are written on consecutive
// lines, which merges pairs:
// a paragraph after a quote the quote's lazy line takes, a list that
// interrupts no paragraph read as its text, an empty item's marker read as a setext underline, a
// quote after a quote the one marker opens, and a table after a list read as the paragraph the
// list ends in. One blank line keeps each apart (itemBlocks), and the item then reads back
// spread, which the edit's tree takes before the stored text is judged.
// The item's own blocks are written the same way, so the last pair merges there too.
//
// Each row deletes the fenced code block between the pair and reads the version the settlement
// stored, so what is checked is the tree a person's next read gets back.
func TestDeletingABlockOfATypedBlockInATightItemKeepsTheBlocksApart(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}"
	const table = "  | h | i |\n  | --- | --- |\n  | c | d |\n"
	for _, test := range []struct {
		name, markdown, stored string
		blocks                 int
		// inItem marks a document whose deleted block is the item's own, held by no typed block.
		inItem bool
	}{
		{
			name:     "a paragraph after a quote",
			markdown: "- a\n  " + callout + "\n  > q\n  ```\n  x\n  ```\n  r\n  :::\n- b\n",
			stored:   "- a\n\n  " + callout + "\n  > q\n\n  r\n  :::\n- b\n",
			blocks:   2,
		},
		{
			name:     "an ordered list that interrupts no paragraph",
			markdown: "- a\n  " + callout + "\n  q\n  ```\n  x\n  ```\n  2. r\n  :::\n- b\n",
			stored:   "- a\n\n  " + callout + "\n  q\n\n  2. r\n  :::\n- b\n",
			blocks:   2,
		},
		{
			name:     "a list whose first item is empty",
			markdown: "- a\n  " + callout + "\n  q\n  ```\n  x\n  ```\n  -\n  :::\n- b\n",
			stored:   "- a\n\n  " + callout + "\n  q\n\n  - \n  :::\n- b\n",
			blocks:   2,
		},
		{
			name:     "a quote after a quote",
			markdown: "- a\n  " + callout + "\n  > q\n  ```\n  x\n  ```\n  > r\n  :::\n- b\n",
			stored:   "- a\n\n  " + callout + "\n  > q\n\n  > r\n  :::\n- b\n",
			blocks:   2,
		},
		{
			name:     "a table after a list",
			markdown: "- a\n  " + callout + "\n  - q\n  ```\n  x\n  ```\n" + table + "  :::\n- b\n",
			stored:   "- a\n\n  " + callout + "\n  - q\n\n" + table + "  :::\n- b\n",
			blocks:   2,
		},
		{
			name:     "a table after a list among the item's own blocks",
			markdown: "- a\n  - q\n  ```\n  x\n  ```\n" + table + "- b\n",
			stored:   "- a\n\n  - q\n\n" + table + "- b\n",
			blocks:   3,
			inItem:   true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, test.markdown)
			settleCurrentGeneration(t, service, artifactID)

			code := blockIDOfType(t, liveTree(t, service, artifactID), "code_block")
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: code}},
				model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("delete the code block: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			markdown := latestVersionMarkdown(t, service, artifactID)
			got, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("parse the stored version %q: %v", markdown, err)
			}
			want, err := pmdoc.Parse(test.stored)
			if err != nil {
				t.Fatalf("parse the expected version %q: %v", test.stored, err)
			}
			if !got.Equal(want) {
				t.Fatalf("the stored version %q reads back differently from expected %q", markdown, test.stored)
			}
			// The blocks the delete left are the blocks the stored version reads back as.
			back := liveTree(t, service, artifactID)
			holder := back.Children[0].Children[0]
			if !test.inItem {
				holder = holder.Children[1]
			}
			if held := len(holder.Children); held != test.blocks {
				t.Fatalf("the delete's holder reads back holding %d blocks, want %d", held, test.blocks)
			}
			if verdict, err := pmdoc.RefuseMisreadStored(nil, "", back, markdown); err != nil || verdict.Refusal != nil {
				t.Fatalf("the stored text %q reads back otherwise than the room: %v, %v", markdown, verdict.Refusal, err)
			}
			// Control: without the blank line between the pair, the two blocks merge and fail the
			// tree and block-count checks.
			cut := strings.LastIndex(test.stored, "\n\n  ")
			mergedText := test.stored[:cut] + "\n  " + test.stored[cut+len("\n\n  "):]
			merged, err := pmdoc.Parse(mergedText)
			if err != nil {
				t.Fatalf("parse the merged control %q: %v", mergedText, err)
			}
			mergedHolder := merged.Children[0].Children[0]
			if !test.inItem {
				mergedHolder = mergedHolder.Children[1]
			}
			if merged.Equal(want) || len(mergedHolder.Children) >= test.blocks {
				t.Fatalf("control %q did not merge the pair (equal=%t, blocks=%d/%d)", mergedText, merged.Equal(want), len(mergedHolder.Children), test.blocks)
			}
		})
	}
}

// blockIDOfType is the block id of the first block of kind in tree.
func blockIDOfType(t *testing.T, tree *pmdoc.Node, kind string) string {
	t.Helper()
	var found string
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if found != "" {
			return
		}
		if node.Type == kind {
			found = node.ID()
			return
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(tree)
	if found == "" {
		t.Fatalf("no %s block with an id in the document", kind)
	}
	return found
}
