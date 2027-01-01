package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMeaningVectorSweepRemovesAnOldRepairsHiddenCopyAheadOfItsCursor(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "keep one copy of an owner hidden by an old repair", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, repairedDocument)
	execFixture(t, ctx, db, "leave the old repair's copy", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ('LABL', 'document_block', $1 || '#b01', $1, 'user', 'first', array_fill(0.01::real, array[1536])::halfvec(1536))`, repairedDocument)
	if n := copiesOf(t, db, repairedDocument, "first"); n != 1 {
		t.Fatalf("the old repair left %d copies, want 1", n)
	}
	deleted, done, err := SweepStaleMeaningVectorCopies(ctx, db.Pool)
	if err != nil || !done || deleted != 1 || copiesOf(t, db, repairedDocument, "first") != 0 {
		t.Errorf("the sweep deleted %d copies, done %t, error %v; want the hidden copy removed", deleted, done, err)
	}
}
