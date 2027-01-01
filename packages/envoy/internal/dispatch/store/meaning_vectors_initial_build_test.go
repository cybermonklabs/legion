package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A graph build that a stopping process sent outlives the stop, and its successor's pass finds the
// build still held and builds nothing beside it; once it ends valid, the successor builds the
// partition's other graphs and leaves that one as it is.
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
	go func() { _, err := db.BuildMeaningVectorIndexes(stopping, GraphBuildBudget{}); done <- err }()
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
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) {
		t.Fatalf("control: successor found no live build lock: %v", err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253564)`); err != nil {
		t.Fatal(err)
	}
	var detached string
	var builtOID uint32
	testwait.Eventually(t, "detached initial build to finish valid", func() bool {
		var present bool
		if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where pid=$1)`, pid).Scan(&present); err != nil || present {
			return false
		}
		err := db.Pool.QueryRow(ctx, `select c.relname, i.indexrelid from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = 'public.meaning_vectors_p_labl'::regclass and c.relname = any($1) and i.indisvalid and i.indisready and i.indislive`,
			partitionGraphs("meaning_vectors_p_labl")).Scan(&detached, &builtOID)
		return err == nil
	})
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	slices.Sort(built)
	if want := slices.DeleteFunc(partitionGraphs("meaning_vectors_p_labl"), func(name string) bool { return name == detached }); err != nil || !slices.Equal(built, want) {
		t.Fatalf("successor built %v, error %v; want every graph but the detached %s, %v", built, err, detached, want)
	}
	var after uint32
	var valid bool
	if err := db.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid and i.indisready and i.indislive
		from pg_index i where i.indexrelid=to_regclass('public.' || $1)`, detached).Scan(&after, &valid); err != nil {
		t.Fatal(err)
	}
	if !valid || after != builtOID {
		t.Fatalf("successor changed %s: built=%d after=%d valid=%t", detached, builtOID, after, valid)
	}
}

// A pause of the fill while a graph build runs lets that build finish and starts no other: the
// pass answers the one graph it built, and the next pass once the pause ends builds the rest.
func TestMeaningVectorInitialBuildPausesBetweenPartitions(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('SLOW','Larger','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		select 'SLOW','issue','SLOW-' || n,'SLOW-' || n,'user','test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from generate_series(1,100) n;
		update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	control, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Release()
	if _, err := control.Exec(ctx, `select pg_advisory_lock(672253565)`); err != nil {
		t.Fatal(err)
	}
	defer control.Exec(context.Background(), `select pg_advisory_unlock(672253565)`)
	if _, err := db.Pool.Exec(ctx, `create function test_pause_between_vector_indexes() returns event_trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(672253565); end $$;
		create event trigger test_pause_between_vector_indexes on ddl_command_start when tag in ('CREATE INDEX') execute function test_pause_between_vector_indexes()`); err != nil {
		t.Fatal(err)
	}
	type buildResult struct {
		built []string
		err   error
	}
	done := make(chan buildResult, 1)
	go func() {
		built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
		done <- buildResult{built, err}
	}()
	testwait.Eventually(t, "first index build to reach controlled pause", func() bool {
		var present bool
		err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where datname=current_database()
			and query ilike 'create index concurrently%meaning_vectors_p_%' and $1 = any(pg_blocking_pids(pid)))`,
			control.Conn().PgConn().PID()).Scan(&present)
		return err == nil && present
	})
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set paused=true`); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, `select pg_advisory_unlock(672253565)`); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "paused index pass", done)
	if result.err != nil || len(result.built) != 1 {
		t.Fatalf("paused pass built %v, error %v; want the one graph it had sent", result.built, result.err)
	}
	all := slices.Sorted(slices.Values(append(partitionGraphs("meaning_vectors_p_labl"), partitionGraphs("meaning_vectors_p_slow")...)))
	var standing []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n where to_regclass('public.' || n) is not null`,
		all).Scan(&standing); err != nil || !slices.Equal(standing, result.built) {
		t.Fatalf("while paused the graphs %q stand (%v), want only the one built, %q", standing, err, result.built)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set paused=false`); err != nil {
		t.Fatal(err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	slices.Sort(built)
	if want := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return name == result.built[0] }); err != nil || !slices.Equal(built, want) {
		t.Fatalf("resumed pass built %v, error %v; want %v", built, err, want)
	}
}
