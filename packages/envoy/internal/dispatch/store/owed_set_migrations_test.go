//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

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
// controls are TestALaterMigrationThatReliesOnAHeldBuildFails's. A baseline can cover each marked
// build of the set, so the first database also gets one of the test's own after the set.
func TestTheEmbeddedSetAppliesWithItsMarkedBuildsOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("held back", func(t *testing.T) {
		t.Parallel()
		store := heldStore(t, fstest.MapFS{
			"29991231000001_ib_held.up.sql":   {Data: []byte("create table ib_held (k integer)")},
			"29991231000002_ib_held_k.up.sql": {Data: []byte(markedSQL("ib_held_k", "ib_held (k)"))},
		})
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the embedded set from empty with each marked build held back: %v", err)
		}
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
		if failed := buildOwedSet(t, store); len(failed) != 0 {
			t.Errorf("the job's builds of the owed set failed: %v", failed)
		}
		if left := owedNames(t, store); len(left) != 0 {
			t.Errorf("once the job built the owed set, it owes %v; want none", left)
		}
		for _, name := range owed {
			if _, valid, found := indexValidity(t, store, strings.TrimPrefix(name, "public.")); !found || !valid {
				t.Errorf("%s found %t, valid %t once the job built the owed set; want it valid", name, found, valid)
			}
		}
	})
	t.Run("built in the step", func(t *testing.T) {
		t.Parallel()
		store := openEmptyTestStore(t)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the embedded set from empty: %v", err)
		}
		if owed := owedNames(t, store); len(owed) != 0 {
			t.Errorf("a database whose step built every marked build owes %v; want none", owed)
		}
	})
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
			err := heldStore(t, extra(row.build, row.later)).Migrate(ctx)
			if !ReadSQLState(err).Is(row.state) || !strings.Contains(err.Error(), "apply migration 29991231000003:") {
				t.Fatalf("migrate answered %v; want the later migration to fail with SQLSTATE %s", err, row.state)
			}
		})
	}
	t.Run("a drop of a column the build names", func(t *testing.T) {
		t.Parallel()
		store := heldStore(t, extra(plain, "alter table ib_held drop column k"))
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		if failed := buildOwedSet(t, store); len(failed) != 1 || !failed[IndexName{"public", "ib_held_k"}].Is(pgerrcode.UndefinedColumn) {
			t.Errorf("the job's failures were %v; want ib_held_k's alone, with SQLSTATE 42703", failed)
		}
	})
	t.Run("an on conflict on the held unique build's key", func(t *testing.T) {
		t.Parallel()
		store := heldStore(t, extra(unique, "select 1"))
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		_, err := store.Pool.Exec(ctx, "insert into ib_held (k, n) values (1, 1) on conflict (k) do nothing")
		if !ReadSQLState(err).Is(pgerrcode.InvalidColumnReference) {
			t.Errorf("the write on conflict (k) answered %v; want SQLSTATE 42P10 while ib_held_k is not built", err)
		}
	})
	t.Run("a drop of the index without its retirement", func(t *testing.T) {
		t.Parallel()
		store := openEmptyTestStore(t)
		set, err := extendedMigrations(extra(plain, "drop index if exists ib_held_k"))
		if err != nil {
			t.Fatal(err)
		}
		store.migrations = set
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate answered %v; want nil", err)
		}
		if owed := owedNames(t, store); !slices.Contains(owed, "public.ib_held_k") {
			t.Errorf("after the drop of ib_held_k without its retirement the owed set is %v; want it to hold public.ib_held_k", owed)
		}
	})
}
