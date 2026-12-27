package store

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The job's and the check's reads name public's tables, so tables of the same names in a schema
// ahead of public on the search_path change nothing: through ib_shadow, OwedIndexes and
// DeclaredIndexes read t_k alone, the read deletes public's row of the retired issues_in_flight,
// and ib_shadow's row of that name stays.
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
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_k"}) {
		t.Fatalf("the next round = %v, %v; want [public.t_k]", built, err)
	}
	if oid, valid, found := indexValidity(t, database, "t_k"); !found || !valid || oid == leftover {
		t.Errorf("the next round left oid %d, valid %t, found %t; want a rebuilt valid index, not %d", oid, valid, found, leftover)
	}
}

func TestOwedDropRechecksOrdinaryDeferralsAtItsFinalRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, why string
		start     func(*testing.T, *Store) func()
	}{
		{"search_build", "SearchIndexLockKey", func(t *testing.T, store *Store) func() {
			return holdKey(t, store, SearchIndexLockKey, false)
		}},
		{"partial_build", "partial or expression index", func(t *testing.T, store *Store) func() {
			fillScanned(t, store)
			_, end := startPartialScan(t, store, "scanned", "id")
			return end
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			answered := startBuildOwedIndexes(ctx, store, nil, nil)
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
			if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, []string{"public.t_k"}) {
				t.Fatalf("the round after the deferral ended = %v, %v; want [public.t_k]", built, err)
			}
		})
	}
}

func TestFailedOwedCleanupStillRechecksBuildProgressAtItsFinalRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 4000)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leftover := leaveInvalidIndex(t, database, "t_k", "t", "k")
	free := holdKey(t, database, SearchIndexLockKey, false)
	defer free()
	gate := owedFinalDropGate()
	store := owedStoreAtBoundary(t, database, gate)
	defer gate.open()
	alone := func(index string) bool { return index == "public.t_k" }
	answered := startBuildOwedIndexes(ctx, store, alone, nil)
	testwait.Receive(t, "the failed build cleanup's final state read", gate.arrived)
	_, endBuild := startPartialScan(t, database, "t", "k")
	end := sync.OnceFunc(endBuild)
	defer end()
	gate.open()
	got := testwait.Receive(t, "the failed build cleanup to defer to the late build", answered)
	requireDeferred(t, got.built, got.err, "an index build of public.t is in progress")
	if oid, valid, found := indexValidity(t, database, "t_k"); !found || valid || oid != leftover {
		t.Fatalf("t_k is oid %d, valid %t, found %t; want the failed INVALID index %d untouched beside a build", oid, valid, found, leftover)
	}
	end()
	if built, err := store.BuildOwedIndexes(ctx, alone, nil); err != nil || len(built) != 0 {
		t.Fatalf("failed build cleanup with only the search key held = %v, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, database, "t_k"); found {
		t.Error("the failed index still stands after the other build ended, want it dropped despite the search key")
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
