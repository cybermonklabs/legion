package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestSplitMeaningRepairCompositionMeasurement(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	const owner = "88888888-8888-4888-8888-888888888888"
	execFixture(t, ctx, db, "seed an unattached project and its document", `insert into projects (key, name, default_assignee) values ('MSPL', 'Measured', 'alice');
		insert into artifacts (id, project_key, slug, name, kind, created_by) values ('`+owner+`', 'MSPL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`)
	execFixture(t, ctx, db, "seed 5,000 partition vectors including a 1,000-window owner", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#b' || lpad(n::text, 5, '0'), 'window ' || n, 'h' || n, 'h' || n,
			(select array_agg(sin((n * 1536 + d)::double precision) order by d) from generate_series(1,1536) d)::vector, 'first', now()
		from generate_series(1,1000) n`, owner)
	execFixture(t, ctx, db, "seed the partition's other 4,000 vectors", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'MSPL', 'document_block', '77777777-7777-4777-8777-777777777777#b' || n, '77777777-7777-4777-8777-777777777777', 'user', 'first',
			(select array_agg(sin((n * 1536 + d)::double precision) order by d) from generate_series(1,1536) d)::halfvec(1536)
		from generate_series(1001,5000) n`)
	execFixture(t, ctx, db, "forget earlier repairs", `delete from meaning_vectors_owner_repairs`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	measure := func(label string) {
		t.Helper()
		start := time.Now()
		n, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch)
		t.Logf("COMPOSITION %s repaired=%d seconds=%.6f error=%v", label, n, time.Since(start).Seconds(), err)
		if err != nil || copiesOf(t, db, owner, "first") != 1000 {
			t.Fatalf("%s: repair error %v, copies %d", label, err, copiesOf(t, db, owner, "first"))
		}
	}
	measure("right copies after partition attach")
	readyMeaningFill(t, ctx, db)
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []int{5, 300, 1000} {
		execFixture(t, ctx, db, "remove copies with all five graphs built", `delete from meaning_vectors where kind = 'document_block' and id in
			(select id from meaning_vectors where owner_id = $1 order by id limit $2)`, owner, missing)
		execFixture(t, ctx, db, "queue only the measured owner", `delete from meaning_vectors_owner_repairs`)
		execFixture(t, ctx, db, "queue missing copies", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('document_block', $1)`, owner)
		measure(fmt.Sprintf("%d missing copies beside built graphs", missing))
	}
}
