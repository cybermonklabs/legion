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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const retiredGraph = "public.embeddings_cosine"

var perKindGraphs = []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}

type embeddingsIndex struct {
	oid                uint32
	method             string
	valid, ready, live bool
}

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

func requireRetiredGraphStands(t *testing.T, store *Store, when string) embeddingsIndex {
	t.Helper()
	indexes := embeddingsIndexes(t, store)
	graph, found := indexes["embeddings_cosine"]
	if !found || graph.method != "hnsw" || !graph.valid || !graph.ready || !graph.live {
		t.Fatalf("%s: the indexes of embeddings are %+v; want embeddings_cosine among them, an HNSW index valid, ready and live", when, indexes)
	}
	return graph
}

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

var narrowIndexes = []string{"public.user_threads_unread", "public.user_threads_dismissed", "public.issues_rank_order"}

var recordIndexes = []string{"public.delivery_run_jobs_named", "public.delivery_run_jobs_failing", "public.delivery_pull_requests_search_keys", "public.delivery_changes_ref"}

var repeatKeyIndexes = []string{"public.graph_tuples_once", "public.graph_tuples_value_once"}

func withReplacedIndexes(names ...string) []string {
	return slices.Concat(names, recordIndexes, narrowIndexes, repeatKeyIndexes)
}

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

var listedRetiredIndexes = append(slices.Concat([]string{retiredGraph, "public.embeddings_window_embedded", "public.embeddings_window_unembedded", "public.delivery_run_jobs_failed"},
	recordIndexes, []string{"public.issues_in_flight"}, narrowIndexes, repeatKeyIndexes),
	"public.embeddings_pending", "public.embeddings_window_unembedded_since", "public.embeddings_window_embedded_since", "public.embeddings_dead_model")

func TestIndexRetiredAnswersForTheAllKindGraphAlone(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"public.embeddings_cosine_issue", "public.embeddings_cosine_ask_part", "public.embeddings_cosine_message_block",
		"public.embeddings_cosine_ccnew", "public.embeddings_cosine_ccold", "embeddings_cosine", `"public"."embeddings_cosine"`, "",
		"public.user_threads_unread_covering", "public.user_threads_dismissed_covering", "public.issues_rank_list_order", "public.graph_tuples_repeat_key",
	} {
		if IndexRetired(name) {
			t.Errorf("IndexRetired(%q) = true; want false", name)
		}
	}
	want := slices.Clone(listedRetiredIndexes)
	listed := RetiredIndexes()
	if !slices.Equal(listed, want) {
		t.Fatalf("RetiredIndexes() = %q; want %q", listed, want)
	}
	listed[0] = "public.embeddings_cosine_issue"
	if again := RetiredIndexes(); !slices.Equal(again, want) || IndexRetired("public.embeddings_cosine_issue") {
		t.Fatalf("after its caller changed the list it got, RetiredIndexes() = %q; want %q still", again, want)
	}
}

func TestABoundedIndexRetirementUnlockEndsOnItsClock(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), "drop index "+strings.Join(withReplacedIndexes(), ", ")); err != nil {
		t.Fatalf("remove the other retired indexes from the unlock test database: %v", err)
	}
	gate := &holdSearchIndexUnlock{started: make(chan context.Context, 1), release: make(chan struct{})}
	traced := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
	defer close(gate.release)
	fake := clocktest.New(time.Unix(0, 0))
	type answer struct {
		dropped []string
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		dropped, err := boundedCopy(traced, fake, time.Minute, 2*time.Minute).RetireIndexes(testwait.Context(t))
		done <- answer{dropped, err}
	}()
	unlock := testwait.Receive(t, "the retirement to send its advisory unlock", gate.started)
	armed := fake.Armed()
	if len(armed) != 1 {
		t.Fatalf("the retirement unlock has no single timeout on its clock: %v", armed)
	}
	cut := armed[0]
	fake.Set(cut.Add(-time.Nanosecond))
	if err := unlock.Err(); err != nil {
		t.Fatalf("the retirement unlock ended before its clock reached the cut: %v", err)
	}
	select {
	case got := <-done:
		t.Fatalf("the retirement returned before its unlock's cut: %q, %v", got.dropped, got.err)
	default:
	}
	fake.Set(cut)
	got := testwait.Receive(t, "the retirement to return its timed-out unlock", done)
	if !slices.Equal(got.dropped, []string{retiredGraph}) || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("the retirement answered %q, %v; want the retired graph and the returned unlock deadline", got.dropped, got.err)
	}
}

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
	want := withReplacedIndexes(retiredGraph)
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the key is free answered %q, %v; want %q", dropped, err, want)
	}
}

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
	if want := withReplacedIndexes(retiredGraph); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the maintenance ended answered %q, %v; want %q", dropped, err, want)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the later retirement")
}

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
	if want := withReplacedIndexes(retiredGraph); err != nil || !slices.Equal(retired, want) {
		t.Fatalf("RetireIndexes after the cut-short drop answered %q, %v; want %q", retired, err, want)
	}
	requireOnlyPerKindGraphs(t, store, before, nil, "after the retirement finished the drop")
}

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
	want := withReplacedIndexes(retiredGraph, "public.embeddings_cosine_ccnew", "public.embeddings_cosine_ccold")
	if err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes answered %q, %v; want %q", dropped, err, want)
	}
	requireOnlyPerKindGraphs(t, store, before, []string{"embeddings_cosine_issue_ccnew", "embeddings_cosine_ccold9", "embeddings_cosine_copy"}, "after the retirement")
}

func TestRetireIndexesLeavesAnIndexBuildInProgressAlone(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	want := withReplacedIndexes(retiredGraph)
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("the first RetireIndexes answered %q, %v; want %q", dropped, err, want)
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

type heldBuild struct {
	pid     uint32
	built   chan error
	writing pgx.Tx
	started time.Time
}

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
	want := withReplacedIndexes(retiredGraph)
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want %q", dropped, err, want)
	}
}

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
// RetiredIndexes still lists the fixed names alone, since a partition's name is the database's. A
// store retires by the same answer, so it owes and declares no build of such a graph.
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
	for name, want := range map[string]bool{"meaning_vectors_p_labl_hnsw": true, MeaningGraphName("meaning_vectors_p_labl", "issue"): false} {
		if got := (&Store{}).retires(IndexName{Schema: "public", Index: name}); got != want {
			t.Errorf("a store retires %s %t, want %t", name, got, want)
		}
	}
	if listed := RetiredIndexes(); !slices.Equal(listed, listedRetiredIndexes) {
		t.Fatalf("RetiredIndexes() = %q; want %q", listed, listedRetiredIndexes)
	}
}

// RetireIndexes drops the graph of every kind that the release before built on each partition of
// meaning_vectors, found through pg_inherits by its exact name, and a leftover of a concurrent
// rebuild of it, and leaves the partition's graph of one kind standing. An index of that name on a
// table that is no partition of meaning_vectors stays too. It does so while the replacement of the
// two older repeat keys is owed: both stay, and the error names both. A second call drops nothing.
// Where one more index waits for a replacement that no build is declared for, no build ends the wait,
// and the error says so also where the next index waits behind a graph build.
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
	for _, statement := range []string{
		"drop index graph_tuples_repeat_key",
		"insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since) values (20261231003000, 'public', 'graph_tuples', 'graph_tuples_repeat_key', true, now()) on conflict do nothing",
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requireBothRepeatKeysWait := func(call string, dropped []string, err error, want ...string) {
		t.Helper()
		if !errors.Is(err, ErrIndexRetirementBehindBuild) || !slices.Equal(dropped, want) ||
			slices.ContainsFunc(repeatKeyIndexes, func(name string) bool { return !strings.Contains(err.Error(), name+" waits for its replacement") }) {
			t.Fatalf("%s answered %q, %v; want %q and ErrIndexRetirementBehindBuild naming each of %q", call, dropped, err, want, repeatKeyIndexes)
		}
	}
	dropped, err := store.RetireIndexes(ctx)
	requireBothRepeatKeysWait("RetireIndexes", dropped, err, slices.Concat([]string{retiredGraph}, recordIndexes, narrowIndexes,
		[]string{"public.meaning_vectors_p_labl_hnsw", "public.meaning_vectors_p_labl_hnsw_ccnew"})...)
	if got, want := standing("after the retirement"), []string{issueGraph, "meaning_vectors_p_lone_hnsw"}; !slices.Equal(got, want) {
		t.Fatalf("after the retirement the graphs are %q; want %q", got, want)
	}
	again, err := store.RetireIndexes(ctx)
	requireBothRepeatKeysWait("a second RetireIndexes", again, err)
	for _, statement := range []string{
		"drop index user_threads_unread_covering",
		"delete from index_build_declarations where index_name = 'user_threads_unread_covering'",
		"create index user_threads_unread on user_threads (login, replied_at desc, thread_id desc) where unread",
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if dropped, err := store.RetireIndexes(ctx); !errors.Is(err, ErrIndexRetirementDeferred) || errors.Is(err, ErrIndexRetirementBehindBuild) || len(dropped) != 0 {
		t.Fatalf("RetireIndexes with one more index, whose replacement no build brings, answered %q, %v; want nothing dropped and a deferral that no build ends", dropped, err)
	}
	if _, err := store.Pool.Exec(ctx, "create index user_threads_dismissed on user_threads (login, dismissed_at desc, thread_id desc) where dismissed_at is not null"); err != nil {
		t.Fatal(err)
	}
	if _, err := connectForTest(t, ctx, store).Exec(ctx, "select pg_advisory_lock($1)", MeaningGraphBuildsKey); err != nil {
		t.Fatal(err)
	}
	if dropped, err := store.RetireIndexes(ctx); !errors.Is(err, ErrIndexRetirementDeferred) || errors.Is(err, ErrIndexRetirementBehindBuild) || len(dropped) != 0 ||
		!strings.Contains(err.Error(), "public.user_threads_unread waits for its replacement") || !strings.Contains(err.Error(), "MeaningGraphBuildsKey") {
		t.Fatalf("RetireIndexes with that index waiting, and the next one behind a graph build, answered %q, %v; want nothing dropped and a deferral that no build ends, naming both", dropped, err)
	}
}

// A search build defers while the retirement holds its key, so it never waits for a retirement's
// queued drop: H holds SHARE UPDATE EXCLUSIVE on embeddings, as a vacuum does, and RetireIndexes'
// drop of embeddings_cosine queues behind it, holding its snapshot; BuildSearchIndexes's try of
// IndexRetirementLockKey is not granted, so it answers ErrIndexBuildDeferred naming
// IndexRetirementLockKey and leaves search_items_kind_written_at unbuilt, though that index's table
// is search_items, and once H commits and the retirement has dropped the graph, the next call builds
// it. The control is a search build that neither takes nor reads the retirement key: its last wait
// waits for the queued drop's snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestASearchBuildDefersToARetirementsQueuedDrop(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	requireRetiredGraphStands(t, store, "before the retirement")
	commit := lockTable(t, store, "embeddings", "share update exclusive")
	type answer struct {
		dropped []string
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		dropped, err := store.RetireIndexes(ctx)
		answered <- answer{dropped, err}
	}()
	testwait.UntilBeforeAnswer(t, "the retirement's drop of embeddings_cosine to queue behind H", "RetireIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%embeddings_cosine%' and `+lockwaittest.Waiting+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	requireTheSearchBuildDefers(t, ctx, store, "IndexRetirementLockKey")
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got, want := testwait.Receive(t, "the retirement's drop of embeddings_cosine", answered), withReplacedIndexes(retiredGraph); got.err != nil || !slices.Equal(got.dropped, want) {
		t.Fatalf("the retirement once H committed answered %q, %v; want %q", got.dropped, got.err, want)
	}
	requireTheSearchBuildBuilds(t, ctx, store)
}

// The retirement defers while a search build of a process of the release before this one holds its
// key, which that build holds alone (a search build of this release also takes
// IndexRetirementLockKey while it builds, and the retirement then finds its own key held), so it
// queues no drop whose snapshot that build's last wait would wait for: that build's statement of
// search_items_kind_written_at queues behind H's SHARE UPDATE EXCLUSIVE on search_items, holding
// SearchIndexLockKey; RetireIndexes then answers ErrIndexRetirementDeferred naming
// SearchIndexLockKey with nothing dropped and the graph as it was, and once H commits and that build
// has ended, the next retirement drops the graph. The control is a retirement that reads no search
// key, which drops the graph beside the queued search build.
func TestRetireIndexesDefersWhileAnEarlierReleasesSearchBuildHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	graph := requireRetiredGraphStands(t, store, "before the retirement")
	finish := queueABuildUnderKey(t, ctx, store, SearchIndexLockKey, "search_items", searchIndexNamed(t, "search_items_kind_written_at").Statement)
	dropped, err := store.RetireIndexes(ctx)
	if !errors.Is(err, ErrIndexRetirementDeferred) || !strings.Contains(err.Error(), "SearchIndexLockKey") || len(dropped) != 0 {
		t.Fatalf("RetireIndexes beside the queued search build answered %q, %v; want nothing dropped and ErrIndexRetirementDeferred naming SearchIndexLockKey", dropped, err)
	}
	t.Logf("the deferral: %v", err)
	if still := requireRetiredGraphStands(t, store, "after the deferred retirement"); still != graph {
		t.Fatalf("after the deferred retirement the graph is %+v; want it as it was, %+v", still, graph)
	}
	finish()
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, withReplacedIndexes(retiredGraph)) {
		t.Fatalf("RetireIndexes once the search build ended answered %q, %v; want %q", dropped, err, withReplacedIndexes(retiredGraph))
	}
}
