package docs

import (
	"testing"
)

// A version's typed blocks carry their content's range in the markdown the read answers, as the
// parser read the block's fence lines (pmdoc.TypedBlockContents): a plan task's body between its
// opening line and its closing fence, a check nested in a callout at its own place, and a block no
// fence closes to its end. An opening line split over two lines opens no typed block, so the
// version lists none and nothing is cut from it.
func TestAVersionsTypedBlocksCarryTheRangeOfTheirContent(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		want         map[string]string
	}{
		{name: "a plan task", stored: ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n\nThen check it.\n:::\n",
			want: map[string]string{"a": "Do the change.\n\nThen check it."}},
		{name: "a check in a callout", stored: "::::callout{kind=\"note\"}\nBefore.\n\n:::check{#k1}\nIt holds.\n:::\n::::\n",
			want: map[string]string{"k1": "It holds."}},
		{name: "a task no fence closes", stored: "Intro.\n\n:::plan_task{#u}\nStill open.\n",
			want: map[string]string{"u": "Still open."}},
		{name: "an opening line over two lines", stored: ":::plan_task{#c\nsteps=\"implementer\"}\nRead the plan.\n:::\n",
			want: map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			markdown, blocks, err := VersionBlocks(tc.stored)
			if err != nil {
				t.Fatalf("VersionBlocks = %v", err)
			}
			got := map[string]string{}
			for _, block := range blocks {
				if _, asked := tc.want[block.ID]; !asked {
					continue
				}
				if block.ContentFrom == nil || block.ContentTo == nil {
					t.Fatalf("block %s carries no content range: %+v", block.ID, block)
				}
				got[block.ID] = markdown[*block.ContentFrom:*block.ContentTo]
			}
			for id, want := range tc.want {
				if got[id] != want {
					t.Errorf("block %s holds %q in %q, want %q", id, got[id], markdown, want)
				}
			}
			if len(tc.want) == 0 && len(blocks) != 0 {
				t.Errorf("the version lists %+v in %q, want no typed block", blocks, markdown)
			}
		})
	}
}
