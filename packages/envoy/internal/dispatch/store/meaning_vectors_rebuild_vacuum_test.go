package store

import (
	"context"
	"testing"
)

func TestMeaningVectorRebuildRetriesFailedVacuumWithoutReindex(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var before uint32
	if err := db.Pool.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := meaningVectorDeletions(ctx, conn.Conn(), "LABL")
	if err != nil {
		db.closeAndDrop(ctx, conn)
		t.Fatal(err)
	}
	if err := completeMeaningVectorBuild(ctx, conn.Conn(), "LABL", snapshot, true); err != nil {
		db.closeAndDrop(ctx, conn)
		t.Fatal(err)
	}
	if err := db.vacuumMeaningVectorPartition(ctx, conn.Conn(), "LABL", `"public"."missing_partition_control"`); err == nil {
		db.closeAndDrop(ctx, conn)
		t.Fatal("control: vacuum on a missing relation succeeded")
	}
	db.closeAndDrop(ctx, conn)
	var pending bool
	if err := db.Pool.QueryRow(ctx, `select vacuum_pending from meaning_vectors_index_maintenance where project_key='LABL'`).Scan(&pending); err != nil || !pending {
		t.Fatalf("failed vacuum pending=%t error=%v", pending, err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var after uint32
	if err := db.Pool.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select vacuum_pending from meaning_vectors_index_maintenance where project_key='LABL'`).Scan(&pending); err != nil || pending || after != before {
		t.Fatalf("after retry pending=%t oid=%d before=%d error=%v", pending, after, before, err)
	}
}
