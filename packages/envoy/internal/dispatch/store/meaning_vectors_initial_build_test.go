package store

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorInitialBuildOutlivesShutdownAndSuccessorSeesValidIndex(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		select 'LABL','issue','LABL-' || n,'LABL-' || n,'user','test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from generate_series(1,100) n`); err != nil {
		t.Fatal(err)
	}
	control, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Release()
	if _, err := control.Exec(ctx, `select pg_advisory_lock(672253564)`); err != nil {
		t.Fatal(err)
	}
	defer control.Exec(context.Background(), `select pg_advisory_unlock(672253564)`)
	if _, err := db.Pool.Exec(ctx, `create function test_pause_vector_create() returns event_trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(672253564); end $$;
		create event trigger test_pause_vector_create on ddl_command_start when tag in ('CREATE INDEX') execute function test_pause_vector_create()`); err != nil {
		t.Fatal(err)
	}
	stopping, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := db.BuildMeaningVectorIndexes(stopping); done <- err }()
	var pid int
	testwait.Eventually(t, "initial build to reach controlled pause", func() bool {
		return db.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database() and state='active'
			and query ilike 'create index concurrently%meaning_vectors_p_labl%' and $1 = any(pg_blocking_pids(pid))`,
			control.Conn().PgConn().PID()).Scan(&pid) == nil
	})
	cancel()
	if err := testwait.Receive(t, "stopped initial builder", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("builder returned %v", err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) {
		t.Fatalf("control: successor found no live build lock: %v", err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253564)`); err != nil {
		t.Fatal(err)
	}
	var builtOID uint32
	testwait.Eventually(t, "detached initial build to finish valid", func() bool {
		var present, valid bool
		if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where pid=$1)`, pid).Scan(&present); err != nil || present {
			return false
		}
		err := db.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid and i.indisready and i.indislive
			from pg_index i where i.indexrelid=to_regclass('public.meaning_vectors_p_labl_hnsw')`).Scan(&builtOID, &valid)
		return err == nil && valid
	})
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil || len(built) != 0 {
		t.Fatalf("successor built %v, error %v", built, err)
	}
	var after uint32
	var valid bool
	if err := db.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid and i.indisready and i.indislive
		from pg_index i where i.indexrelid=to_regclass('public.meaning_vectors_p_labl_hnsw')`).Scan(&after, &valid); err != nil {
		t.Fatal(err)
	}
	if !valid || after != builtOID {
		t.Fatalf("successor changed index: built=%d after=%d valid=%t", builtOID, after, valid)
	}
}
