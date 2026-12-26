package store

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The versions of servingFiles and of their baseline. The two index versions are versions
// deferredIndexVersion names, so the runner treats their files as optional index migrations.
const (
	servingA            = 20261221100611
	servingAIndex       = 20261221100612
	servingB            = 20261221100613
	servingBaseline     = 20261221100614
	servingC            = 20261221100615
	servingASecondIndex = 20261221120305
)

const servingTableA = "create table a (login text not null, replied_at timestamptz not null, thread_id text not null, project_key text not null);\n"

// servingFiles are the ordinary files of servingSet, each index file in the form of the optional
// index migration of its version.
var servingFiles = map[string]string{
	"20261221100611_a.up.sql": servingTableA,
	"20261221100612_a_index.up.sql": "-- pgmigrate:non-transactional\n" +
		"create index concurrently if not exists a_index\n    on a (login, replied_at desc, thread_id desc)\n    include (project_key);\n",
	"20261221100613_b.up.sql": "create table b (id integer primary key);\n",
	"20261221100615_c.up.sql": "create table c (id integer primary key);\n",
	"20261221120305_a_second_index.up.sql": "-- pgmigrate:non-transactional\n" +
		"create index concurrently if not exists a_second_index\n    on a (login, thread_id desc)\n    include (project_key);\n",
}

// servingSet is servingFiles and a baseline, 20261221100614, that covers 20261221100611 and the
// optional index migration 20261221100612, as a cut past that index's version does, but not the
// optional index migration 20261221120305 above it. It answers the files and the set as
// pgmigrate.Load reads them.
func servingSet(t *testing.T) (fstest.MapFS, []pgmigrate.Migration) {
	t.Helper()
	files := fstest.MapFS{}
	for name, text := range servingFiles {
		files["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	ordinary, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		t.Fatalf("load the crafted ordinary files: %v", err)
	}
	var covers []pgmigrate.Covered
	for _, m := range ordinary {
		if m.Version == servingA || m.Version == servingAIndex {
			covers = append(covers, pgmigrate.CoveredRecord(m))
		}
	}
	body := servingTableA + "create index a_index on a (login, replied_at desc, thread_id desc) include (project_key);\n"
	files["migrations/20261221100614_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText(covers, body))}
	set, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		t.Fatalf("load the crafted set: %v", err)
	}
	return files, set
}

func servingLoad(files fstest.MapFS) func() ([]pgmigrate.Migration, error) {
	return func() ([]pgmigrate.Migration, error) { return pgmigrate.Load(files, "migrations") }
}

func versionSet(versions ...int) map[int]bool {
	set := make(map[int]bool, len(versions))
	for _, v := range versions {
		set[v] = true
	}
	return set
}

func versionsOf(migrations []pgmigrate.Migration) []int {
	versions := []int{}
	for _, m := range migrations {
		versions = append(versions, m.Version)
	}
	return versions
}

func plannedBaseline(plan pgmigrate.Plan) int {
	if plan.Baseline == nil {
		return 0
	}
	return plan.Baseline.Version
}

func recordedSet(t *testing.T, store *Store) map[int]bool {
	t.Helper()
	return versionSet(recordedVersions(t, store)...)
}

func requireIndex(t *testing.T, store *Store, name string, want bool) {
	t.Helper()
	_, valid, found := indexValidity(t, store, name)
	if found != want || found && !valid {
		t.Errorf("index %s: found %t, valid %t; want found %t, and valid where found", name, found, valid, want)
	}
}

// databaseLacking answers a database that records every ordinary file of files through through,
// applied one by one with no baseline, as a release from before the baseline left it.
func databaseLacking(t *testing.T, files fstest.MapFS, through int) string {
	t.Helper()
	admin := adminDatabaseURL(t)
	url := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	if err := openStoreAt(t, url).migrateThrough(context.Background(), pgmigrate.WithoutBaselines(files, "migrations"), through); err != nil {
		t.Fatalf("migrate the files through %d without the baseline: %v", through, err)
	}
	return url
}

// A cut can cover an optional index migration. An empty database then starts from that baseline,
// which builds the index inside its transaction, and defers only the optional index migrations it
// does not cover. A serving run that left every optional index migration out would pass the
// baseline over, apply the files it covers one by one, and fail at the baseline's step.
func TestAServingRunStartsAnEmptyDatabaseFromTheNewestBaseline(t *testing.T) {
	t.Parallel()
	_, set := servingSet(t)
	plan := pgmigrate.PlanRun(set, nil, servingSelection(set, nil))
	if got := plannedBaseline(plan); got != servingBaseline {
		t.Errorf("an empty table's serving run starts from baseline %d, want %d", got, servingBaseline)
	}
	if got, want := versionsOf(plan.Steps), []int{servingB, servingC}; !slices.Equal(got, want) {
		t.Errorf("an empty table's serving run applies %v after the baseline, want %v", got, want)
	}
	if base := pgmigrate.PlanRun(set, nil, func(v int) bool { return !deferredIndexVersion(v) }); base.Baseline != nil {
		t.Errorf("a selection without any optional index migration starts from baseline %d, want none: the set no longer shows the selection's subject", base.Baseline.Version)
	}

	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var newest int
	for _, m := range embedded {
		if m.Baseline != nil {
			newest = m.Version
		}
	}
	plan = pgmigrate.PlanRun(embedded, nil, servingSelection(embedded, nil))
	if got := plannedBaseline(plan); got != newest {
		t.Errorf("an empty table's serving run of the embedded set starts from baseline %d, want its newest baseline %d", got, newest)
	}
	for _, step := range plan.Steps {
		if deferredIndexVersion(step.Version) {
			t.Errorf("an empty table's serving run of the embedded set builds the optional index migration %s before it serves", step.Name)
		}
	}
}

// On a table that records versions, the serving run applies the files the baseline covers one by
// one, the optional index among them later, so the baseline's record waits for that index's build.
func TestAServingRunDefersACoveredIndexOnATableThatRecordsVersions(t *testing.T) {
	t.Parallel()
	_, set := servingSet(t)
	for _, tc := range []struct {
		recorded        []int
		admits, refuses []int
	}{
		{recorded: []int{servingA}, admits: []int{servingB, servingC}, refuses: []int{servingAIndex, servingBaseline, servingASecondIndex}},
		{recorded: []int{servingA, servingAIndex, servingB, servingC}, admits: []int{servingBaseline}, refuses: []int{servingASecondIndex}},
	} {
		selected := servingSelection(set, versionSet(tc.recorded...))
		for _, v := range tc.admits {
			if !selected(v) {
				t.Errorf("on a table that records %v the serving run refuses %d, want it admitted", tc.recorded, v)
			}
		}
		for _, v := range tc.refuses {
			if selected(v) {
				t.Errorf("on a table that records %v the serving run admits %d, want it refused", tc.recorded, v)
			}
		}
	}
	for _, tc := range []struct{ recorded, want []int }{
		{recorded: []int{servingA, servingB, servingC}, want: []int{}},
		{recorded: []int{servingA, servingAIndex, servingB, servingC}, want: []int{servingBaseline}},
	} {
		if got := versionsOf(requiredUnrecorded(set, versionSet(tc.recorded...))); !slices.Equal(got, tc.want) {
			t.Errorf("a table that records %v owes the required migrations %v, want %v", tc.recorded, got, tc.want)
		}
	}
}

// What /readyz (readiness.Check) and envoy-dispatch versions (CheckVersions) read before the
// deferred build ends: every file the table lacks, the optional index the baseline does not cover
// among them; the store census (requiredUnrecorded) needs none of them.
func TestAServingRunBuildsNoOptionalIndexTheBaselineDoesNotCover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files, set := servingSet(t)
	store := openEmptyTestStore(t)
	if err := store.migrateForServing(ctx, servingLoad(files)); err != nil {
		t.Fatalf("the serving run of an empty database: %v", err)
	}
	if got, want := recordedVersions(t, store), []int{servingA, servingAIndex, servingB, servingBaseline, servingC}; !slices.Equal(got, want) {
		t.Errorf("after the serving run schema_migrations records %v, want %v", got, want)
	}
	requireIndex(t, store, "a_index", true)
	requireIndex(t, store, "a_second_index", false)
	if got, want := checkCraftedVersions(t, store, files).Pending, []string{"20261221120305_a_second_index.up.sql"}; !slices.Equal(got, want) {
		t.Errorf("after the serving run the version check's pending files are %v, want %v", got, want)
	}
	if required := requiredUnrecorded(set, recordedSet(t, store)); len(required) != 0 {
		t.Errorf("after the serving run the store census reads the required migrations %v as unapplied, want none", versionsOf(required))
	}

	if err := store.migrateDeferredIndexes(ctx, servingLoad(files)); err != nil {
		t.Fatalf("the deferred build: %v", err)
	}
	requireIndex(t, store, "a_second_index", true)
	if pending := checkCraftedVersions(t, store, files).Pending; len(pending) != 0 {
		t.Errorf("after the deferred build the version check's pending files are %v, want none", pending)
	}
}

func TestTheDeferredBuildRecordsTheBaselineItHeldBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files, set := servingSet(t)
	store := openStoreAt(t, databaseLacking(t, files, servingA))
	if err := store.migrateForServing(ctx, servingLoad(files)); err != nil {
		t.Fatalf("the serving run of a table that records %d alone: %v", servingA, err)
	}
	if got, want := recordedVersions(t, store), []int{servingA, servingB, servingC}; !slices.Equal(got, want) {
		t.Errorf("after the serving run schema_migrations records %v, want %v", got, want)
	}
	requireIndex(t, store, "a_index", false)
	requireIndex(t, store, "a_second_index", false)
	if required := requiredUnrecorded(set, recordedSet(t, store)); len(required) != 0 {
		t.Errorf("after the serving run the store census reads the required migrations %v as unapplied, want none", versionsOf(required))
	}

	if err := store.migrateDeferredIndexes(ctx, servingLoad(files)); err != nil {
		t.Fatalf("the deferred build: %v", err)
	}
	if got, want := recordedVersions(t, store), versionsOf(set); !slices.Equal(got, want) {
		t.Errorf("after the deferred build schema_migrations records %v, want every version %v", got, want)
	}
	requireIndex(t, store, "a_index", true)
	requireIndex(t, store, "a_second_index", true)
	if pending := checkCraftedVersions(t, store, files).Pending; len(pending) != 0 {
		t.Errorf("after the deferred build the version check's pending files are %v, want none", pending)
	}
	if required := requiredUnrecorded(set, recordedSet(t, store)); len(required) != 0 {
		t.Errorf("after the deferred build the store census reads the required migrations %v as unapplied, want none", versionsOf(required))
	}
}

func TestAFullMigrateRecordsTheBaselineOnATableThatRecordsVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files, set := servingSet(t)
	store := openStoreAt(t, databaseLacking(t, files, servingA))
	if err := store.migrateSet(ctx, servingLoad(files), math.MaxInt); err != nil {
		t.Fatalf("migrate the whole set: %v", err)
	}
	if got, want := recordedVersions(t, store), versionsOf(set); !slices.Equal(got, want) {
		t.Errorf("after the full migrate schema_migrations records %v, want every version %v", got, want)
	}
	if pending := checkCraftedVersions(t, store, files).Pending; len(pending) != 0 {
		t.Errorf("after the full migrate the version check's pending files are %v, want none", pending)
	}
}

type servingRunEvent struct {
	run    string
	atStep bool
	err    error
}

// A boot and the deferred build that both find the baseline's covered files recorded and the
// baseline not both plan its record. Each test holds both runs at that step until both have planned
// it, then releases one, which records the baseline and returns, before the other: the second
// writer must find the row under the migration key and write none.
func TestABootAndTheDeferredBuildRecordTheBaselineOnce(t *testing.T) {
	t.Parallel()
	files, _ := servingSet(t)
	const boot, build = "the boot", "the deferred build"
	for _, first := range []string{boot, build} {
		t.Run(first+" records it first", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			url := databaseLacking(t, files, servingC)
			stores := map[string]*Store{boot: openStoreAt(t, url), build: openStoreAt(t, url)}
			events := make(chan servingRunEvent, 4)
			release := map[string]chan struct{}{boot: make(chan struct{}), build: make(chan struct{})}
			for run, store := range stores {
				store.beforeStep = func(ctx context.Context, m pgmigrate.Migration) error {
					if m.Version != servingBaseline {
						return nil
					}
					events <- servingRunEvent{run: run, atStep: true}
					select {
					case <-release[run]:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			go func() {
				events <- servingRunEvent{run: boot, err: stores[boot].migrateForServing(ctx, servingLoad(files))}
			}()
			go func() {
				events <- servingRunEvent{run: build, err: stores[build].migrateDeferredIndexes(ctx, servingLoad(files))}
			}()
			for range 2 {
				if e := testwait.Receive(t, "each run at its step for the baseline", events); !e.atStep {
					t.Fatalf("%s returned %v before it reached its step for the baseline", e.run, e.err)
				}
			}
			if recordedSet(t, stores[build])[servingASecondIndex] {
				t.Error("the deferred build recorded the uncovered index before its initially satisfied baseline")
			}
			second := build
			if first == build {
				second = boot
			}
			for _, run := range []string{first, second} {
				close(release[run])
				if e := testwait.Receive(t, run+" to return", events); e.run != run || e.atStep || e.err != nil {
					t.Fatalf("once %s was released: %s returned %v (at its step: %t), want %s to return no error", run, e.run, e.err, e.atStep, run)
				}
			}
			store := stores[boot]
			if got := baselineRows(t, store, servingBaseline); got != 1 {
				t.Errorf("schema_migrations holds %d rows of the baseline, want 1", got)
			}
			if !recordedSet(t, store)[servingASecondIndex] {
				t.Errorf("the deferred build did not record %d", servingASecondIndex)
			}
			requireIndex(t, store, "a_second_index", true)
		})
	}

	t.Run("the deferred build's record fails", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openStoreAt(t, databaseLacking(t, files, servingC))
		if _, err := store.Pool.Exec(ctx, `create function refuse_baseline() returns trigger language plpgsql as $$
			begin
				if new.version = `+strconv.Itoa(servingBaseline)+` then raise exception 'the baseline''s row is refused'; end if;
				return new;
			end $$;
			create trigger refuse_baseline before insert on schema_migrations for each row execute function refuse_baseline()`); err != nil {
			t.Fatal(err)
		}
		err := store.migrateDeferredIndexes(ctx, servingLoad(files))
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(servingBaseline)) || !strings.Contains(err.Error(), "the baseline's row is refused") {
			t.Fatalf("the deferred build = %v, want its record of %d to fail naming it", err, servingBaseline)
		}
		if got := baselineRows(t, store, servingBaseline); got != 0 {
			t.Errorf("after the failed record schema_migrations holds %d rows of the baseline, want 0", got)
		}
		if !recordedSet(t, store)[servingASecondIndex] {
			t.Errorf("the failed baseline record skipped the uncovered index migration %d", servingASecondIndex)
		}
		requireIndex(t, store, "a_second_index", true)
		if _, err := store.Pool.Exec(ctx, "drop trigger refuse_baseline on schema_migrations"); err != nil {
			t.Fatal(err)
		}
		if err := store.migrateForServing(ctx, servingLoad(files)); err != nil {
			t.Fatalf("the serving run after the failed record: %v", err)
		}
		if got := baselineRows(t, store, servingBaseline); got != 1 {
			t.Errorf("after the serving run schema_migrations holds %d rows of the baseline, want 1", got)
		}
	})
}

func TestTheDeferredBuildLeavesABaselineItCannotSatisfyUnrecorded(t *testing.T) {
	t.Parallel()
	files, _ := servingSet(t)
	for name, tc := range map[string]struct {
		open  func(t *testing.T) *Store
		setup string
	}{
		"a file it covers is not recorded": {
			open:  openEmptyTestStore,
			setup: servingTableA,
		},
		"the build of an index it covers fails": {
			open: func(t *testing.T) *Store {
				t.Helper()
				return openStoreAt(t, databaseLacking(t, files, servingC))
			},
			setup: "delete from schema_migrations where version = " + strconv.Itoa(servingAIndex) + "; alter table a drop column replied_at",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := tc.open(t)
			if _, err := store.Pool.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			err := store.migrateDeferredIndexes(ctx, servingLoad(files))
			if err == nil {
				t.Fatal("the deferred build returned no error for an unsatisfied baseline")
			}
			if got := baselineRows(t, store, servingBaseline); got != 0 {
				t.Errorf("schema_migrations holds %d rows of the baseline, want 0", got)
			}
			if !recordedSet(t, store)[servingASecondIndex] {
				t.Errorf("the deferred build did not record the uncovered index migration %d", servingASecondIndex)
			}
			requireIndex(t, store, "a_second_index", true)
		})
	}
}

func baselineRows(t *testing.T, store *Store, version int) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) from schema_migrations where version = $1", version).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// The shipped set's newest baseline covers an optional index migration. The baseline's record
// must commit before an unrelated build waits for its table, since the census and dry run require
// that record once the covered index's migration is recorded.
func TestAServedDatabaseHoldsBackTheNewestBaselineUntilItsOptionalIndexIsBuilt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var newest pgmigrate.Migration
	for _, m := range embedded {
		if m.Baseline != nil {
			newest = m
		}
	}
	optional := -1
	for _, c := range newest.Baseline.Covers {
		if deferredIndexVersion(c.Version) {
			optional = c.Version
			break
		}
	}
	if optional < 0 {
		t.Fatalf("the newest baseline %s covers no optional index migration: this test has no subject", newest.Name)
	}
	const heldOptional = 20261222175310
	var optionalName, heldName string
	for _, m := range embedded {
		switch m.Version {
		case optional:
			optionalName = m.Name
		case heldOptional:
			heldName = m.Name
		}
	}
	if heldName == "" || heldOptional <= optional || slices.ContainsFunc(newest.Baseline.Covers, func(c pgmigrate.Covered) bool { return c.Version == heldOptional }) {
		t.Fatalf("migration %d must be a later optional build outside baseline %s", heldOptional, newest.Name)
	}
	for _, tc := range []struct {
		name         string
		cleanupError bool
	}{
		{name: "ordinary"},
		{name: "cleanup error", cleanupError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openEmptyTestStore(t)
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate an empty database: %v", err)
			}
			if _, err := store.Pool.Exec(ctx, `delete from schema_migrations where version = any($1)`, []int64{int64(optional), heldOptional, int64(newest.Version)}); err != nil {
				t.Fatalf("delete the rows of %d, %d and %d: %v", optional, heldOptional, newest.Version, err)
			}
			url := store.Pool.Config().ConnString()
			readers := func(when string, wantPending []string) {
				t.Helper()
				read, err := store.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatalf("%s: begin a read-only transaction: %v", when, err)
				}
				unapplied, err := UnappliedRequiredMigrations(ctx, read)
				_ = read.Rollback(ctx)
				if err != nil || len(unapplied) != 0 {
					t.Errorf("%s: the store census's unapplied required migrations = %v, %v; want none", when, unapplied, err)
				}
				required, err := CheckRequiredVersions(ctx, url)
				if err != nil {
					t.Fatalf("%s: the dry run's check: %v", when, err)
				}
				if len(required.Pending) != 0 {
					t.Errorf("%s: the dry run's pending files = %v, want none", when, required.Pending)
				}
				check, err := CheckVersions(ctx, url)
				if err != nil {
					t.Fatalf("%s: check the versions: %v", when, err)
				}
				if !slices.Equal(check.Pending, wantPending) {
					t.Errorf("%s: /readyz's and envoy-dispatch versions' pending files = %v, want %v", when, check.Pending, wantPending)
				}
			}
			if err := store.MigrateForServing(ctx); err != nil {
				t.Fatalf("the serving run: %v", err)
			}
			if recorded := recordedSet(t, store); recorded[optional] || recorded[heldOptional] || recorded[newest.Version] {
				t.Errorf("after the serving run schema_migrations records %d: %t, %d: %t, %d: %t; want none", optional, recorded[optional], heldOptional, recorded[heldOptional], newest.Version, recorded[newest.Version])
			}
			readers("after the serving run", []string{optionalName, heldName, newest.Name})
			builds, releasedKeys := 0, 0
			store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
				builds++
				if !tc.cleanupError || builds != 1 {
					return nil
				}
				var recorded bool
				if err := conn.QueryRow(ctx, "select exists (select 1 from schema_migrations where version = $1::bigint)", optional).Scan(&recorded); err != nil {
					return err
				}
				if recorded {
					return fmt.Errorf("covered migration %d is already recorded before its statement hook", optional)
				}
				var freed bool
				if err := conn.QueryRow(ctx, keyUnlock, pgx.QueryExecModeExec, deferredIndexKey).Scan(&freed); err != nil {
					return err
				}
				if !freed {
					return fmt.Errorf("the covered build did not hold the deferred index key")
				}
				releasedKeys++
				return nil
			}
			holder, err := connectForTest(t, ctx, store).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `lock table server_processes in share update exclusive mode`); err != nil {
				_ = holder.Rollback(ctx)
				t.Fatal(err)
			}
			buildCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			var buildErr error
			go func() {
				defer close(done)
				buildErr = store.MigrateDeferredIndexes(buildCtx)
			}()
			defer func() {
				cancel()
				_ = holder.Rollback(ctx)
				testwait.Receive(t, "the deferred build to stop", done)
			}()
			waitForQueuedLock(t, store, "server_processes", "ShareUpdateExclusiveLock")
			if recorded := recordedSet(t, store); !recorded[optional] || recorded[heldOptional] || !recorded[newest.Version] {
				t.Errorf("while the later build is held schema_migrations records %d: %t, %d: %t, %d: %t; want the covered build and baseline only", optional, recorded[optional], heldOptional, recorded[heldOptional], newest.Version, recorded[newest.Version])
			}
			for _, version := range []int{optional, newest.Version} {
				if got := baselineRows(t, store, version); got != 1 {
					t.Errorf("while the later build is held schema_migrations holds %d rows of version %d, want 1", got, version)
				}
			}
			readers("while the later build is held", []string{heldName})
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the later build: %v", err)
			}
			testwait.Receive(t, "the deferred build to finish", done)
			wantReleasedKeys := 0
			if tc.cleanupError {
				wantReleasedKeys = 1
				if buildErr == nil || !strings.Contains(buildErr.Error(), strconv.Itoa(optional)) ||
					!strings.Contains(buildErr.Error(), strconv.FormatInt(deferredIndexKey, 10)) {
					t.Fatalf("the deferred build = %v, want the covered migration's deferred-key cleanup error", buildErr)
				}
			} else if buildErr != nil {
				t.Fatalf("the deferred build: %v", buildErr)
			}
			if builds != 2 || releasedKeys != wantReleasedKeys {
				t.Errorf("the deferred run completed %d builds and released %d keys in its hook, want 2 builds and %d releases", builds, releasedKeys, wantReleasedKeys)
			}
			if recorded := recordedSet(t, store); !recorded[optional] || !recorded[heldOptional] || !recorded[newest.Version] {
				t.Errorf("after the deferred build schema_migrations records %d: %t, %d: %t, %d: %t; want all", optional, recorded[optional], heldOptional, recorded[heldOptional], newest.Version, recorded[newest.Version])
			}
			readers("after the deferred build", nil)
			if err := store.MigrateDeferredIndexes(ctx); err != nil {
				t.Fatalf("repeat the deferred build: %v", err)
			}
			if builds != 2 || releasedKeys != wantReleasedKeys {
				t.Errorf("the repeated run changed the hook totals to %d builds and %d key releases, want 2 builds and %d releases", builds, releasedKeys, wantReleasedKeys)
			}
			for _, version := range []int{optional, heldOptional, newest.Version} {
				if got := baselineRows(t, store, version); got != 1 {
					t.Errorf("after the repeated run schema_migrations holds %d rows of version %d, want 1", got, version)
				}
			}
			readers("after the repeated deferred build", nil)
		})
	}
}
