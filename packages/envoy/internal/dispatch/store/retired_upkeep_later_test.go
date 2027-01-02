package store

import (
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

func TestEachMigrationMergedAfterTheRetirementApplies(t *testing.T) {
	t.Parallel()
	phaseStart := time.Now()
	var phases []string
	phase := func(name string) {
		now := time.Now()
		phases = append(phases, fmt.Sprintf("%s=%d", name, now.Sub(phaseStart).Nanoseconds()))
		phaseStart = now
	}
	t.Cleanup(func() {
		phase("cleanup")
		t.Logf("STORE_CUT_PHASES name=%s %s", t.Name(), strings.Join(phases, " "))
	})
	stood, later := splitMigrationsAtTheRetirement(t)
	phase("read_roster")
	through := latestVersion
	if len(later) != 0 {
		through = later[0].Version - 1
	}
	store := openMigratedTestStore(t, through)
	phase("open_before")
	applyAbove(t, store, stood, through, latestVersion)
	phase("replay_standing")
	switchExec(t, store.Pool, activateUpkeep)
	phase("activate")
	retireAll(t, store)
	phase("retire")
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("a migration merged after the removal of the older search upkeep does not apply to a database that has lost it, as production has: ask whether an object stands before you name it (README.md, \"Removing the older search upkeep\"): %v", err)
	}
	phase("migrate_after_retirement")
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
