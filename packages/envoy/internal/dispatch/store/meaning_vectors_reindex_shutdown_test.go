package store

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorReindexOutlivesShutdownAndSuccessorFinishes(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,written_at,model,embedding)
		select 'LABL','issue','LABL-' || n,'LABL-' || n,'user',now(),'test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from generate_series(1,20) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors where project_key='LABL' and id in ('LABL-1','LABL-2')`); err != nil {
		t.Fatal(err)
	}
	var oldOID uint32
	if err := db.Pool.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid`).Scan(&oldOID); err != nil {
		t.Fatal(err)
	}
	control, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Release()
	if _, err := control.Exec(ctx, `select pg_advisory_lock(672253562)`); err != nil {
		t.Fatal(err)
	}
	defer control.Exec(context.Background(), `select pg_advisory_unlock(672253562)`)
	if _, err := db.Pool.Exec(ctx, `create function test_pause_vector_reindex() returns event_trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(672253562); end $$;
		create event trigger test_pause_vector_reindex on ddl_command_start when tag in ('REINDEX') execute function test_pause_vector_reindex()`); err != nil {
		t.Fatal(err)
	}
	stopping, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := db.BuildMeaningVectorIndexes(stopping); done <- err }()
	var pid int
	testwait.Eventually(t, "reindex to reach controlled pause", func() bool {
		return db.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database()
			and pid<>pg_backend_pid() and query ilike 'reindex index concurrently%meaning_vectors%' and wait_event_type='Lock'`).Scan(&pid) == nil
	})
	cancel()
	if err := testwait.Receive(t, "stopped builder to return", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped builder returned %v", err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) {
		t.Fatalf("control: successor found no live rebuild lock: %v", err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253562)`); err != nil {
		t.Fatal(err)
	}
	var rebuilt uint32
	testwait.Eventually(t, "detached reindex backend to finish", func() bool {
		var active bool
		if db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where pid=$1)`, pid).Scan(&active) != nil || active {
			return false
		}
		return db.Pool.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid`).Scan(&rebuilt) == nil && rebuilt != oldOID
	})
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var after uint32
	var events int
	if err := db.Pool.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid, (select count(*) from meaning_vectors_deletions where project_key='LABL')`).Scan(&after, &events); err != nil {
		t.Fatal(err)
	}
	if after != rebuilt || events != 0 {
		t.Fatalf("successor reindexed again or failed to settle: rebuilt=%d after=%d events=%d", rebuilt, after, events)
	}
}

func TestMeaningVectorSuccessorLeavesExternalReindexRunning(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	control, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Release()
	before, err := meaningVectorDeletions(ctx, control.Conn(), "LABL")
	if err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := control.QueryRow(ctx, `select 'meaning_vectors_p_labl_hnsw'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	if err := beginMeaningVectorRebuild(ctx, control.Conn(), "LABL", before, oid); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_lock(672253563)`); err != nil {
		t.Fatal(err)
	}
	defer control.Exec(context.Background(), `select pg_advisory_unlock(672253563)`)
	if _, err := db.Pool.Exec(ctx, `create function test_pause_external_reindex() returns event_trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(672253563); end $$;
		create event trigger test_pause_external_reindex on ddl_command_start when tag in ('REINDEX') execute function test_pause_external_reindex()`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(ctx, `reindex index concurrently public.meaning_vectors_p_labl_hnsw`)
		done <- err
	}()
	testwait.Eventually(t, "external reindex to reach controlled pause", func() bool {
		active, err := meaningVectorReindexActive(ctx, control.Conn(), "public.meaning_vectors_p_labl", "meaning_vectors_p_labl_hnsw")
		return err == nil && active
	})
	if active, err := meaningVectorReindexActive(ctx, control.Conn(), "public.meaning_vectors_p_absent", "meaning_vectors_p_absent_hnsw"); err != nil || active {
		t.Fatalf("control: unrelated index active=%t, error=%v", active, err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := readMeaningVectorRebuild(ctx, control.Conn(), "LABL")
	if err != nil || !state.active || state.oldOID != oid {
		t.Fatalf("live rebuild state=%+v error=%v", state, err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253563)`); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "external reindex to finish", done); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	state, err = readMeaningVectorRebuild(ctx, control.Conn(), "LABL")
	if err != nil || state.active {
		t.Fatalf("completed rebuild state=%+v error=%v", state, err)
	}
}
