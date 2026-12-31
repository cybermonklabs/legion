//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// heldStore is a store on an empty database whose step records every marked build of its set as
// owed, whatever its table's size: the size it reads for each is past the bound. extra, where it is
// not nil, joins the embedded set as WithExtraMigrations' files do.
func heldStore(t *testing.T, extra fstest.MapFS) *Store {
	t.Helper()
	store := openEmptyTestStore(t)
	store.largeTableBytes = -1
	if extra != nil {
		set, err := extendedMigrations(extra)
		if err != nil {
			t.Fatalf("join the extra migrations: %v", err)
		}
		store.migrations = set
	}
	return store
}

// buildOwedSet runs the job until a call builds nothing, as a process's job does, each call
// leaving alone the indexes whose build failed for good before, and answers those failures.
func buildOwedSet(t *testing.T, store *Store) map[IndexName]SQLState {
	t.Helper()
	failed := map[IndexName]SQLState{}
	leftAlone := func(index IndexName) bool { _, ok := failed[index]; return ok }
	for {
		built, err := store.BuildOwedIndexes(context.Background(), leftAlone, nil)
		var failure *IndexBuildFailure
		switch {
		case errors.As(err, &failure):
			if _, again := failed[failure.Index]; again {
				t.Fatalf("the job failed %s again after it failed for good: %v", failure.Index, err)
			}
			failed[failure.Index] = failure.SQLState
		case err != nil:
			t.Fatalf("BuildOwedIndexes answered %q, %v", built, err)
		case len(built) == 0:
			return failed
		}
	}
}

// An empty database migrated through the embedded set starts from
// the set's baseline, and its step records every marked build that the baseline does not cover as
// owed, with no exception: each migration applies with those indexes not built, so no later
// migration relies on one. The owed set is exactly the owable indexes whose versions the newest
// baseline does not cover, and the job then builds the whole of it: no build fails, the owed set is empty, and each
// of its indexes is valid, so no later migration took a table or a column that a build names. A
// second empty database, migrated with the step building every marked build, ends with the owed set
// empty, so no later migration dropped a marked build's index without retiring it. The negative
// controls are TestALaterMigrationThatReliesOnAHeldBuildFails's.
func TestTheEmbeddedSetAppliesWithItsMarkedBuildsOwed(t *testing.T) {
	t.Parallel()
	phase := storeCasePhases(t)
	var subtestsReady time.Time
	ctx := context.Background()
	t.Run("held back", func(t *testing.T) {
		t.Parallel()
		storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
		phase := storeCasePhases(t)
		store := heldStore(t, nil)
		phase("open-empty-store")
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the embedded set from empty with each marked build held back: %v", err)
		}
		phase("migrate-with-builds-held")
		set, err := store.migrationSet()
		if err != nil {
			t.Fatal(err)
		}
		var baseline pgmigrate.Migration
		for _, migration := range set {
			if migration.Baseline != nil && migration.Version > baseline.Version {
				baseline = migration
			}
		}
		if baseline.Baseline == nil {
			t.Fatal("the embedded set holds no baseline")
		}
		covered := map[int]bool{}
		for _, cover := range baseline.Baseline.Covers {
			covered[cover.Version] = true
		}
		owable, err := store.OwableIndexes()
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, index := range owable {
			if !covered[index.Version] {
				want = append(want, index.Name().String())
			}
		}
		owed := owedNames(t, store)
		if len(owed) == 0 || !slices.Equal(owed, want) {
			t.Fatalf("the held-back run owes %v; want each marked build that the baseline %d does not cover, %v", owed, baseline.Version, want)
		}
		t.Logf("held back %d marked builds that the baseline %d does not cover", len(owed), baseline.Version)
		phase("check-exact-owed-set")
		if failed := buildOwedSet(t, store); len(failed) != 0 {
			t.Errorf("the job's builds of the owed set failed: %v", failed)
		}
		phase("build-owed-indexes")
		if left := owedNames(t, store); len(left) != 0 {
			t.Errorf("once the job built the owed set, it owes %v; want none", left)
		}
		for _, name := range owed {
			if _, valid, found := indexValidity(t, store, strings.TrimPrefix(name, "public.")); !found || !valid {
				t.Errorf("%s found %t, valid %t once the job built the owed set; want it valid", name, found, valid)
			}
		}
		phase("verify-owed-set-empty-and-every-index-valid")
	})
	t.Run("built in the step", func(t *testing.T) {
		t.Parallel()
		storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
		phase := storeCasePhases(t)
		store := openEmptyTestStore(t)
		phase("open-empty-store")
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the embedded set from empty: %v", err)
		}
		phase("migrate-with-builds-in-step")
		if owed := owedNames(t, store); len(owed) != 0 {
			t.Errorf("a database whose step built every marked build owes %v; want none", owed)
		}
		phase("verify-no-owed-index")
	})
	subtestsReady = time.Now()
	phase("register-subtests")
}

// Each case adds to the embedded set a marked build of ib_held_k on a
// table of rows, which the test above holds back, and then one more migration. Held back, a later
// alter index … set of ib_held_k fails to apply (SQLSTATE 42P01), and so does a foreign key on its
// key where the build is unique (42830); after a drop of the column the build names, the job's
// build fails (42703); and a write whose on conflict targets the unique ib_held_k, not built, fails
// with 42P10. Built in the step, a later drop of ib_held_k through if exists, without its
// retirement, leaves the owed set holding it.
func TestALaterMigrationThatReliesOnAHeldBuildFails(t *testing.T) {
	t.Parallel()
	phase := storeCasePhases(t)
	var subtestsReady time.Time
	ctx := context.Background()
	const tables = "create table ib_held (k integer, n integer); insert into ib_held select g, g from generate_series(1, 10) g; create table ib_ref (k integer)"
	plain := markedSQL("ib_held_k", "ib_held (k)")
	unique := "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_held_k on ib_held (k);"
	extra := func(build, later string) fstest.MapFS {
		return fstest.MapFS{
			"29991231000001_ib_held.up.sql":   {Data: []byte(tables)},
			"29991231000002_ib_held_k.up.sql": {Data: []byte(build)},
			"29991231000003_later.up.sql":     {Data: []byte(later)},
		}
	}
	for _, row := range []struct {
		name, build, later, state string
	}{
		{"an alter index set of the held index", plain, "alter index ib_held_k set (fillfactor = 70)", pgerrcode.UndefinedTable},
		{"a foreign key on the held unique build's key", unique, "alter table ib_ref add constraint ib_ref_k foreign key (k) references ib_held (k)", pgerrcode.InvalidForeignKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
			phase := storeCasePhases(t)
			store := heldStore(t, extra(row.build, row.later))
			phase("open-empty-store-and-extend-migrations")
			err := store.Migrate(ctx)
			phase("migrate-and-read-refusal")
			if !ReadSQLState(err).Is(row.state) || !strings.Contains(err.Error(), "apply migration 29991231000003:") {
				t.Fatalf("migrate answered %v; want the later migration to fail with SQLSTATE %s", err, row.state)
			}
			phase("verify-exact-refusal")
		})
	}
	t.Run("a drop of a column the build names", func(t *testing.T) {
		t.Parallel()
		storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
		phase := storeCasePhases(t)
		store := heldStore(t, extra(plain, "alter table ib_held drop column k"))
		phase("open-empty-store-and-extend-migrations")
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		phase("migrate-with-column-drop")
		if failed := buildOwedSet(t, store); len(failed) != 1 || !failed[IndexName{"public", "ib_held_k"}].Is(pgerrcode.UndefinedColumn) {
			t.Errorf("the job's failures were %v; want ib_held_k's alone, with SQLSTATE 42703", failed)
		}
		phase("build-owed-indexes-and-check-error")
	})
	t.Run("an on conflict on the held unique build's key", func(t *testing.T) {
		t.Parallel()
		storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
		phase := storeCasePhases(t)
		store := heldStore(t, extra(unique, "select 1"))
		phase("open-empty-store-and-extend-migrations")
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		phase("migrate-with-build-held")
		_, err := store.Pool.Exec(ctx, "insert into ib_held (k, n) values (1, 1) on conflict (k) do nothing")
		if !ReadSQLState(err).Is(pgerrcode.InvalidColumnReference) {
			t.Errorf("the write on conflict (k) answered %v; want SQLSTATE 42P10 while ib_held_k is not built", err)
		}
		phase("check-on-conflict-refusal")
	})
	t.Run("a drop of the index without its retirement", func(t *testing.T) {
		t.Parallel()
		storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
		phase := storeCasePhases(t)
		store := openEmptyTestStore(t)
		set, err := extendedMigrations(extra(plain, "drop index if exists ib_held_k"))
		if err != nil {
			t.Fatal(err)
		}
		store.migrations = set
		phase("open-empty-store-and-extend-migrations")
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		phase("migrate-with-index-drop")
		if owed := owedNames(t, store); !slices.Contains(owed, "public.ib_held_k") {
			t.Errorf("after the drop of ib_held_k without its retirement the owed set is %v; want it to hold public.ib_held_k", owed)
		}
		phase("verify-index-still-owed")
	})
	subtestsReady = time.Now()
	phase("register-subtests")
}

func TestOneShippedIndexBuildIsNeverOwed(t *testing.T) {
	t.Parallel()
	store := &Store{}
	owable, err := store.OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	var never []string
	for _, migration := range shippedMigrations(t) {
		build, ok := pgmigrate.ReadConcurrentIndexBuild(migration.SQL)
		if !migration.NonTransactional || !ok || store.retires(IndexName{cmp.Or(build.Schema, migrationSchema), build.Index}) {
			continue
		}
		if !slices.ContainsFunc(owable, func(index OwableIndex) bool { return index.Version == migration.Version }) {
			never = append(never, migration.Name)
		}
	}
	if want := []string{"20261229000827_pull_request_heads_one_row.up.sql"}; !slices.Equal(never, want) {
		t.Errorf("the step builds %v at any size of their tables, so the release waits for each; want %v alone: "+
			"no later migration gets this exception, so ship the code that needs its index one release later; one more name changes a rule that a person approved and needs a person's approval first", never, want)
	}
}

func TestABuildItsReleaseReliesOnIsNeverOwed(t *testing.T) {
	t.Parallel()
	const version, index = 20261229000827, "pull_request_heads_one_row"
	ctx := context.Background()
	shipped := shippedMigrations(t)
	at := slices.IndexFunc(shipped, func(m pgmigrate.Migration) bool { return m.Version == version })
	if at < 1 {
		t.Fatalf("the shipped set holds no migration %d after another", version)
	}
	open := func(t *testing.T) *Store {
		t.Helper()
		return openMigratedTestStore(t, shipped[at-1].Version)
	}
	requireBuilt := func(t *testing.T, store *Store) uint32 {
		t.Helper()
		if err := store.migrateThrough(ctx, migrationFiles, version); err != nil {
			t.Fatalf("the run through %d: %v", version, err)
		}
		oid, valid, found := indexValidity(t, store, index)
		if !found || !valid {
			t.Errorf("after the run %s found %t, valid %t; want the step's valid index", index, found, valid)
		}
		if !slices.Contains(recordedVersions(t, store), version) {
			t.Errorf("the run that built %s did not record version %d", index, version)
		}
		if owed, declared := owedNames(t, store), declaredNames(t, store); slices.Contains(owed, "public."+index) || slices.Contains(declared, "public."+index) {
			t.Errorf("the run owes %v and declares %v; want %s in neither", owed, declared, index)
		}
		for _, action := range []string{"nothing", "update set head_sha = excluded.head_sha"} {
			if _, err := store.Pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, state)
				values ('acme/Widgets', 7, 'b', 'open') on conflict (lower(repo), number) do `+action); err != nil {
				t.Errorf("an insert that does %s on the conflict target of %s: %v", action, index, err)
			}
		}
		return oid
	}
	t.Run("a table past the bound", func(t *testing.T) {
		t.Parallel()
		store := open(t)
		store.budget = SmallIndexBuildBudget
		for _, statement := range []string{
			"alter table pull_request_heads alter column title set storage external",
			`insert into pull_request_heads (repo, number, head_sha, state, title)
				select 'acme/wide', n, 'a', 'open', repeat('x', 1024 * 1024) from generate_series(1, 65) n`,
		} {
			if _, err := store.Pool.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if bytes, _, err := tableSize(ctx, store.Pool, "pull_request_heads"); err != nil || bytes <= store.LargeTableBytes() {
			t.Fatalf("pull_request_heads holds %d bytes, error %v; want more than the bound, %d", bytes, err, store.LargeTableBytes())
		}
		requireBuilt(t, store)
	})
	t.Run("a large table and a spent budget", func(t *testing.T) {
		t.Parallel()
		store := open(t)
		store.largeTableBytes = -1
		store.budget = time.Nanosecond
		requireBuilt(t, store)
	})
	t.Run("the leftover of a failed build", func(t *testing.T) {
		t.Parallel()
		store := open(t)
		store.budget = SmallIndexBuildBudget
		if _, err := store.Pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, state)
			values ('Acme/Widgets', 7, 'a', 'open'), ('acme/widgets', 7, 'a', 'open')`); err != nil {
			t.Fatalf("store one pull request in two spellings: %v", err)
		}
		if err := store.migrateThrough(ctx, migrationFiles, version); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
			t.Fatalf("the run over two spellings = %v; want the build's unique violation", err)
		}
		if slices.Contains(recordedVersions(t, store), version) {
			t.Fatalf("the failed run recorded version %d", version)
		}
		leftover, valid, found := indexValidity(t, store, index)
		if !found || valid {
			t.Fatalf("after the failed run %s found %t, valid %t; want an INVALID leftover", index, found, valid)
		}
		if _, err := store.Pool.Exec(ctx, "delete from pull_request_heads where repo = 'acme/widgets'"); err != nil {
			t.Fatal(err)
		}
		if built := requireBuilt(t, store); built == leftover {
			t.Errorf("the second run kept the leftover %d", leftover)
		}
	})
}
