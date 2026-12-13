package docs

import (
	"errors"
	"strings"
	"testing"
)

// A version's typed blocks carry their content's range in the markdown the read answers, as the
// syntax reader read the block's fence lines (pmdoc.TypedBlockContents): a plan task's body
// between its opening line and its closing fence, and a check nested in a callout at its own
// place. The document reader keeps its schema refusals: a top-level task no fence closes and an
// opening line split over two lines are outside the Proof schema, so no version range is
// answered.
func TestAVersionsTypedBlocksCarryTheRangeOfTheirContent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stored string
		want         map[string]string
		refused      string
	}{
		{name: "a plan task", stored: ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n\nThen check it.\n:::\n",
			want: map[string]string{"a": "Do the change.\n\nThen check it."}},
		{name: "a check in a callout", stored: "::::callout{kind=\"note\"}\nBefore.\n\n:::check{#k1}\nIt holds.\n:::\n::::\n",
			want: map[string]string{"k1": "It holds."}},
		{name: "a task no fence closes", stored: "Intro.\n\n:::plan_task{#u}\nStill open.\n",
			refused: `typed block "plan_task" is unclosed at document level`},
		{name: "an opening line over two lines", stored: ":::plan_task{#c\nsteps=\"implementer\"}\nRead the plan.\n:::\n",
			refused: "typed block directives use :::name{...}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			markdown, blocks, err := VersionBlocks(tc.stored)
			if tc.refused != "" {
				if !errors.Is(err, ErrDocOutsideSchema) || !strings.Contains(err.Error(), tc.refused) || blocks != nil {
					t.Fatalf("VersionBlocks = %+v, %v; want an outside-schema refusal naming %q", blocks, err, tc.refused)
				}
				return
			}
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
		})
	}
}
