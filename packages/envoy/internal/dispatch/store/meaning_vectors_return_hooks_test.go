//go:build testhooks

package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheComparisonIsStillOwedAfterASwitch(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "to private", true: "to private and back"}[back], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
			p := seedPartitionedProject(t, db, "MVOWED", 6)
			p.attach(t)
			p.hide(t)
			p.record(t, "public", 2, "cancelled")
			p.takeSlice(t, 2)
			p.takeSlice(t, 2)
			execFixture(t, ctx, db, "delete a source whose vector stands in the detached partition", `delete from embeddings where kind = 'issue'
				and id = (select min(id) from public.`+p.partition+`)`)
			for p.takeSlice(t, 2) && !p.attached(t) {
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
			p.settled(t, "attached with its graph, and not compared with the sources", false)
			home := "meaning_vectors_default"
			p.record(t, "private", 3, "committed")
			if back {
				home = p.partition
				p.step(t)
				p.record(t, "public", 4, "cancelled")
			}
			p.runPass(t, 2)
			p.holdsKey(t, "after the pass", back)
			p.settled(t, "after the pass", true)
			p.repair(t)
			if left := p.rowsIn(t, home); left != 5 {
				t.Errorf("after the repairs %s holds %d vectors, want the 5 that have a source", home, left)
			}
		})
	}
}
