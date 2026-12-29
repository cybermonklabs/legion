package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

var ownerMeasureBatchHolds []time.Duration

func TestOwnerRepairMeasurementThrowaway(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	const (
		background = "77777777-7777-4777-8777-777777777777"
		owner      = "88888888-8888-4888-8888-888888888888"
	)
	for _, document := range []string{background, owner} {
		execFixture(t, ctx, db, "seed a measurement document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::text::uuid, 'LABL', $1, 'Measurement', 'doc', '{"kind":"user","id":"alice"}')`, document)
	}
	execFixture(t, ctx, db, "seed 5,000 distinct vectors", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', case when n <= 4000 then $1 else $2 end || '#b' || lpad(n::text, 5, '0'), 'window ' || n, 'h' || n, 'h' || n,
		       (select array_agg(sin((n * 1536 + d)::double precision) order by d) from generate_series(1,1536) d)::vector, 'first', now()
		from generate_series(1,5000) n`, background, owner)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "allow the partition's graph build", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'measurement'`)
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range MeaningGraphKinds {
		var definition string
		if err := db.Pool.QueryRow(ctx, `select pg_get_indexdef($1::regclass)`, MeaningGraphName("meaning_vectors_p_labl", kind.Key)).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		t.Log(definition)
	}
	t.Logf("graphs built %v; partition vectors %d", built, repairCount(t, db, `select count(*) from meaning_vectors_p_labl`))
	withoutTriggers(t, ctx, db, fmt.Sprintf(`update embeddings set model = 'second' where kind = 'document_block' and split_part(id, '#', 1) = '%s'`, owner))
	execFixture(t, ctx, db, "queue only the measured owner", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "queue its 1,000-window repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('document_block', $1)`, owner)
	ownerMeasureBatchHolds = nil
	passes, repaired := 0, 0
	started := time.Now()
	for repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) != 0 {
		passes++
		if passes > 30 {
			t.Fatal("the repair did not end in 30 passes")
		}
		n, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch)
		if err != nil {
			t.Fatal(err)
		}
		repaired += n
	}
	elapsed := time.Since(started)
	var longest time.Duration
	for _, hold := range ownerMeasureBatchHolds {
		longest = max(longest, hold)
	}
	if n := copiesOf(t, db, owner, "second"); n != 1000 || repaired != 1 || len(ownerMeasureBatchHolds) == 0 {
		t.Fatalf("repaired copies %d, owners %d, measured batches %d", n, repaired, len(ownerMeasureBatchHolds))
	}
	t.Logf("MEASUREMENT ended=true partition_vectors=5000 owner_windows=1000 passes=%d seconds=%.6f batches=%d max_key_hold_upper_bound_seconds=%.6f", passes, elapsed.Seconds(), len(ownerMeasureBatchHolds), longest.Seconds())
}
