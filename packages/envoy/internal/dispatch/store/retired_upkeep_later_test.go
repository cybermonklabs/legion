package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func openSwitchedStore(t *testing.T) *Store {
	t.Helper()
	store := openTestStore(t)
	seedSwitchProject(t, store)
	switchExec(t, store.Pool, activateUpkeep)
	return store
}

func retireAll(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatalf("RetireSearchUpkeep: %v", err)
	}
}

func splitMigrationsAtTheRetirement(t *testing.T) (stood, later []pgmigrate.Migration) {
	t.Helper()
	const list = "testdata/migrations_before_the_upkeep_retirement.txt"
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			named[line] = true
		}
	}
	shipped := shippedMigrations(t)
	for _, covered := range newestBaseline(t, shipped).Baseline.Covers {
		named[covered.Identity.Name] = true
	}
	for _, migration := range shipped {
		switch {
		case migration.Baseline != nil:
		case named[migration.Name]:
			stood = append(stood, migration)
		default:
			later = append(later, migration)
		}
	}
	if len(stood) == 0 {
		t.Fatalf("%s names no migration of migrations/", list)
	}
	return stood, later
}

func startRetirementReplay(t *testing.T, ctx context.Context, phase string) (context.Context, *[]int, func()) {
	t.Helper()
	timing := directPostTiming{}
	var versions []int
	started := time.Now()
	finish := func() {
		var clocks []string
		for _, name := range []string{"planning", "migration", "ledger", "sql", "roles", "nontransactional", "finish"} {
			clock := timing[name]
			clocks = append(clocks, fmt.Sprintf("%s=%d,%d", name, clock.calls, clock.total.Nanoseconds()))
		}
		t.Logf("STORE_RELEASE_REPLAY name=%s call=%s versions=%v %s", t.Name(), phase, versions, strings.Join(clocks, " "))
		t.Logf("STORE_RETIREMENT_REPLAY_WALL phase=%s ns=%d", phase, time.Since(started).Nanoseconds())
	}
	ctx = context.WithValue(ctx, directPostTimingKey{}, timing)
	return context.WithValue(ctx, releaseMigrationVersionsKey{}, &versions), &versions, finish
}

func TestEachMigrationMergedAfterTheRetirementApplies(t *testing.T) {
	t.Parallel()
	stood, later := splitMigrationsAtTheRetirement(t)
	through := latestVersion
	if len(later) != 0 {
		through = later[0].Version - 1
	}
	started := time.Now()
	store := openMigratedTestStore(t, through)
	opened := time.Since(started)
	var standing runState
	standingCtx, versions, endStanding := startRetirementReplay(t, context.Background(), "standing")
	if err := applyAboveWith(standingCtx, store, stood, through, latestVersion,
		func(store *Store, ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
			ran, err := store.applyMigrationWith(ctx, store.locking, migrations, migration, &standing, true)
			if ran {
				*versions = append(*versions, migration.Version)
			}
			return err
		}); err != nil {
		t.Fatal(err)
	}
	endStanding()
	started = time.Now()
	switchExec(t, store.Pool, activateUpkeep)
	activation := time.Since(started)
	started = time.Now()
	retireAll(t, store)
	t.Logf("STORE_RETIREMENT_PHASES open_ns=%d activate_ns=%d retire_ns=%d", opened.Nanoseconds(), activation.Nanoseconds(), time.Since(started).Nanoseconds())
	laterCtx, _, endLater := startRetirementReplay(t, t.Context(), "later")
	if err := store.Migrate(laterCtx); err != nil {
		t.Fatalf("a migration merged after the removal of the older search upkeep does not apply to a database that has lost it, as production has: ask whether an object stands before you name it (README.md, \"Removing the older search upkeep\"): %v", err)
	}
	endLater()
}

func TestNoFunctionNamesWhatTheRetirementDrops(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	retireAll(t, store)
	var dropped []string
	for _, step := range retiredUpkeepSteps {
		for _, object := range step {
			if object.kind == retiredUpkeepTable || object.kind == retiredUpkeepFunction {
				name, _, _ := strings.Cut(object.name, "(")
				dropped = append(dropped, name)
			}
		}
	}
	var naming []string
	if err := store.Pool.QueryRow(t.Context(), `select coalesce(array_agg(p.oid::regprocedure::text || ' names ' || dropped order by 1), '{}')
		from pg_catalog.pg_proc p, unnest($1::text[]) dropped
		where p.pronamespace = 'public'::regnamespace and p.prosrc ~ ('\m' || dropped || '\M')`, dropped).Scan(&naming); err != nil {
		t.Fatal(err)
	}
	if len(naming) != 0 {
		t.Errorf("these functions fail once the older search upkeep is gone:\n%s", strings.Join(naming, "\n"))
	}
}
