package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOwedReplayChecksTheSchemaAfterTheFinalGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path string
		afterFirst bool
	}{
		{"before_acquisition", `"$user", public`, false},
		{"between_builds", `"$user", public`, true},
		{"explicit_public_before_acquisition", "public", false},
		{"explicit_public_between_builds", "public", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			runner, database, schema := schemaBoundaryStore(t, tc.path)
			runner.largeTableBytes = 1
			runner.migrations = loadSet(t, map[string]string{
				"0001_t_k.up.sql":      markedSQL("t_k", "t (k)"),
				"0002_t_k_next.up.sql": markedSQL("t_k_next", "t (k)"),
			})
			if err := runner.Migrate(ctx); err != nil {
				t.Fatalf("record the two owed builds: %v", err)
			}
			if got := recordedVersions(t, database); !slices.Equal(got, []int{1, 2}) {
				t.Fatalf("recorded versions = %v, want [1 2]", got)
			}
			if got := owedNames(t, runner); !slices.Equal(got, []string{"public.t_k", "public.t_k_next"}) {
				t.Fatalf("owed indexes = %v, want [public.t_k public.t_k_next]", got)
			}
			grant := "grant usage on schema " + pgx.Identifier{schema}.Sanitize() + " to public"
			var backends []uint32
			if tc.afterFirst {
				runner.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
					backends = append(backends, conn.PgConn().PID())
					if len(backends) != 1 {
						return nil
					}
					if _, err := database.Pool.Exec(ctx, grant); err != nil {
						return err
					}
					_, err := conn.Exec(ctx, "set search_path = public")
					return err
				}
			} else if _, err := database.Pool.Exec(ctx, grant); err != nil {
				t.Fatal(err)
			}
			built, buildErr := runner.BuildOwedIndexes(ctx, nil, nil)
			var targets []string
			if err := database.Pool.QueryRow(ctx, `select array(select n.nspname || '.' || c.relname from pg_index i
				join pg_class c on c.oid = i.indexrelid join pg_class tab on tab.oid = i.indrelid
				join pg_namespace n on n.oid = tab.relnamespace
				where c.relname in ('t_k', 't_k_next') order by n.nspname, c.relname)`).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			refused := tc.path != "public"
			want := []string{"public.t_k", "public.t_k_next"}
			if refused {
				want = nil
				if tc.afterFirst {
					want = []string{"public.t_k"}
				}
				if buildErr == nil || !strings.Contains(buildErr.Error(), schema) || !strings.Contains(buildErr.Error(), "search_path=public") {
					t.Errorf("BuildOwedIndexes = %v, %v; want a refusal of schema %s", built, buildErr, schema)
				}
				declarations := []string{"public.t_k", "public.t_k_next"}
				if tc.afterFirst {
					declarations = declarations[1:]
				}
				if got := declaredNames(t, runner); !slices.Equal(got, declarations) {
					t.Errorf("unbuilt declared indexes after refusal = %v, want %v", got, declarations)
				}
				var recorded []string
				if err := database.Pool.QueryRow(ctx, "select array(select index_name from public.index_build_declarations order by version)").Scan(&recorded); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(recorded, []string{"t_k", "t_k_next"}) {
					t.Errorf("declaration rows after refusal = %v, want both rows retained", recorded)
				}
			} else if buildErr != nil {
				t.Errorf("explicit public control: %v", buildErr)
			}
			if !slices.Equal(built, want) || !slices.Equal(targets, want) {
				t.Errorf("built=%v target indexes=%v, want %v on public alone", built, targets, want)
			}
			if tc.afterFirst {
				if len(backends) != len(want) {
					t.Errorf("completed builds' backends=%v, want %d completions", backends, len(want))
				}
				for i, pid := range backends {
					if i > 0 && pid != backends[0] {
						t.Errorf("round used backends %v, want one pinned session", backends)
					}
				}
			}
			probe := connectForTest(t, ctx, database)
			var granted bool
			if err := probe.QueryRow(ctx, "select pg_try_advisory_lock($1)", OwedIndexLockKey).Scan(&granted); err != nil || !granted {
				t.Fatalf("take the job's key after its return = %t, %v; want it freed", granted, err)
			}
			if _, err := probe.Exec(ctx, "select pg_advisory_unlock_all()"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSearchReplayChecksTheSchemaBetweenBuilds(t *testing.T) {
	t.Parallel()
	for _, path := range []string{`"$user", public`, "public"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			runner, database, schema := schemaBoundaryStore(t, path)
			quoted := pgx.Identifier{schema}.Sanitize()
			if _, err := database.Pool.Exec(ctx, "create table public.search_items (k integer); "+
				"insert into public.search_items values (1), (2); alter table public.search_items owner to "+quoted+
				"; create table "+quoted+".search_items (k integer); "+
				"insert into "+quoted+".search_items values (3), (4); alter table "+quoted+".search_items owner to "+quoted); err != nil {
				t.Fatal(err)
			}
			gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
				if !strings.Contains(data.SQL, "set_config") {
					return false
				}
				for _, arg := range data.Args {
					if value, ok := arg.(string); ok && value == "search_path" {
						return true
					}
				}
				return false
			})
			store := owedStoreAtBoundary(t, runner, gate)
			defer gate.open()
			answered := make(chan buildAnswer, 1)
			go func() {
				built, err := store.buildSearchIndexes(ctx, []SearchIndex{
					{"schema_search_first", "create index concurrently if not exists schema_search_first on search_items (k)"},
					{"schema_search_second", "create index concurrently if not exists schema_search_second on search_items (k)"},
				})
				answered <- buildAnswer{built: built, err: err}
			}()
			testwait.Receive(t, "the first search build's settings restore", gate.arrived)
			if _, err := database.Pool.Exec(ctx, "grant usage on schema "+quoted+" to public"); err != nil {
				t.Fatal(err)
			}
			gate.open()
			got := testwait.Receive(t, "the next search build's schema check", answered)
			wantBuilt := []string{"schema_search_first", "schema_search_second"}
			wantTargets := []string{"public.schema_search_first", "public.schema_search_second"}
			if path != "public" {
				wantBuilt, wantTargets = wantBuilt[:1], wantTargets[:1]
				if got.err == nil || !strings.Contains(got.err.Error(), schema) || !strings.Contains(got.err.Error(), "search_path=public") {
					t.Errorf("buildSearchIndexes = %v, %v; want a refusal of schema %s", got.built, got.err, schema)
				}
			} else if got.err != nil {
				t.Errorf("explicit public control: %v", got.err)
			}
			var targets []string
			if err := database.Pool.QueryRow(ctx, `select array(select n.nspname || '.' || c.relname
				from pg_class c join pg_namespace n on n.oid = c.relnamespace
				where c.relname in ('schema_search_first', 'schema_search_second') order by n.nspname, c.relname)`).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.built, wantBuilt) || !slices.Equal(targets, wantTargets) {
				t.Errorf("built=%v target indexes=%v, want %v and %v", got.built, targets, wantBuilt, wantTargets)
			}
		})
	}
}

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
			values (99, 'public', 'gone', 'unrelated', false, now());
		insert into public.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
			values (100, 'public', 'gone', 'stale', false, now())`); err != nil {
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
	var unrelated int
	if err := database.Pool.QueryRow(ctx, "select count(*) from ib_shadow.index_build_declarations where index_name = 'unrelated'").Scan(&unrelated); err != nil {
		t.Fatal(err)
	}
	if unrelated != 1 {
		t.Errorf("shadow declarations retained %d unrelated rows, want 1", unrelated)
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
		{"migration_run", "MigrationRunLockKey", func(t *testing.T, store *Store) func() {
			return holdKey(t, store, MigrationRunLockKey, true)
		}},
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
	free := holdKey(t, database, MigrationRunLockKey, true)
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
		t.Fatalf("failed build cleanup with only the run key held = %v, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, database, "t_k"); found {
		t.Error("the failed index still stands after the other build ended, want it dropped despite the run key")
	}
}
