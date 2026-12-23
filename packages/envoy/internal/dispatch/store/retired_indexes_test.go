package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// retiredGraph is the one index this release retires, as IndexRetired reads it.
const retiredGraph = "public.embeddings_cosine"

// perKindGraphs are the HNSW indexes of embeddings that the meaning arms read, which no retirement
// touches, by name.
var perKindGraphs = []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}

// embeddingsIndex is one index of embeddings as the catalog holds it.
type embeddingsIndex struct {
	oid                uint32
	method             string
	valid, ready, live bool
}

// embeddingsIndexes reads every index of embeddings but its primary key and the btree and GIN
// indexes no test here makes: each HNSW index, and each index whose name begins
// embeddings_cosine, by name.
func embeddingsIndexes(t *testing.T, store *Store) map[string]embeddingsIndex {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select c.relname, c.oid, am.amname, i.indisvalid, i.indisready, i.indislive
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		where i.indrelid = 'public.embeddings'::regclass and (am.amname = 'hnsw' or c.relname like 'embeddings\_cosine%')`)
	if err != nil {
		t.Fatalf("read the indexes of embeddings: %v", err)
	}
	found := map[string]embeddingsIndex{}
	for rows.Next() {
		var name string
		var index embeddingsIndex
		if err := rows.Scan(&name, &index.oid, &index.method, &index.valid, &index.ready, &index.live); err != nil {
			t.Fatal(err)
		}
		found[name] = index
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// requireRetiredGraphStands holds embeddings_cosine to standing, valid, ready and live, as
// migration 0072 built it, and answers it: the control that embeddingsIndexes sees the graph
// whose absence the tests read later.
func requireRetiredGraphStands(t *testing.T, store *Store, when string) embeddingsIndex {
	t.Helper()
	indexes := embeddingsIndexes(t, store)
	graph, found := indexes["embeddings_cosine"]
	if !found || graph.method != "hnsw" || !graph.valid || !graph.ready || !graph.live {
		t.Fatalf("%s: the indexes of embeddings are %+v; want embeddings_cosine among them, an HNSW index valid, ready and live", when, indexes)
	}
	return graph
}

// requireOnlyPerKindGraphs holds the HNSW indexes of embeddings, and the indexes named like
// embeddings_cosine, to the three per-kind graphs, each valid, ready and live under the oid it had
// in before, and the indexes kept, each as it was in before.
func requireOnlyPerKindGraphs(t *testing.T, store *Store, before map[string]embeddingsIndex, kept []string, when string) {
	t.Helper()
	want := map[string]embeddingsIndex{}
	for _, name := range append(slices.Clone(perKindGraphs), kept...) {
		index, found := before[name]
		if !found {
			t.Fatalf("%s: the reading before held no %s: %+v", when, name, before)
		}
		want[name] = index
	}
	for _, name := range perKindGraphs {
		if index := want[name]; index.method != "hnsw" || !index.valid || !index.ready || !index.live {
			t.Fatalf("%s: the per-kind graph %s read before was %+v; want an HNSW index valid, ready and live", when, name, index)
		}
	}
	if got := embeddingsIndexes(t, store); !maps.Equal(got, want) {
		t.Fatalf("%s: the indexes of embeddings are %+v; want exactly %+v", when, got, want)
	}
}

// failUnderLockTimeout runs each of statements, in turn, on a connection of its own whose
// lock_timeout is 300 ms, while a transaction of another connection holds hold's lock, and
// requires each to fail at that lock timeout (SQLSTATE 55P03): a concurrent build, a REINDEX
// CONCURRENTLY or a concurrent drop that gives up in one of its waits after it committed its
// catalog rows, and so leaves what any login's failed statement leaves.
func failUnderLockTimeout(t *testing.T, store *Store, hold string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, hold); err != nil {
		t.Fatalf("hold %q: %v", hold, err)
	}
	failing := connectForTest(t, ctx, store)
	if _, err := failing.Exec(ctx, "set lock_timeout = '300ms'"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		_, err := failing.Exec(ctx, statement)
		if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("%q while a session holds %q answered %v; want it to give up at its lock timeout (%s)", statement, hold, err, pgerrcode.LockNotAvailable)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// IndexRetired answers true for embeddings_cosine, schema-qualified as the catalog spells it, and
// for no other name: not for a per-kind graph, not for a leftover of a rebuild of the graph, not
// for the graph's name without its schema, and not for an index of that name in another schema.
// RetiredIndexes lists it alone, and a caller that changes the list it gets back changes no later
// answer.
func TestIndexRetiredAnswersForTheAllKindGraphAlone(t *testing.T) {
	t.Parallel()
	if !IndexRetired(retiredGraph) {
		t.Fatalf("IndexRetired(%q) = false; want true", retiredGraph)
	}
	for _, name := range []string{
		"public.embeddings_cosine_issue", "public.embeddings_cosine_ask_part", "public.embeddings_cosine_message_block",
		"public.embeddings_cosine_ccnew", "public.embeddings_cosine_ccold", "embeddings_cosine", `"public"."embeddings_cosine"`, "",
		"other.embeddings_cosine",
	} {
		if IndexRetired(name) {
			t.Errorf("IndexRetired(%q) = true; want false", name)
		}
	}
	listed := RetiredIndexes()
	if !slices.Equal(listed, []string{retiredGraph}) {
		t.Fatalf("RetiredIndexes() = %q; want [%s]", listed, retiredGraph)
	}
	listed[0] = "public.embeddings_cosine_issue"
	if again := RetiredIndexes(); !slices.Equal(again, []string{retiredGraph}) || IndexRetired("public.embeddings_cosine_issue") {
		t.Fatalf("after its caller changed the list it got, RetiredIndexes() = %q; want [%s] still", again, retiredGraph)
	}
}

// The retired graph's definition, by which RetireIndexes knows a leftover of a rebuild of it, is
// the one migration 0072 builds, as pg_get_indexdef writes it; and the rebuild a rollback runs
// (RetiredIndexRebuildsForTest) builds that same index again. The store's head template keeps the
// graph 0072 built, since its ladder runs no retirement, so the test reads the migration's own.
func TestTheRetiredGraphsDefinitionIsTheOneMigration0072Builds(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "on the head template")
	definition := func(when string) string {
		t.Helper()
		var built, want string
		if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef('public.embeddings_cosine'::regclass), format($1, 'embeddings_cosine')`,
			retiredIndexes[0].definition).Scan(&built, &want); err != nil {
			t.Fatalf("%s: read the graph's definition: %v", when, err)
		}
		if built != want {
			t.Fatalf("%s: pg_get_indexdef reads the graph as %q; want the retired definition %q", when, built, want)
		}
		return built
	}
	migrated := definition("as migration 0072 built it")
	if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range RetiredIndexRebuildsForTest() {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	if rebuilt := definition("as the rollback's rebuild built it"); rebuilt != migrated {
		t.Fatalf("the rebuild built %q; want the migration's %q", rebuilt, migrated)
	}
}

// RetireIndexes drops embeddings_cosine, which migration 0072 built, and answers its name; the HNSW
// indexes of embeddings are then the three per-kind graphs alone, each the index it was. A second
// call finds nothing owed and answers nothing, and so does a call while another session holds the
// retirement's key, since it takes no key where nothing is owed.
func TestRetireIndexesDropsTheGraphMigration0072BuiltAndKeepsThePerKindGraphs(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	before := embeddingsIndexes(t, store)
	dropped, err := store.RetireIndexes(ctx)
	if err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes answered %q, %v; want [%s] and no error", dropped, err, retiredGraph)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the retirement")
	holder := connectForTest(t, ctx, store)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", IndexRetirementLockKey); err != nil {
		t.Fatal(err)
	}
	again, err := store.RetireIndexes(ctx)
	if err != nil || len(again) != 0 {
		t.Fatalf("RetireIndexes once nothing is owed, while another session holds its key, answered %q, %v; want nothing and no error", again, err)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the second retirement")
}

// While another session holds the retirement's key, RetireIndexes drops nothing and answers
// ErrIndexRetirementHeld; once the key is free, the next call drops the graph.
func TestRetireIndexesDropsNothingWhileAnotherSessionHoldsItsKey(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	graph := requireRetiredGraphStands(t, store, "before the retirement")
	holder := connectForTest(t, ctx, store)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", IndexRetirementLockKey); err != nil {
		t.Fatal(err)
	}
	dropped, err := store.RetireIndexes(ctx)
	if !errors.Is(err, ErrIndexRetirementHeld) || len(dropped) != 0 {
		t.Fatalf("RetireIndexes while another session holds its key answered %q, %v; want nothing and ErrIndexRetirementHeld", dropped, err)
	}
	if still := requireRetiredGraphStands(t, store, "while the key is held"); still != graph {
		t.Fatalf("while the key is held the graph is %+v; want it as it was, %+v", still, graph)
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock($1)", IndexRetirementLockKey); err != nil {
		t.Fatal(err)
	}
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes once the key is free answered %q, %v; want [%s]", dropped, err, retiredGraph)
	}
}

// Maintenance of embeddings, a vacuum or a concurrent rebuild, holds SHARE UPDATE EXCLUSIVE on the
// table, which a concurrent drop waits for. RetireIndexes waits for it no longer than its
// IndexBuildTimeout, 3 s here for production's five minutes, and answers ErrIndexRetirementDeferred
// joined to the runner's *pgmigrate.LockTimeoutError marked Drop, having dropped nothing: the graph
// stands as it was, since the drop waits for its first lock before it marks anything. While the
// drop waits, a write of embeddings takes its lock at once under a lock_timeout of a second, since
// the drop's queued SHARE UPDATE EXCLUSIVE does not conflict with a writer's ROW EXCLUSIVE. Once the
// maintenance has ended, the next call drops the graph. The store's clock is a fake the test never
// moves, so the lock watch never reads.
func TestRetireIndexesWaitsForMaintenanceNoLongerThanItsBoundWhileWritesGoOn(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	underLocking(store, 0)
	const bound = 3 * time.Second
	store.locking.IndexBuildTimeout = bound
	graph := requireRetiredGraphStands(t, store, "before the retirement")
	before := embeddingsIndexes(t, store)
	holder := connectForTest(t, ctx, store)
	maintenance, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = maintenance.Rollback(context.Background()) }()
	if _, err := maintenance.Exec(ctx, "lock table embeddings in share update exclusive mode"); err != nil {
		t.Fatalf("hold SHARE UPDATE EXCLUSIVE on embeddings, as a vacuum does: %v", err)
	}
	type answer struct {
		dropped []string
		err     error
		took    time.Duration
	}
	answered := make(chan answer, 1)
	started := time.Now()
	go func() {
		dropped, err := store.RetireIndexes(ctx)
		answered <- answer{dropped, err, time.Since(started)}
	}()
	testwait.Until(t, "the retirement's drop to wait behind the maintenance", func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%embeddings_cosine%' and `+lockwaittest.Waiting).Scan(&pid)
		return pid, err == nil
	})
	writer := connectForTest(t, ctx, store)
	if _, err := writer.Exec(ctx, "set lock_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, "update embeddings set embedding = embedding where false"); err != nil {
		t.Fatalf("a write of embeddings while the retirement's drop waits: %v; want it to take its lock at once", err)
	}
	got := <-answered
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.Is(got.err, ErrIndexRetirementDeferred) || !errors.As(got.err, &timedOut) || !timedOut.Drop || timedOut.Timeout != bound || len(got.dropped) != 0 {
		t.Fatalf("RetireIndexes behind the maintenance answered %q, %v; want nothing dropped and ErrIndexRetirementDeferred joined to a *pgmigrate.LockTimeoutError marked Drop whose Timeout is %v", got.dropped, got.err, bound)
	}
	if got.took < bound || got.took > bound+20*time.Second {
		t.Fatalf("RetireIndexes behind the maintenance answered after %v; want its bound of %v and not much past it", got.took, bound)
	}
	if still := requireRetiredGraphStands(t, store, "after the deferred retirement"); still != graph {
		t.Fatalf("after the deferred retirement the graph is %+v; want it as it was, %+v", still, graph)
	}
	if err := maintenance.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	store.locking.IndexBuildTimeout = 0
	dropped, err := store.RetireIndexes(ctx)
	if err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes once the maintenance ended answered %q, %v; want [%s]", dropped, err, retiredGraph)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the later retirement")
}

// A drop of the retired graph that Postgres's deadlock check ends in a cycle with a maintenance
// backend (*pgmigrate.DeadlockWithMaintenanceError, which a store opened with WithGiveWay answers)
// is deferred as a timed-out lock wait is: it marked nothing, and the next try drops the graph once
// the maintenance has ended. So RetireIndexes answers ErrIndexRetirementDeferred joined to the
// deadlock, and the server logs the try at WARN, not ERROR (api.RunIndexRetirement).
//
// The test plants the cycle (plantRetirementDeadlock). Postgres runs a backend's deadlock check once
// for each lock wait, deadlock_timeout (1 s) after the wait began, and ends that backend if the check
// finds a cycle. The drop is that backend only where the REINDEX reaches its wait for older
// snapshots within 1 s of the drop's own wait; where it reaches it later, the REINDEX's own check
// finds the cycle and ends the REINDEX, and the drop goes ahead. So where a plant ends the REINDEX,
// the test builds the graph again and plants again, up to three plants, as case g's deadlockArm
// does (upkeeptest/cases_release.go). Three plants that each end the REINDEX fail the test as one
// it could not judge, never as a pass. The store's clock is a fake the test never moves, so its
// lock watch never reads and never cancels the REINDEX first, and its lock bound is a minute, well
// past either check.
func TestRetireIndexesDefersADropThatDeadlockedWithAMaintenanceRebuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openGiveWayStore(t, openTestStore(t), &gaveWays{})
	underLocking(store, time.Minute)
	store.locking.IndexBuildTimeout = time.Minute
	if _, err := store.Pool.Exec(ctx, "create index embeddings_deadlock_probe on embeddings (content_hash)"); err != nil {
		t.Fatal(err)
	}
	const plants = 3
	for plant := 1; ; plant++ {
		graph := requireRetiredGraphStands(t, store, fmt.Sprintf("before plant %d", plant))
		run := plantRetirementDeadlock(t, ctx, store)
		var deadlock *pgmigrate.DeadlockWithMaintenanceError
		if errors.As(run.err, &deadlock) {
			if deadlock.PID != run.reindex {
				t.Fatalf("plant %d: RetireIndexes answered %q, %v; want its drop ended in a deadlock with the REINDEX's backend %d", plant, run.dropped, run.err, run.reindex)
			}
			if !errors.Is(run.err, ErrIndexRetirementDeferred) || len(run.dropped) != 0 {
				t.Fatalf("plant %d: RetireIndexes after a deadlock with a maintenance rebuild answered %q, %v; want nothing dropped and "+
					"ErrIndexRetirementDeferred, which the server logs at WARN, not ERROR", plant, run.dropped, run.err)
			}
			if still := requireRetiredGraphStands(t, store, "after the deferred retirement"); still != graph {
				t.Fatalf("plant %d: after the deferred retirement the graph is %+v; want it as it was, %+v", plant, still, graph)
			}
			if run.reindexed != nil {
				t.Fatalf("plant %d: the REINDEX ended with %v; want it done once the drop's transaction ended", plant, run.reindexed)
			}
			if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
				t.Fatalf("RetireIndexes once the REINDEX ended answered %q, %v; want [%s]", dropped, err, retiredGraph)
			}
			return
		}
		var pgErr *pgconn.PgError
		if !errors.As(run.reindexed, &pgErr) || pgErr.Code != "40P01" || run.err != nil || !slices.Equal(run.dropped, []string{retiredGraph}) {
			t.Fatalf("plant %d: RetireIndexes answered %q, %v, and the REINDEX ended with %v; want either the drop ended by a deadlock "+
				"with the REINDEX, or the REINDEX ended by one (SQLSTATE 40P01) and the graph dropped", plant, run.dropped, run.err, run.reindexed)
		}
		if plant == plants {
			t.Fatalf("cannot judge: in each of %d plants Postgres's deadlock check ended the REINDEX, not the retirement's drop, so no plant "+
				"showed how RetireIndexes answers a drop that deadlocked with a maintenance rebuild", plants)
		}
		t.Logf("plant %d: Postgres's deadlock check ended the REINDEX (%v) and the drop went ahead; building the graph again to plant again", plant, run.reindexed)
		for _, statement := range RetiredIndexRebuildsForTest() {
			if _, err := store.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("rebuild %q: %v", statement, err)
			}
		}
	}
}

// retirementDeadlockRun is one plant of plantRetirementDeadlock: what RetireIndexes answered, the
// REINDEX's backend, and the error the REINDEX ended with.
type retirementDeadlockRun struct {
	dropped   []string
	err       error
	reindex   uint32
	reindexed error
}

// plantRetirementDeadlock plants, once, the cycle of a retirement's drop with a maintenance REINDEX
// CONCURRENTLY of embeddings_deadlock_probe, an index of embeddings the caller made. A session holds
// SHARE UPDATE EXCLUSIVE on embeddings, and a maintenance session (MaintenanceReindexApplication,
// holding the give-way's key) starts the REINDEX, which queues for that lock;
// pg_stat_progress_create_index lists the REINDEX only once it holds it, so the retirement's last
// check finds no build and sends its drop, which queues behind the REINDEX. The holder then ends its
// transaction: the REINDEX builds its small index and, at its wait for older snapshots, waits for the
// drop's transaction, which waits for the REINDEX's table lock. It answers once RetireIndexes and
// the REINDEX have both ended and the maintenance session is closed, so a next plant can take the
// key.
func plantRetirementDeadlock(t *testing.T, ctx context.Context, store *Store) retirementDeadlockRun {
	t.Helper()
	holder, err := connectForTest(t, ctx, store).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table embeddings in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	config := store.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = MaintenanceReindexApplication
	maintenance, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maintenance.Exec(ctx, "select pg_advisory_lock($1, 0)", giveWayKey); err != nil {
		maintenance.Close(context.Background())
		t.Fatalf("take the maintenance key: %v", err)
	}
	run := retirementDeadlockRun{reindex: maintenance.PgConn().PID()}
	reindexed := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := maintenance.Exec(ctx, "reindex index concurrently embeddings_deadlock_probe")
		reindexed <- err
	}()
	// A pgx.Conn serves one goroutine, so the close waits for the REINDEX, which the cancel ends
	// where the test failed before it did. It runs once: at the plant's end, or the test's.
	closed := false
	closeMaintenance := func() {
		if closed {
			return
		}
		closed = true
		_, _ = store.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", run.reindex)
		testwait.Receive(t, "the REINDEX to end, before its session closes", done)
		maintenance.Close(context.Background())
	}
	t.Cleanup(closeMaintenance)
	testwait.Until(t, "the REINDEX to queue for embeddings' lock", func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where pid = $1 and relation = 'public.embeddings'::regclass and not granted)`, run.reindex).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	type answer struct {
		dropped []string
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		dropped, err := store.RetireIndexes(ctx)
		answered <- answer{dropped, err}
	}()
	testwait.Until(t, "the retirement's drop to queue behind the REINDEX", func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%embeddings_cosine%' and `+lockwaittest.Waiting+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the retirement's answer", answered)
	run.dropped, run.err = got.dropped, got.err
	run.reindexed = testwait.Receive(t, "the REINDEX to end", reindexed)
	closeMaintenance()
	return run
}

// A drop that a stop of its process or a restart of the database cuts short, once it has marked
// the graph not valid, leaves the graph standing, not valid. The test cuts one short as a stopped
// process does: a session's DROP INDEX CONCURRENTLY marks the graph not valid, commits that and
// waits for a reader's transaction, and the test ends its backend. RetireIndexes then drops the
// graph the drop left, by its name, and answers it.
func TestRetireIndexesFinishesADropAStoppedProcessCutShort(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the cut-short drop")
	before := embeddingsIndexes(t, store)
	reader := connectForTest(t, ctx, store)
	reading, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reading.Rollback(context.Background()) }()
	if _, err := reading.Exec(ctx, "select count(*) from embeddings"); err != nil {
		t.Fatal(err)
	}
	dropper := connectForTest(t, ctx, store)
	pid := dropper.PgConn().PID()
	dropped := make(chan error, 1)
	go func() {
		_, err := dropper.Exec(ctx, "drop index concurrently embeddings_cosine")
		dropped <- err
	}()
	testwait.Until(t, "the drop to wait for the reader once it marked the graph not valid", func() (bool, bool) {
		var waiting bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)
			and not (select indisvalid from pg_index where indexrelid = 'public.embeddings_cosine'::regclass)`, pid).Scan(&waiting)
		return waiting, err == nil && waiting
	})
	var ended bool
	if err := store.Pool.QueryRow(ctx, "select pg_terminate_backend($1)", pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the drop's backend %d: %t, %v", pid, ended, err)
	}
	if err := <-dropped; err == nil {
		t.Fatal("the drop whose backend the test ended answered no error")
	}
	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	left, found := embeddingsIndexes(t, store)["embeddings_cosine"]
	if !found || left.valid {
		t.Fatalf("after the cut-short drop embeddings_cosine is %+v, found %t; want it standing, not valid", left, found)
	}
	retired, err := store.RetireIndexes(ctx)
	if err != nil || !slices.Equal(retired, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes after the cut-short drop answered %q, %v; want [%s]", retired, err, retiredGraph)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the retirement finished the drop")
}

// REINDEX CONCURRENTLY of the graph that fails leaves a leftover of it: its new index,
// embeddings_cosine_ccnew, not valid and not ready, where it gives up waiting for a writer before
// its build, and the old graph, embeddings_cosine_ccold, not valid but ready and live, so every
// write still inserts into it, where it gives up waiting for a reader after its swap. RetireIndexes
// drops the graph and both leftovers, by their table, their definition, their state and the
// progress of index builds, and leaves alone every index a name alone would take for one: a
// leftover of a failed rebuild of a per-kind graph, a btree named like a leftover, and a valid
// copy of the graph under another name. The per-kind graphs stand as they were.
func TestRetireIndexesDropsTheLeftoversOfAConcurrentRebuildAndNothingNamedLikeThem(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the rebuilds")
	failUnderLockTimeout(t, store, "select count(*) from embeddings", "reindex index concurrently embeddings_cosine")
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode",
		"reindex index concurrently embeddings_cosine",
		"reindex index concurrently embeddings_cosine_issue",
		"create index concurrently embeddings_cosine_ccold9 on embeddings (kind)")
	if _, err := store.Pool.Exec(ctx, "create index embeddings_cosine_copy on embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null"); err != nil {
		t.Fatal(err)
	}
	before := embeddingsIndexes(t, store)
	for name, want := range map[string]embeddingsIndex{
		"embeddings_cosine_ccold":       {method: "hnsw", ready: true, live: true},
		"embeddings_cosine_ccnew":       {method: "hnsw", live: true},
		"embeddings_cosine_issue_ccnew": {method: "hnsw", live: true},
		"embeddings_cosine_ccold9":      {method: "btree", live: true},
		"embeddings_cosine_copy":        {method: "hnsw", valid: true, ready: true, live: true},
	} {
		got := before[name]
		want.oid = got.oid
		if got.oid == 0 || got != want {
			t.Fatalf("the rebuilds left %s as %+v; want %+v (every index: %+v)", name, got, want, before)
		}
	}
	requireRetiredGraphStands(t, store, "after the rebuilds")
	dropped, err := store.RetireIndexes(ctx)
	want := []string{retiredGraph, "public.embeddings_cosine_ccnew", "public.embeddings_cosine_ccold"}
	if err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes answered %q, %v; want %q", dropped, err, want)
	}
	requireOnlyPerKindGraphs(t, store, before, []string{"embeddings_cosine_issue_ccnew", "embeddings_cosine_ccold9", "embeddings_cosine_copy"}, "after the retirement")
}

// An index build of embeddings in progress may own an index the catalog reads as not valid, so
// RetireIndexes drops no leftover while one runs: with a leftover of the graph standing and a
// session's concurrent build of a copy of the graph waiting for a writer, it answers at once
// ErrIndexRetirementDeferred, naming the build's backend, and no lock timeout, and drops nothing;
// the build goes on under the oid it started with. Once the build has been cancelled, which
// leaves its index not valid, the next call drops the leftover and the cancelled build's index.
func TestRetireIndexesLeavesAnIndexBuildInProgressAlone(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("the first RetireIndexes answered %q, %v; want [%s]", dropped, err, retiredGraph)
	}
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	writer := connectForTest(t, ctx, store)
	writing, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writing.Rollback(context.Background()) }()
	if _, err := writing.Exec(ctx, "lock table embeddings in row exclusive mode"); err != nil {
		t.Fatal(err)
	}
	builder := connectForTest(t, ctx, store)
	buildPID := builder.PgConn().PID()
	built := make(chan error, 1)
	go func() {
		_, err := builder.Exec(ctx, "create index concurrently embeddings_cosine_rebuild on embeddings "+graph)
		built <- err
	}()
	building := testwait.Until(t, "the build to wait for the writer with its index in the catalog", func() (uint32, bool) {
		var oid uint32
		err := store.Pool.QueryRow(ctx, `select p.index_relid from pg_stat_progress_create_index p
			join pg_class c on c.oid = p.index_relid where p.pid = $1 and c.relname = 'embeddings_cosine_rebuild'`, buildPID).Scan(&oid)
		return oid, err == nil
	})
	store.locking.IndexBuildTimeout = 2 * time.Second
	started := time.Now()
	dropped, err := store.RetireIndexes(ctx)
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.Is(err, ErrIndexRetirementDeferred) || errors.As(err, &timedOut) || len(dropped) != 0 ||
		!strings.Contains(err.Error(), fmt.Sprintf("pid %d", buildPID)) || !strings.Contains(err.Error(), "embeddings_cosine_ccnew") {
		t.Fatalf("RetireIndexes while a build of embeddings runs answered %q, %v; want nothing dropped and ErrIndexRetirementDeferred naming the leftover and the build's pid %d, with no lock timeout", dropped, err, buildPID)
	}
	if took := time.Since(started); took >= store.locking.IndexBuildTimeout {
		t.Fatalf("RetireIndexes while a build runs answered after %v; want at once, before any drop's lock bound of %v", took, store.locking.IndexBuildTimeout)
	}
	indexes := embeddingsIndexes(t, store)
	if rebuild := indexes["embeddings_cosine_rebuild"]; rebuild.oid != building || rebuild.valid {
		t.Fatalf("while the build runs its index is %+v; want the building, not yet valid index %d", rebuild, building)
	}
	if _, found := indexes["embeddings_cosine_ccnew"]; !found {
		t.Fatalf("while the build runs the indexes of embeddings are %+v; want the leftover still standing", indexes)
	}
	var cancelled bool
	if err := store.Pool.QueryRow(ctx, "select pg_cancel_backend($1)", buildPID).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the build %d: %t, %v", buildPID, cancelled, err)
	}
	if err := <-built; err == nil {
		t.Fatal("the cancelled build answered no error")
	}
	if err := writing.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	before := embeddingsIndexes(t, store)
	store.locking.IndexBuildTimeout = 0
	dropped, err = store.RetireIndexes(ctx)
	if want := []string{"public.embeddings_cosine_ccnew", "public.embeddings_cosine_rebuild"}; err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want %q", dropped, err, want)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the build was cancelled")
}

// heldBuild is a session's concurrent build of embeddings_build_probe on embeddings (content_hash),
// another index than any the retirement owes, held in pg_stat_progress_create_index by a writer's
// transaction that it waits for, until release. started is when it was first seen there.
type heldBuild struct {
	pid     uint32
	built   chan error
	writing pgx.Tx
	started time.Time
}

// holdABuild starts a heldBuild and returns once pg_stat_progress_create_index lists it. Its
// writer and build each have a connection of their own; the writer's transaction is rolled back
// when the test ends, if release has not done it.
func holdABuild(t *testing.T, ctx context.Context, store *Store, when string) *heldBuild {
	t.Helper()
	writer := connectForTest(t, ctx, store)
	builder := connectForTest(t, ctx, store)
	writing, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writing.Rollback(context.Background()) })
	if _, err := writing.Exec(ctx, "lock table embeddings in row exclusive mode"); err != nil {
		t.Fatal(err)
	}
	build := &heldBuild{pid: builder.PgConn().PID(), built: make(chan error, 1), writing: writing}
	go func() {
		_, err := builder.Exec(ctx, "create index concurrently embeddings_build_probe on embeddings (content_hash)")
		build.built <- err
	}()
	testwait.Until(t, "the build "+when+" to wait for the writer", func() (struct{}, bool) {
		var found bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index p
			where p.pid = $1 and p.relid = 'public.embeddings'::regclass)`, build.pid).Scan(&found)
		return struct{}{}, err == nil && found
	})
	build.started = time.Now()
	return build
}

// requireDeferredAtOnce holds err and dropped to what a retirement that met b answers: dropped as
// want, ErrIndexRetirementDeferred naming b's backend and each of names, no lock timeout, and the
// answer within bound of b's start; and b still running.
func (b *heldBuild) requireDeferredAtOnce(t *testing.T, dropped []string, err error, want []string, bound time.Duration, names ...string) {
	t.Helper()
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.Is(err, ErrIndexRetirementDeferred) || errors.As(err, &timedOut) || !slices.Equal(dropped, want) ||
		!strings.Contains(err.Error(), fmt.Sprintf("pid %d", b.pid)) {
		t.Fatalf("RetireIndexes with a build of embeddings running answered %q, %v; want %q and ErrIndexRetirementDeferred naming the build's pid %d, with no lock timeout", dropped, err, want, b.pid)
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("RetireIndexes's deferral %v does not name %s", err, name)
		}
	}
	if took := time.Since(b.started); took >= bound {
		t.Fatalf("RetireIndexes answered %v after the build started; want at once, before a drop's lock bound of %v", took, bound)
	}
	select {
	case err := <-b.built:
		t.Fatalf("the build of embeddings ended while the retirement deferred, with %v; want it still running", err)
	default:
	}
}

// release cancels b's build, which leaves its index not valid, and ends its writer's transaction.
func (b *heldBuild) release(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	var cancelled bool
	if err := store.Pool.QueryRow(ctx, "select pg_cancel_backend($1)", b.pid).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the build %d: %t, %v", b.pid, cancelled, err)
	}
	if err := <-b.built; err == nil {
		t.Fatal("the cancelled build answered no error")
	}
	if err := b.writing.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// RetireIndexes sends no drop at all, the retired graph's own included, while an index build of
// its table runs. A DROP INDEX CONCURRENTLY takes a snapshot before it queues for the table's SHARE
// UPDATE EXCLUSIVE lock, which the build holds for its whole run, and a concurrent build waits in
// its later phase for every snapshot older than its own: the queued drop would wait for the build
// and the build for the drop, and Postgres would end the build with "deadlock detected". So with
// the graph standing and a session's concurrent build of another index of embeddings waiting for
// a writer, RetireIndexes answers at once ErrIndexRetirementDeferred naming the build's backend,
// with no lock timeout, drops nothing, and leaves the build running; once the build has been
// cancelled, the next call drops the graph. Control: drop the graph before reading the builds, as
// the leftovers alone were guarded, and the call queues behind the build until its lock bound.
func TestRetireIndexesSendsNoDropWhileAnIndexBuildOfItsTableRuns(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	build := holdABuild(t, ctx, store, "of another index of embeddings")
	store.locking.IndexBuildTimeout = 2 * time.Second
	dropped, err := store.RetireIndexes(ctx)
	build.requireDeferredAtOnce(t, dropped, err, nil, store.locking.IndexBuildTimeout)
	requireRetiredGraphStands(t, store, "while the build runs")
	build.release(t, ctx, store)
	store.locking.IndexBuildTimeout = 0
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want [%s]", dropped, err, retiredGraph)
	}
}

// RetireIndexes reads the index builds of the table again before each drop, not once before the
// first: its drop of the graph can wait out its lock bound before the leftover's drop is sent, and a
// build that started in between would meet that drop queued behind it. So with the graph and a
// leftover of it standing, and a session's concurrent build of another index of embeddings started
// once the graph's drop has returned (retirementHooks.afterDrop) and left waiting for a writer,
// RetireIndexes answers the graph dropped and, at once, ErrIndexRetirementDeferred naming the
// leftover and the build's backend, with no lock timeout, and leaves the leftover and the build
// alone; once the build has been cancelled, the next call drops the leftover. Control: read the
// builds once, before the graph's drop, and the leftover's drop queues behind the build until its
// lock bound.
func TestRetireIndexesReadsTheBuildsAgainBeforeEachDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the failed build left no embeddings_cosine_ccnew, so the test has no second drop")
	}
	var build *heldBuild
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != retiredGraph || build != nil {
			return
		}
		// The build's writer comes only now: held during the graph's drop, it would hold that drop up too.
		build = holdABuild(t, ctx, store, "started between the drops")
	}
	store.locking.IndexBuildTimeout = 2 * time.Second
	dropped, err := store.RetireIndexes(ctx)
	if build == nil {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the graph first, so no build started between the drops", dropped, err)
	}
	build.requireDeferredAtOnce(t, dropped, err, []string{retiredGraph}, store.locking.IndexBuildTimeout, "embeddings_cosine_ccnew")
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the leftover is gone while the build runs; want it left for a later try")
	}
	build.release(t, ctx, store)
	store.locking.IndexBuildTimeout = 0
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{"public.embeddings_cosine_ccnew"}) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want [public.embeddings_cosine_ccnew]", dropped, err)
	}
}

// RetireIndexes picks each drop from a read of the catalog made just before it, not from a list
// read once: a drop can wait out its lock bound, and in that time a rebuild can finish a leftover,
// which then is a valid index of the graph's definition that no rule drops, or leave another. So
// with the graph and a leftover embeddings_cosine_ccnew standing, where, once the graph's drop has
// returned (retirementHooks.afterDrop), the leftover is replaced by a valid index of that name and a
// new leftover embeddings_cosine_ccold is left, RetireIndexes drops the graph and the new leftover
// and leaves the valid index standing. Control: drop the list read before the first drop, and it
// drops the valid index by its name and leaves the new leftover for no one.
func TestRetireIndexesPicksEachDropFromAFreshReadOfTheCatalog(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	if leftover, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found || leftover.valid {
		t.Fatalf("the failed build left embeddings_cosine_ccnew %+v (found %t); want a leftover that is not valid", leftover, found)
	}
	changed := false
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != retiredGraph || changed {
			return
		}
		changed = true
		if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine_ccnew"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, "create index embeddings_cosine_ccnew on embeddings "+graph); err != nil {
			t.Fatal(err)
		}
		failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccold on embeddings "+graph)
	}
	dropped, err := store.RetireIndexes(ctx)
	if !changed {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the graph first, so the catalog never changed between its drops", dropped, err)
	}
	if want := []string{retiredGraph, "public.embeddings_cosine_ccold"}; err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes with the catalog changed between its drops answered %q, %v; want %q", dropped, err, want)
	}
	indexes := embeddingsIndexes(t, store)
	if rebuilt, found := indexes["embeddings_cosine_ccnew"]; !found || !rebuilt.valid {
		t.Fatalf("after the retirement embeddings_cosine_ccnew is %+v (found %t); want the valid index the rebuild finished, standing", rebuilt, found)
	}
	if _, found := indexes["embeddings_cosine_ccold"]; found {
		t.Fatalf("after the retirement the indexes of embeddings are %+v; want the leftover left between the drops gone", indexes)
	}
}

// A leftover that stands again once its drop has returned is being made again by some session, so
// RetireIndexes does not chase it: it answers ErrIndexRetirementDeferred naming it, having dropped
// what it dropped, and the next call drops it. Control: return once the list read before the first
// drop is done, and the call answers success with the leftover standing.
func TestRetireIndexesDefersALeftoverThatStandsAgainAfterItsDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	remade := false
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != "public.embeddings_cosine_ccnew" || remade {
			return
		}
		remade = true
		failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	}
	dropped, err := store.RetireIndexes(ctx)
	if !remade {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the leftover, so nothing made it again", dropped, err)
	}
	if want := []string{retiredGraph, "public.embeddings_cosine_ccnew"}; !errors.Is(err, ErrIndexRetirementDeferred) || !slices.Equal(dropped, want) ||
		!strings.Contains(err.Error(), "public.embeddings_cosine_ccnew") {
		t.Fatalf("RetireIndexes with its leftover made again answered %q, %v; want %q and ErrIndexRetirementDeferred naming public.embeddings_cosine_ccnew", dropped, err, want)
	}
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the leftover made again is gone; want it left for the next call")
	}
	store.retirementHooks.afterDrop = nil
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{"public.embeddings_cosine_ccnew"}) {
		t.Fatalf("the next RetireIndexes answered %q, %v; want [public.embeddings_cosine_ccnew]", dropped, err)
	}
}

// The retirement's last check of the catalog for a drop runs on the drop's own session once that
// session is set up, just before the drop is sent, not before the setup's own round trips. So with
// the graph standing, and a session's concurrent build of another index of embeddings started
// while the drop's session is being set up (retirementHooks.beforeCheck) and left waiting for a
// writer, RetireIndexes answers at once ErrIndexRetirementDeferred naming the graph and the build's
// backend, with no lock timeout, drops nothing and leaves the build running. Control: check only
// before the setup, and the drop is sent and queues behind the build until its lock bound.
func TestRetireIndexesChecksForBuildsOnTheDropsSessionJustBeforeTheDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	var build *heldBuild
	store.retirementHooks.beforeCheck = func(ctx context.Context, index string) {
		if index != retiredGraph || build != nil {
			return
		}
		build = holdABuild(t, ctx, store, "started during the drop's setup")
	}
	store.locking.IndexBuildTimeout = 2 * time.Second
	dropped, err := store.RetireIndexes(ctx)
	if build == nil {
		t.Fatalf("RetireIndexes answered %q, %v without reaching its drop's last check, so no build started during the setup", dropped, err)
	}
	build.requireDeferredAtOnce(t, dropped, err, nil, store.locking.IndexBuildTimeout, retiredGraph)
	requireRetiredGraphStands(t, store, "while the build runs")
	build.release(t, ctx, store)
	store.retirementHooks.beforeCheck = nil
	store.locking.IndexBuildTimeout = 0
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, []string{retiredGraph}) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want [%s]", dropped, err, retiredGraph)
	}
}

// An index the loop's read owed a drop, and that the drop's last check finds no longer owed, is
// skipped and the loop reads again, rather than holding the whole attempt back or ending it: with
// the graph and two leftovers, embeddings_cosine_ccnew and embeddings_cosine_ccold, standing,
// where, once the first leftover's drop has set up its session (retirementHooks.beforeCheck), that
// leftover is replaced by a valid index of its name, as a rebuild that finished would leave it,
// RetireIndexes drops the graph and the other leftover, answers success and leaves the valid index
// standing. Controls: answer the refusal as a deferral, and the call answers
// ErrIndexRetirementDeferred; end the attempt there instead of reading again, and the other
// leftover stays.
func TestRetireIndexesSkipsAnIndexItsLastCheckFindsNoLongerOwed(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode",
		"create index concurrently embeddings_cosine_ccnew on embeddings "+graph,
		"create index concurrently embeddings_cosine_ccold on embeddings "+graph)
	finished := false
	store.retirementHooks.beforeCheck = func(ctx context.Context, index string) {
		if index != "public.embeddings_cosine_ccnew" || finished {
			return
		}
		finished = true
		if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine_ccnew"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, "create index embeddings_cosine_ccnew on embeddings "+graph); err != nil {
			t.Fatal(err)
		}
	}
	dropped, err := store.RetireIndexes(ctx)
	if !finished {
		t.Fatalf("RetireIndexes answered %q, %v without reaching the leftover's last check", dropped, err)
	}
	if want := []string{retiredGraph, "public.embeddings_cosine_ccold"}; err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes with a leftover finished before its drop answered %q, %v; want %q and no error", dropped, err, want)
	}
	indexes := embeddingsIndexes(t, store)
	if rebuilt, found := indexes["embeddings_cosine_ccnew"]; !found || !rebuilt.valid {
		t.Fatalf("after the retirement embeddings_cosine_ccnew is %+v (found %t); want the valid index standing", rebuilt, found)
	}
	if _, found := indexes["embeddings_cosine_ccold"]; found {
		t.Fatalf("after the retirement the indexes of embeddings are %+v; want the other leftover gone", indexes)
	}
}

// A drop that timed out answers ErrIndexRetirementDeferred joined to the runner's
// *pgmigrate.LockTimeoutError, which holds its holders' diagnosis pending until the attempt returns
// and finishIndexBuildSession runs DiagnoseLockTimeout. The joined error must render its message
// when it is read, so that diagnosis, filled after the join, reaches the WARN: a fmt.Errorf wrap
// would freeze the message before the diagnosis exists and leave it out (pgmigrate's
// DiagnoseLockTimeout doc). The error still answers to errors.Is for the sentinel and errors.As for
// the *pgmigrate.LockTimeoutError.
func TestADeferredRetirementRendersAHoldersDiagnosisFilledAfterTheWrap(t *testing.T) {
	t.Parallel()
	timedOut := &pgmigrate.LockTimeoutError{
		Migration:        "index retirement public.embeddings_cosine",
		NonTransactional: true,
		Drop:             true,
		CallerRetries:    true,
		Timeout:          pgmigrate.IndexBuildLockTimeout,
		Err:              &pgconn.PgError{Code: pgerrcode.LockNotAvailable},
	}
	deferred := deferredRetirementError(timedOut)
	// DiagnoseLockTimeout fills Diagnoses after the attempt returns, which is after the join.
	timedOut.Diagnoses = []string{"pid 4242 is idle in transaction for 9m0s, query: lock table embeddings"}
	if !errors.Is(deferred, ErrIndexRetirementDeferred) {
		t.Errorf("deferredRetirementError does not answer to errors.Is for ErrIndexRetirementDeferred: %v", deferred)
	}
	var as *pgmigrate.LockTimeoutError
	if !errors.As(deferred, &as) || as != timedOut {
		t.Errorf("deferredRetirementError does not carry the *pgmigrate.LockTimeoutError for errors.As: %v", deferred)
	}
	if !strings.Contains(deferred.Error(), "pid 4242 is idle in transaction") {
		t.Errorf("the deferred retirement froze its message before the holders' diagnosis was filled:\n%s", deferred.Error())
	}
}

// IndexRetired answers true for each meaning_vectors partition's graph of every kind,
// <partition>_hnsw, schema-qualified, and for no graph of one kind of a partition, whose name holds
// the partition's name too: a LIKE pattern on meaning_vectors_p_%_hnsw would take those as well.
// RetiredIndexes still lists the fixed names alone, since a partition's name is the database's.
func TestIndexRetiredAnswersForEachMeaningVectorPartitionsAllKindGraph(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"public.meaning_vectors_p_labl_hnsw", "public.meaning_vectors_p_a123456789_hnsw"} {
		if !IndexRetired(name) {
			t.Errorf("IndexRetired(%q) = false; want true", name)
		}
	}
	notRetired := []string{"meaning_vectors_p_labl_hnsw", "other.meaning_vectors_p_labl_hnsw", "public.meaning_vectors_p_labl_hnsw_ccnew",
		"public.meaning_vectors_default_hnsw", "public.meaning_vectors_p_hnsw", "public.meaning_vectors_p_1abl_hnsw", "public.meaning_vectors_p_a1234567890_hnsw"}
	for _, kind := range MeaningGraphKinds {
		notRetired = append(notRetired, "public."+MeaningGraphName("meaning_vectors_p_labl", kind.Key))
	}
	for _, name := range notRetired {
		if IndexRetired(name) {
			t.Errorf("IndexRetired(%q) = true; want false", name)
		}
	}
	if listed := RetiredIndexes(); !slices.Equal(listed, []string{retiredGraph}) {
		t.Fatalf("RetiredIndexes() = %q; want [%s]", listed, retiredGraph)
	}
}

// RetireIndexes drops the graph of every kind that the release before built on each partition of
// meaning_vectors, found through pg_inherits by its exact name, and a leftover of a concurrent
// rebuild of it, and leaves the partition's graph of one kind standing. An index of that name on a
// table that is no partition of meaning_vectors stays too. A second call finds nothing owed.
func TestRetireIndexesDropsEachPartitionsAllKindGraphAndNoGraphOfOneKind(t *testing.T) {
	t.Parallel()
	store := openLabelTestStore(t)
	ctx := context.Background()
	if err := store.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	const allKinds = "using hnsw (embedding_prefix halfvec_cosine_ops) with (m = 48, ef_construction = 400)"
	issueGraph := MeaningGraphName("meaning_vectors_p_labl", "issue")
	for _, statement := range []string{
		"create index meaning_vectors_p_labl_hnsw on public.meaning_vectors_p_labl " + allKinds,
		"create index " + issueGraph + " on public.meaning_vectors_p_labl using hnsw (embedding_prefix halfvec_cosine_ops) with (m = 16, ef_construction = 64) where kind = 'issue'",
		"create table public.meaning_vectors_p_lone (embedding_prefix halfvec(1024))",
		"create index meaning_vectors_p_lone_hnsw on public.meaning_vectors_p_lone " + allKinds,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	failUnderLockTimeout(t, store, "lock table meaning_vectors_p_labl in row exclusive mode",
		"create index concurrently meaning_vectors_p_labl_hnsw_ccnew on public.meaning_vectors_p_labl "+allKinds)
	standing := func(when string) []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select c.relname::text from pg_class c join pg_am am on am.oid = c.relam
			where c.relkind = 'i' and am.amname = 'hnsw' and c.relname like 'meaning\_vectors\_p\_%' order by c.relname`)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		return names
	}
	if got, want := standing("before the retirement"), []string{"meaning_vectors_p_labl_hnsw", "meaning_vectors_p_labl_hnsw_ccnew", issueGraph, "meaning_vectors_p_lone_hnsw"}; !slices.Equal(got, want) {
		t.Fatalf("control: before the retirement the graphs are %q; want %q", got, want)
	}
	dropped, err := store.RetireIndexes(ctx)
	if want := []string{retiredGraph, "public.meaning_vectors_p_labl_hnsw", "public.meaning_vectors_p_labl_hnsw_ccnew"}; err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes answered %q, %v; want %q", dropped, err, want)
	}
	if got, want := standing("after the retirement"), []string{issueGraph, "meaning_vectors_p_lone_hnsw"}; !slices.Equal(got, want) {
		t.Fatalf("after the retirement the graphs are %q; want %q", got, want)
	}
	if again, err := store.RetireIndexes(ctx); err != nil || len(again) != 0 {
		t.Fatalf("a second RetireIndexes answered %q, %v; want nothing", again, err)
	}
}
