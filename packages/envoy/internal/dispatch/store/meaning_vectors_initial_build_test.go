package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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
		built, err := db.BuildMeaningVectorIndexes(ctx)
		done <- buildResult{built, err}
	}()
	testwait.Eventually(t, "first index build to reach controlled pause", func() bool {
		var present bool
		err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where datname=current_database()
			and query ilike 'create index concurrently%meaning_vectors_p_labl%' and $1 = any(pg_blocking_pids(pid)))`,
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
	if result.err != nil || len(result.built) != 1 || result.built[0] != "meaning_vectors_p_labl_hnsw" {
		t.Fatalf("paused pass built %v, error %v", result.built, result.err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_slow_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("second index while paused: exists=%t error=%v", exists, err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set paused=false`); err != nil {
		t.Fatal(err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil || len(built) != 1 || built[0] != "meaning_vectors_p_slow_hnsw" {
		t.Fatalf("resumed pass built %v, error %v", built, err)
	}
}

// A meaning-vector index build whose CREATE INDEX CONCURRENTLY stays open past longtx.After writes
// no line of the transaction log for the build's backend, and builds the partition's graph valid:
// buildOutlivingContext hands the build's call withoutTransactionWatch, as it does the search index
// build's (TestASearchIndexBuildOpenPast5sLogsNoLongTransactionAndEndsValid). The store is a
// watched copy of the head template (openWatched) with one project, whose partition holds rows and
// whose fill is done. Before the build starts, a REPEATABLE READ transaction on a connection of the
// test's own reads the partition and so holds a snapshot, which the build waits for before it ends
// (a wait on that transaction's virtualxid). The test ends that transaction once the build's
// statement has run 6 s by Postgres's clock. Control: with the closure sending on the plain ctx, as
// main's createMeaningVectorIndex did, the log holds the build's open line and its end line.
func TestAMeaningVectorIndexBuildOpenPast5sLogsNoLongTransactionAndEndsValid(t *testing.T) {
	t.Parallel()
	database := latestTemplateCopy(t)
	store, log := openWatched(t, database, false)
	// The test judges the index build; the attach that makes WTCH's partition only sets it up.
	liftMeaningVectorAttachBounds(store)
	ctx := testwait.Context(t)
	if _, err := store.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('WTCH','Watched','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		select 'WTCH','issue','WTCH-' || n,'WTCH-' || n,'user','test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from generate_series(1,100) n;
		update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	reader, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect a connection of the test's own: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })
	snapshot, err := reader.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(context.Background()) }()
	var rows int
	if err := snapshot.QueryRow(ctx, "select count(*) from meaning_vectors_p_wtch").Scan(&rows); err != nil {
		t.Fatalf("hold a snapshot that read the partition: %v", err)
	}
	type buildAnswer struct {
		built []string
		err   error
	}
	done := make(chan buildAnswer, 1)
	go func() {
		built, err := store.BuildMeaningVectorIndexes(ctx)
		done <- buildAnswer{built, err}
	}()
	pid := testwait.Until(t, "the build to wait for the test's snapshot", func() (int32, bool) {
		select {
		case got := <-done:
			t.Fatalf("the build answered %q, %v before it waited for the test's snapshot", got.built, got.err)
		default:
		}
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query ilike 'create index concurrently%meaning_vectors_p_wtch%' and `+lockwaittest.WaitingOn("virtualxid")).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the build's wait: %v", err)
		}
		return pid, true
	})
	const held = 6 * time.Second
	testwait.Span(t, held-buildStatementAge(t, store, pid), "the test's snapshot keeps the build waiting until its statement has run this long, past the transaction log's bound, the stimulus the log is read against; nothing of the build shows the wait has lasted it")
	if age := buildStatementAge(t, store, pid); age <= longtx.After {
		t.Fatalf("the build's statement has run %v when the test ends its snapshot; want past %v", age, longtx.After)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the build to answer once the test's snapshot has ended", done)
	if got.err != nil || !slices.Contains(got.built, "meaning_vectors_p_wtch_hnsw") {
		t.Fatalf("the build answered %q, %v; want meaning_vectors_p_wtch_hnsw built", got.built, got.err)
	}
	for _, line := range readLines(t, log.text.String(), time.Time{}, endOfTime) {
		if line.PID == int(pid) {
			t.Errorf("the transaction log holds a line of the build's backend %d: %+v\nthe log:\n%s", pid, line, log.text.String())
		}
	}
}
