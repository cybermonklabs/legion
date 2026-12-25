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

func TestOwedReplayChecksTheSchemaAfterTheFinalGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path string
		refused    bool
	}{
		{"newly_usable_user_schema", `"$user", public`, true},
		{"explicit_public", "public", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			adminURL := adminDatabaseURL(t)
			roleAdmin, err := pgx.Connect(ctx, adminURL.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = roleAdmin.Close(context.Background()) })
			role := "ib_replay_" + randomDatabaseSuffix(t)
			quoted := pgx.Identifier{role}.Sanitize()
			password := "fixture_" + randomDatabaseSuffix(t)
			if _, err := roleAdmin.Exec(ctx, "create role "+quoted+" login password '"+password+"'"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := roleAdmin.Exec(context.Background(), "drop role "+quoted); err != nil {
					t.Errorf("drop isolated role %s: %v", role, err)
				}
			})
			if _, err := roleAdmin.Exec(ctx, "grant "+quoted+" to current_user with set true, inherit true"); err != nil {
				t.Fatal(err)
			}
			database, databaseURL := openStepTestStore(t)
			if _, err := database.Pool.Exec(ctx, "grant usage, create on schema public to "+quoted+
				"; create table public.t (k integer); insert into public.t values (1), (2); alter table public.t owner to "+quoted+
				"; create schema "+quoted+" authorization "+quoted+
				"; create table "+quoted+".t (k integer); insert into "+quoted+".t select generate_series(1, 20000); alter table "+quoted+".t owner to "+quoted); err != nil {
				t.Fatalf("stage the public and hidden tables: %v", err)
			}
			var publicBytes, hiddenBytes int64
			if err := database.Pool.QueryRow(ctx, "select pg_total_relation_size('public.t'), pg_total_relation_size($1::regclass)", quoted+".t").Scan(&publicBytes, &hiddenBytes); err != nil {
				t.Fatal(err)
			}
			if hiddenBytes <= publicBytes {
				t.Fatalf("hidden table is %d bytes, want larger than public.t (%d bytes)", hiddenBytes, publicBytes)
			}
			if _, err := database.Pool.Exec(ctx, "revoke all on schema "+quoted+" from public; revoke usage on schema "+quoted+" from "+quoted); err != nil {
				t.Fatalf("revoke initial usage on %s: %v", role, err)
			}
			parsed, err := url.Parse(databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			parsed.User = url.UserPassword(role, password)
			runnerURL := testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(tc.path))
			runner, err := Open(ctx, runnerURL, WithLargeTableBytes(1))
			if err != nil {
				t.Fatal(err)
			}
			withTestDeadline(t, runner)
			t.Cleanup(runner.Pool.Close)
			runner.migrations = loadSet(t, map[string]string{
				"0001_t_k.up.sql":   markedSQL("t_k", "t (k)"),
				"0002_grant.up.sql": "grant usage on schema " + quoted + " to public",
			})
			if err := runner.Migrate(ctx); err != nil {
				t.Fatalf("record the owed build and apply the final grant: %v", err)
			}
			if got := recordedVersions(t, database); !slices.Equal(got, []int{1, 2}) {
				t.Fatalf("recorded versions = %v, want [1 2]", got)
			}
			if got := owedNames(t, runner); !slices.Equal(got, []string{"public.t_k"}) {
				t.Fatalf("owed indexes = %v, want [public.t_k]", got)
			}
			built, buildErr := runner.BuildOwedIndexes(ctx, nil, nil)
			var targets []string
			if err := database.Pool.QueryRow(ctx, `select array(select n.nspname from pg_index i
				join pg_class c on c.oid = i.indexrelid join pg_class tab on tab.oid = i.indrelid
				join pg_namespace n on n.oid = tab.relnamespace where c.relname = 't_k' order by n.nspname)`).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				if buildErr == nil || !strings.Contains(buildErr.Error(), role) || !strings.Contains(buildErr.Error(), "search_path=public") || len(built) != 0 {
					t.Errorf("BuildOwedIndexes = %v, %v; want a schema refusal and nothing built", built, buildErr)
				}
				if len(targets) != 0 {
					t.Errorf("t_k was built on schemas %v after the grant, want no build", targets)
				}
				if got := declaredNames(t, runner); !slices.Equal(got, []string{"public.t_k"}) {
					t.Errorf("declared indexes after refusal = %v, want [public.t_k]", got)
				}
			} else if buildErr != nil || !slices.Equal(built, []string{"public.t_k"}) || !slices.Equal(targets, []string{"public"}) {
				t.Errorf("BuildOwedIndexes = %v, %v; target schemas %v, want [public.t_k] on public alone", built, buildErr, targets)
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
