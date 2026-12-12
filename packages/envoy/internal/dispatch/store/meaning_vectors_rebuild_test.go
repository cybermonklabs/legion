package store

import (
	"context"
	"testing"
)

func TestMeaningVectorRebuildBudgetIsPerPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create extension if not exists pgstattuple`)
	exec(`insert into projects (key,name,default_assignee) values ('OTHR','Other','alice@example.test')`)
	exec(`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,written_at,model,embedding)
		select p,'issue',p || '-' || n,p || '-' || n,'user',now(),'test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from unnest(array['LABL','OTHR']) p cross join generate_series(1,20) n`)
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	indexOID := func(name string) uint32 {
		t.Helper()
		var oid uint32
		if err := db.Pool.QueryRow(ctx, `select $1::regclass::oid`, name).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid
	}
	lablBefore, otherBefore := indexOID("meaning_vectors_p_labl_hnsw"), indexOID("meaning_vectors_p_othr_hnsw")
	exec(`delete from meaning_vectors where project_key='LABL' and id in ('LABL-1','LABL-2')`)
	exec(`delete from meaning_vectors where project_key='OTHR' and id='OTHR-1'`)
	var dead int64
	if err := db.Pool.QueryRow(ctx, `select dead_tuple_count from pgstattuple('meaning_vectors_p_labl')`).Scan(&dead); err != nil || dead != 2 {
		t.Fatalf("control before rebuild: dead tuples=%d error=%v; want 2", dead, err)
	}
	var lablDeletes, otherDeletes int
	if err := db.Pool.QueryRow(ctx, `select count(*) filter (where project_key='LABL'), count(*) filter (where project_key='OTHR') from meaning_vectors_deletions`).Scan(&lablDeletes, &otherDeletes); err != nil {
		t.Fatal(err)
	}
	if lablDeletes != 2 || otherDeletes != 1 {
		t.Fatalf("delete counts LABL=%d OTHR=%d", lablDeletes, otherDeletes)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if got := indexOID("meaning_vectors_p_labl_hnsw"); got == lablBefore {
		t.Fatalf("at-budget LABL index was not rebuilt (oid %d)", got)
	}
	if got := indexOID("meaning_vectors_p_othr_hnsw"); got != otherBefore {
		t.Fatalf("under-budget OTHR index was rebuilt: %d -> %d", otherBefore, got)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) filter (where project_key='LABL'), count(*) filter (where project_key='OTHR') from meaning_vectors_deletions`).Scan(&lablDeletes, &otherDeletes); err != nil {
		t.Fatal(err)
	}
	if lablDeletes != 0 || otherDeletes != 1 {
		t.Fatalf("after rebuild LABL=%d OTHR=%d, want 0 and 1", lablDeletes, otherDeletes)
	}
	if err := db.Pool.QueryRow(ctx, `select dead_tuple_count from pgstattuple('meaning_vectors_p_labl')`).Scan(&dead); err != nil || dead != 0 {
		t.Fatalf("after rebuild vacuum: dead tuples=%d error=%v; want 0", dead, err)
	}
	var option bool
	if err := db.Pool.QueryRow(ctx, `select 'vacuum_index_cleanup=off'=any(reloptions) from pg_class where oid='meaning_vectors_p_labl'::regclass`).Scan(&option); err != nil || !option {
		t.Fatalf("partition vacuum option=%t error=%v", option, err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := meaningVectorDeletions(ctx, conn.Conn(), "OTHR")
	if err != nil {
		t.Fatal(err)
	}
	if err := beginMeaningVectorRebuild(ctx, conn.Conn(), "OTHR", before, otherBefore); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently meaning_vectors_p_othr_hnsw_ccnew1 on meaning_vectors_p_othr (author_kind)`); err == nil {
		t.Fatal("control: duplicate authors did not leave an invalid reindex-named index")
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var leftover bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_othr_hnsw_ccnew1') is not null`).Scan(&leftover); err != nil || leftover {
		t.Fatalf("invalid reindex leftover exists=%t error=%v", leftover, err)
	}
	var inProgress bool
	if err := db.Pool.QueryRow(ctx, `select rebuild_in_progress from meaning_vectors_index_maintenance where project_key='OTHR'`).Scan(&inProgress); err != nil || inProgress {
		t.Fatalf("interrupted rebuild still recorded=%t error=%v", inProgress, err)
	}
	if got := indexOID("meaning_vectors_p_othr_hnsw"); got != otherBefore {
		t.Fatalf("under-budget interrupted index rebuilt: %d -> %d", otherBefore, got)
	}
	exec(`alter table meaning_vectors disable trigger meaning_vectors_count_delete`)
	exec(`delete from meaning_vectors where project_key='OTHR' and id='OTHR-2'`)
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if got := indexOID("meaning_vectors_p_othr_hnsw"); got != otherBefore {
		t.Fatalf("control: uncounted deletion rebuilt index %d -> %d", otherBefore, got)
	}
}
