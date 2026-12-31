package pmdoc

import "testing"

var parityArms = [...]string{"measured records", "carried totals"}

func parityRendering(t *testing.T, tree *Node, totals bool) (string, []BlockOffset, *Layout) {
	t.Helper()
	markdown, offsets, measured := measuredReadbackLayout(t, tree)
	if !totals {
		return markdown, offsets, measured
	}
	counts, held := measured.DocumentTotals()
	if !held {
		t.Fatal("a whole rendering has no complete document totals")
	}
	plain, _, unmeasured, err := RenderWithLayout(tree)
	if err != nil || plain != markdown {
		t.Fatalf("rendering without measurements differs: %v", err)
	}
	carried := unmeasured.WithDocumentTotals(counts)
	if !carried.HoldsDocumentTotals() {
		t.Fatal("the carried arm kept no totals")
	}
	return markdown, offsets, carried
}

func (c parityCase) runArms(t *testing.T, schemas [2]BlockSchema) (work [2]parityWork, installs int, failed [2]bool) {
	t.Helper()
	for arm := range work {
		failed[arm] = !t.Run(parityArms[arm], func(t *testing.T) {
			ran, installed := c.run(t, schemas, arm == 1)
			work[arm] = ran
			if arm == 0 {
				installs = installed
			}
			if c.work != nil && ran != *c.work {
				t.Fatalf("incremental work %+v, want %+v", ran, *c.work)
			}
		})
	}
	return
}
