package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The overdue check's reads and the retirement's delete name public's tables, so tables of the same
// names in a schema ahead of public on the search_path change nothing: through ib_shadow,
// OwedIndexes and DeclaredIndexes read t_k alone, leaving out public's row of the retired
// issues_in_flight, RetireIndexes deletes that row, and ib_shadow's row of that name stays.
func TestOwedMetadataIgnoresShadowTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t values (1), (2)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	if _, err := database.Pool.Exec(ctx, `create schema ib_shadow;
		create table ib_shadow.schema_migrations (like public.schema_migrations including all);
		create table ib_shadow.index_build_declarations (like public.index_build_declarations including all);
		insert into ib_shadow.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
			values (99, 'public', 'issues', 'issues_in_flight', false, now());
		insert into public.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
			values (100, 'public', 'issues', 'issues_in_flight', false, now())`); err != nil {
		t.Fatal(err)
	}
	reader := openWithSearchPath(t, database, "ib_shadow,public")
	reader.migrations = database.migrations
	if got := owedNames(t, reader); !slices.Equal(got, []string{"public.t_k"}) {
		t.Errorf("OwedIndexes through shadow metadata = %v, want [public.t_k]", got)
	}
	if got := declaredNames(t, reader); !slices.Equal(got, []string{"public.t_k"}) {
		t.Errorf("DeclaredIndexes through shadow metadata = %v, want [public.t_k]", got)
	}
	if dropped, err := reader.RetireIndexes(ctx); err != nil || len(dropped) != 0 {
		t.Fatalf("RetireIndexes through shadow metadata answered %q, %v; want nothing dropped", dropped, err)
	}
	if got := declarations(t, database); !slices.Equal(got, []declaration{{Version: 2, Schema: "public", Table: "t", Index: "t_k", OwedSinceApplied: true}}) {
		t.Errorf("public declarations = %+v, want only the owed t_k declaration", got)
	}
	var shadowed int
	if err := database.Pool.QueryRow(ctx, "select count(*) from ib_shadow.index_build_declarations where index_name = 'issues_in_flight'").Scan(&shadowed); err != nil {
		t.Fatal(err)
	}
	if shadowed != 1 {
		t.Errorf("ib_shadow's declarations hold %d rows of issues_in_flight, want its 1 untouched", shadowed)
	}
}

type owedBoundaryGate struct {
	mu      sync.Mutex
	match   func(pgx.TraceQueryStartData) bool
	hit     bool
	arrived chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func newOwedBoundaryGate(match func(pgx.TraceQueryStartData) bool) *owedBoundaryGate {
	return &owedBoundaryGate{match: match, arrived: make(chan struct{}), resume: make(chan struct{})}
}

func owedFinalDropGate() *owedBoundaryGate {
	reads := 0
	return newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		if data.SQL != owedIndexStateSQL {
			return false
		}
		reads++
		return reads == 2
	})
}

func (g *owedBoundaryGate) open() { g.once.Do(func() { close(g.resume) }) }

func (g *owedBoundaryGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	hit := !g.hit && g.match(data)
	if hit {
		g.hit = true
	}
	g.mu.Unlock()
	if hit {
		close(g.arrived)
		select {
		case <-g.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*owedBoundaryGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func owedStoreAtBoundary(t *testing.T, database *Store, gate *owedBoundaryGate) *Store {
	t.Helper()
	store := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
	store.migrations = database.migrations
	return store
}

func TestOwedBuildDefersALeftoverThatArrivesAfterItsOuterRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t values (1), (2)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "coalesce(i.indrelid = to_regclass($1), false)")
	})
	store := owedStoreAtBoundary(t, database, gate)
	defer gate.open()
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	testwait.Receive(t, "the executor's authoritative leftover read", gate.arrived)
	leftover := leaveInvalidIndex(t, database, "t_k", "t", "k")
	gate.open()
	got := testwait.Receive(t, "the job to defer the newly arrived leftover", answered)
	requireDeferred(t, got.built, got.err, "public.t_k")
	if oid, valid, found := indexValidity(t, database, "t_k"); !found || valid || oid != leftover {
		t.Fatalf("t_k is oid %d, valid %t, found %t; want the late INVALID index %d untouched", oid, valid, found, leftover)
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("t_k")) {
		t.Fatalf("the next round = %v, %v; want [public.t_k]", built, err)
	}
	if oid, valid, found := indexValidity(t, database, "t_k"); !found || !valid || oid == leftover {
		t.Errorf("the next round left oid %d, valid %t, found %t; want a rebuilt valid index, not %d", oid, valid, found, leftover)
	}
}

// Each build reads again, right before its statement, whether another session builds a partial or
// expression index (pgmigrate.ExecOptions.Before, pgmigrate.IndexBuild.Before): S starts a partial
// build of scanned after the build's earlier read, while the executor's leftover read is held
// (owedBoundaryGate), so only the later read can see it. The job's build of t_k, the search build
// of search_items_kind_written_at and the meaning vector build of LABL's graph each answer
// ErrIndexBuildDeferred naming a partial or expression index and leave their index unbuilt; once S
// has ended, the next call builds it. The control is a build that reads only before the executor
// sets its session up, which sends its statement beside S and waits for S's scan in its last phase.
func TestEachBuildReadsAPartialBuildAgainRightBeforeItsStatement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, index string
		open        func(t *testing.T) *Store
		build       func(ctx context.Context, store *Store) ([]string, error)
	}{
		{"the job", "t_k", func(t *testing.T) *Store {
			database, _ := owedStore(t, map[string]string{
				"0001_t.up.sql":   "create table t (k integer); insert into t values (1), (2)",
				"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
			})
			return database
		}, func(ctx context.Context, store *Store) ([]string, error) {
			built, err := store.BuildOwedIndexes(ctx, nil, nil)
			var names []string
			for _, index := range built {
				names = append(names, index.Index)
			}
			return names, err
		}},
		{"the search build", "search_items_kind_written_at", func(t *testing.T) *Store {
			database := openTestStore(t)
			if _, err := database.Pool.Exec(context.Background(), "drop index search_items_kind_written_at"); err != nil {
				t.Fatal(err)
			}
			return database
		}, func(ctx context.Context, store *Store) ([]string, error) { return store.BuildSearchIndexes(ctx) }},
		{"the meaning vector build", "meaning_vectors_p_labl_hnsw", func(t *testing.T) *Store {
			database := openLabelTestStore(t)
			if err := database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(context.Background(), `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
				t.Fatal(err)
			}
			return database
		}, func(ctx context.Context, store *Store) ([]string, error) { return store.BuildMeaningVectorIndexes(ctx) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := row.open(t)
			fillScanned(t, database)
			gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
				return strings.Contains(data.SQL, "coalesce(i.indrelid = to_regclass($1), false)")
			})
			store := owedStoreAtBoundary(t, database, gate)
			defer gate.open()
			type answer struct {
				built []string
				err   error
			}
			answered := make(chan answer, 1)
			go func() {
				built, err := row.build(ctx, store)
				answered <- answer{built, err}
			}()
			testwait.Receive(t, "the executor's leftover read, after the build's earlier read", gate.arrived)
			_, end := startPartialScan(t, database, "scanned", "id")
			gate.open()
			got := testwait.Receive(t, "the build to answer beside S", answered)
			if !errors.Is(got.err, ErrIndexBuildDeferred) || !strings.Contains(got.err.Error(), "partial or expression index") || slices.Contains(got.built, row.index) {
				t.Fatalf("the build beside S answered %q, %v; want %s unbuilt and ErrIndexBuildDeferred naming a partial or expression index", got.built, got.err, row.index)
			}
			t.Logf("the deferral: %v", got.err)
			if _, _, found := indexValidity(t, database, row.index); found {
				t.Fatalf("%s stands after the deferred build, want no build started", row.index)
			}
			end()
			if built, err := row.build(ctx, store); err != nil || !slices.Contains(built, row.index) {
				t.Fatalf("the build once S ended answered %q, %v; want %s built", built, err, row.index)
			}
		})
	}
}

// A search build defers to the job once the job holds OwedIndexLockKey, so neither waits for the
// other's build: the job takes that key at its round's start, before it reads SearchIndexLockKey,
// and a search build reads it once it holds SearchIndexLockKey. The job's statement of a plain
// index, ib_t_k, queues behind H's SHARE UPDATE EXCLUSIVE on ib_t, holding its snapshot with no
// progress row; BuildSearchIndexesOn then answers ErrIndexBuildDeferred naming OwedIndexLockKey and
// leaves search_items_kind_written_at unbuilt, and once H commits and the job has built ib_t_k, the
// next call builds it. The control is a search build that reads no owed key: its last wait waits
// for the queued statement's snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestASearchBuildDefersToTheJobsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	if _, err := database.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	commit, answered := queueTheJobsBuild(t, ctx, database)
	built, err := database.BuildSearchIndexesOn(ctx, clock.Real(), 2*time.Second, time.Minute)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the search build beside the queued job answered %q, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	t.Logf("the deferral: %v", err)
	if _, _, found := indexValidity(t, database, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the deferred search build, want no build started")
	}
	requireTheJobBuilt(t, commit, answered)
	if built, err := database.BuildSearchIndexes(ctx); err != nil || !slices.Contains(built, "search_items_kind_written_at") {
		t.Fatalf("the search build once the job ended answered %q, %v; want search_items_kind_written_at built", built, err)
	}
}

// A search build defers while a session holds deferredIndexKey, under which a runner of the release
// before this one builds the index migrations it defers: that session's build of a plain index,
// ib_d_k, queues behind H's SHARE UPDATE EXCLUSIVE on ib_d, holding its snapshot with no progress
// row; BuildSearchIndexesOn then answers ErrIndexBuildDeferred naming INBOXIDX and leaves
// search_items_kind_written_at unbuilt, and once H commits and that build has ended, the next call
// builds it. The control is a search build that reads no deferred index key: its last wait waits
// for the queued statement's snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestASearchBuildDefersToAnEarlierReleasesQueuedDeferredBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	if _, err := database.Pool.Exec(ctx, `drop index search_items_kind_written_at;
		create table ib_d (k integer); insert into ib_d select generate_series(1, 100)`); err != nil {
		t.Fatal(err)
	}
	commit := lockTable(t, database, "ib_d", "share update exclusive")
	runner := connectForTest(t, ctx, database)
	if _, err := runner.Exec(ctx, "select pg_advisory_lock($1)", deferredIndexKey); err != nil {
		t.Fatalf("take the deferred index key on the earlier release's runner: %v", err)
	}
	built := startStatement(t, runner, database, "create index concurrently ib_d_k on ib_d (k)")
	testwait.UntilBeforeAnswer(t, "the earlier release's build of ib_d_k to queue behind H", "the build of ib_d_k", built, func() (struct{}, bool) {
		var queued bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks l
			where l.pid = $1 and l.locktype = 'relation' and not l.granted and l.relation = to_regclass('ib_d'))`, runner.PgConn().PID()).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	searched, err := database.BuildSearchIndexesOn(ctx, clock.Real(), 2*time.Second, time.Minute)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "INBOXIDX") || len(searched) != 0 {
		t.Fatalf("the search build beside the queued deferred build answered %q, %v; want nothing built and ErrIndexBuildDeferred naming INBOXIDX", searched, err)
	}
	t.Logf("the deferral: %v", err)
	if _, _, found := indexValidity(t, database, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the deferred search build, want no build started")
	}
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if err := testwait.Receive(t, "the earlier release's build of ib_d_k", built); err != nil {
		t.Fatalf("the build of ib_d_k once H committed: %v", err)
	}
	if _, err := runner.Exec(ctx, "select pg_advisory_unlock($1)", deferredIndexKey); err != nil {
		t.Fatalf("free the deferred index key: %v", err)
	}
	if searched, err := database.BuildSearchIndexes(ctx); err != nil || !slices.Contains(searched, "search_items_kind_written_at") {
		t.Fatalf("the search build once the deferred build ended answered %q, %v; want search_items_kind_written_at built", searched, err)
	}
}

// The drop of an owed index's INVALID leftover reads its state again right before its statement,
// and a search build's key, a meaning vector build's key or another session's partial build taken
// after the round's first read defers it, with the leftover preserved; the round after the
// deferral ends drops it. The drop of an index leftAlone names, in a round after the one whose
// build failed, takes the same deferrals: a search build's last wait would wait for its snapshot
// as for a build's. Its round after the deferral drops the leftover and builds nothing.
func TestOwedDropRechecksOrdinaryDeferralsAtItsFinalRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, why string
		start     func(*testing.T, *Store) func()
	}{
		{"search_build", "SearchIndexLockKey", func(t *testing.T, store *Store) func() {
			return holdKey(t, store, SearchIndexLockKey, false)
		}},
		{"meaning_vector_build", "MVECIDXB", func(t *testing.T, store *Store) func() {
			return holdKey(t, store, meaningVectorsIndexLockKey, false)
		}},
		{"partial_build", "partial or expression index", func(t *testing.T, store *Store) func() {
			fillScanned(t, store)
			_, end := startPartialScan(t, store, "scanned", "id")
			return end
		}},
	} {
		for _, leftAlone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/left_alone=%t", tc.name, leftAlone), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database, _ := owedStore(t, map[string]string{
					"0001_t.up.sql":   "create table t (k integer); insert into t values (1), (2)",
					"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
				})
				leftover := leaveInvalidIndex(t, database, "t_k", "t", "k")
				gate := owedFinalDropGate()
				store := owedStoreAtBoundary(t, database, gate)
				defer gate.open()
				var alone func(IndexName) bool
				want := publicIndexes("t_k")
				if leftAlone {
					alone = func(index IndexName) bool { return index == IndexName{"public", "t_k"} }
					want = nil
				}
				answered := startBuildOwedIndexes(ctx, store, alone, nil)
				testwait.Receive(t, "the explicit drop's final state read", gate.arrived)
				end := sync.OnceFunc(tc.start(t, database))
				defer end()
				gate.open()
				got := testwait.Receive(t, "the job to defer its drop after the state changed", answered)
				requireDeferred(t, got.built, got.err, tc.why)
				if oid, valid, found := indexValidity(t, database, "t_k"); !found || valid || oid != leftover {
					t.Fatalf("t_k is oid %d, valid %t, found %t; want the INVALID index %d preserved by the final read", oid, valid, found, leftover)
				}
				end()
				if built, err := store.BuildOwedIndexes(ctx, alone, nil); err != nil || !slices.Equal(built, want) {
					t.Fatalf("the round after the deferral ended = %v, %v; want %v", built, err, want)
				}
				if leftAlone {
					if _, _, found := indexValidity(t, database, "t_k"); found {
						t.Error("t_k stands after the round once the deferral ended, want its INVALID index dropped")
					}
				}
			})
		}
	}
}

// A round whose leftAlone names t_k, which failed in an earlier round and left its INVALID index,
// drops that index only once no build of t is in progress, by its final read too: a partial build
// of t that starts while the drop waits at its final read (owedFinalDropGate) defers it, with the
// index preserved. Once that build has ended, a search build's key defers the drop as well, since
// the search build's last wait would wait for the drop's snapshot; once the key is free, the round
// drops the index and builds nothing. The control is a drop of a left-alone index that reads only
// builds of its table, as the cleanup in the round of the failure does, which drops t_k under the
// search key.
func TestALeftAloneIndexsDropDefersToABuildOfItsTableAndToTheSearchKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 4000)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leftover := leaveInvalidIndex(t, database, "t_k", "t", "k")
	gate := owedFinalDropGate()
	store := owedStoreAtBoundary(t, database, gate)
	defer gate.open()
	alone := func(index IndexName) bool { return index == IndexName{"public", "t_k"} }
	answered := startBuildOwedIndexes(ctx, store, alone, nil)
	testwait.Receive(t, "the left-alone drop's final state read", gate.arrived)
	_, endBuild := startPartialScan(t, database, "t", "k")
	end := sync.OnceFunc(endBuild)
	defer end()
	gate.open()
	got := testwait.Receive(t, "the left-alone drop to defer to the late build", answered)
	requireDeferred(t, got.built, got.err, "an index build of public.t is in progress")
	if oid, valid, found := indexValidity(t, database, "t_k"); !found || valid || oid != leftover {
		t.Fatalf("t_k is oid %d, valid %t, found %t; want the failed INVALID index %d untouched beside a build", oid, valid, found, leftover)
	}
	end()
	free := sync.OnceFunc(holdKey(t, database, SearchIndexLockKey, false))
	defer free()
	built, err := store.BuildOwedIndexes(ctx, alone, nil)
	requireDeferred(t, built, err, "SearchIndexLockKey")
	if oid, _, found := indexValidity(t, database, "t_k"); !found || oid != leftover {
		t.Fatalf("t_k is oid %d, found %t after the round under the search key; want the INVALID index %d standing", oid, found, leftover)
	}
	free()
	if built, err := store.BuildOwedIndexes(ctx, alone, nil); err != nil || len(built) != 0 {
		t.Fatalf("the left-alone round once the search key was free = %v, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, database, "t_k"); found {
		t.Error("the failed index still stands after the search key was freed, want it dropped")
	}
}

// The drop's last check refuses a statement whose table resolves elsewhere, as the build's last
// check does: an INVALID t_k stands on public.t, where t_k is owed, and the job's search_path is
// ib_other,public. While the job's drop of t_k waits at its last check (owedFinalDropGate),
// ib_other.t is made with an INVALID ib_other.t_k, so the statement's unqualified t now resolves to
// ib_other.t. The call answers an *IndexBuildFailure of public.t_k on public.t with the zero
// SQLState, naming ib_other.t, and both INVALID indexes stand. The control is a last check with no
// refusal, which reads ib_other.t_k through the statement's table as the leftover and drops
// public.t_k.
func TestOwedDropRefusesATableItsLastCheckResolvesElsewhere(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t values (1), (2); create schema ib_other",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leaveInvalidIndex(t, database, "t_k", "t", "k")
	gate := owedFinalDropGate()
	store := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "ib_other,public"
		config.ConnConfig.Tracer = gate
	})
	store.migrations = database.migrations
	defer gate.open()
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	testwait.Receive(t, "the drop's last check", gate.arrived)
	if _, err := database.Pool.Exec(ctx, "create table ib_other.t (k integer); insert into ib_other.t values (1), (2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "create unique index concurrently t_k on ib_other.t ((k * 0))"); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("the unique build of ib_other.t_k over shared keys answered %v, want SQLSTATE 23505", err)
	}
	gate.open()
	got := testwait.Receive(t, "the job to answer after its drop's last check", answered)
	failure := requireFailure(t, got.err, IndexName{"public", "t_k"}, "public.t")
	if failure.SQLState != (SQLState{}) || !strings.Contains(got.err.Error(), "ib_other.t") {
		t.Errorf("the failure is %v with SQLState %+v; want the zero SQLState and ib_other.t named", got.err, failure.SQLState)
	}
	t.Logf("the failure: %v", got.err)
	for _, table := range []string{"public.t", "ib_other.t"} {
		if !invalidOn(t, database, "t_k", table) {
			t.Errorf("no INVALID t_k stands on %s after the call, want it as it was", table)
		}
	}
}

func openWithSearchPath(t *testing.T, database *Store, path string) *Store {
	t.Helper()
	parsed, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	store, err := Open(context.Background(), testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(path)))
	if err != nil {
		t.Fatalf("open a store whose connections name search_path %s: %v", path, err)
	}
	t.Cleanup(store.Pool.Close)
	return withTestDeadline(t, store)
}
