package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkObservedVisits(set fs.FS, observed map[string]graphMigrationObservation) error {
	entries, err := fs.ReadDir(set, "migrations")
	if err != nil {
		return err
	}
	expected := map[string]bool{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		expected[entry.Name()] = true
		o, ok := observed[entry.Name()]
		if !ok || o.visits != 1 {
			return fmt.Errorf("migrations/%s was visited %d times, want 1", entry.Name(), o.visits)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(observed)) {
		if !expected[name] {
			return fmt.Errorf("observer recorded unexpected file migrations/%s", name)
		}
	}
	return nil
}

func assertEmbeddedObserverInventory(t *testing.T, set fs.FS, observed map[string]graphMigrationObservation) {
	t.Helper()
	// Embedded directory listing is read directly from migrationFiles, independent of pgmigrate.Load.
	embedded, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range embedded {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		o, ok := observed[entry.Name()]
		if !ok || o.visits != 1 {
			t.Fatalf("embedded migrations/%s visits=%d, want 1", entry.Name(), o.visits)
		}
		if !o.requiresIdentity && (len(o.identities) != 0 || o.marker != "") {
			t.Errorf("embedded migrations/%s invented identity=%v marker=%q", entry.Name(), o.identities, o.marker)
		}
	}
	// Skipped-visit controls: omitting either a transactional or non-transactional embedded file,
	// or skipping a visit inside the observer hook, must fail the inventory naming that file.
	for _, skipped := range []string{
		graphProtocolFoundationFile,
		"20261222175100_baseline.up.sql",
		"20261206010103_issues_in_flight.up.sql",
		graphDocumentFreeFixture,
	} {
		clone := maps.Clone(observed)
		delete(clone, skipped)
		if err := checkObservedVisits(set, clone); err == nil || !strings.Contains(err.Error(), skipped) {
			t.Fatalf("skipped-visit control for %s returned %v, want missing visit error", skipped, err)
		}
	}
}

func assertObserverRecorderAbsent(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	var schemaExists, triggerExists bool
	if err := db.Pool.QueryRow(ctx, `select
		exists (select from pg_namespace where nspname = 'graph_migration_observer'),
		exists (select from pg_event_trigger where evtname in ('graph_migration_observer_index', 'graph_migration_observer_drop'))`).
		Scan(&schemaExists, &triggerExists); err != nil {
		t.Fatal(err)
	}
	if schemaExists || triggerExists {
		t.Fatalf("observer cleanup left recorder objects: schema=%v triggers=%v", schemaExists, triggerExists)
	}
}

func formatObserverLockFixture(o graphMigrationObservation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "server_version_major=%s\n", o.serverMajor)
	fmt.Fprintf(&b, "track_counts=%s\n", o.trackCounts)
	locks := slices.Clone(o.rawLocks)
	slices.SortFunc(locks, func(a, b graphObserverLock) int {
		if c := strings.Compare(a.Relation, b.Relation); c != 0 {
			return c
		}
		if c := strings.Compare(a.Mode, b.Mode); c != 0 {
			return c
		}
		if a.Granted == b.Granted {
			return 0
		}
		if !a.Granted {
			return -1
		}
		return 1
	})
	for _, lock := range locks {
		fmt.Fprintf(&b, "%s\t%s\t%t\n", lock.Relation, lock.Mode, lock.Granted)
	}
	return b.String()
}

func graphObserverCheckLockFixture(t *testing.T, file string, o graphMigrationObservation) {
	t.Helper()
	got := formatObserverLockFixture(o)
	t.Logf("F3 fixture %s\nSQL: %s\nPostgreSQL raw rows: %+v\nNormalized replay:\n%s", file, graphObserverLiveLocks, o.rawLocks, got)
	path := filepath.Join("testdata", "graph_observer", strings.TrimSuffix(file, ".up.sql")+".locks")
	if os.Getenv("GRAPH_OBSERVER_FIXTURES") == "record" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := graphObserverMatrixFiles.ReadFile(filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("read observer lock fixture %s (run GRAPH_OBSERVER_FIXTURES=record go test ./internal/dispatch/store -run '^TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks$' -count=1): %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("observer lock fixture %s differs from PostgreSQL:\n--- want\n%s\n--- got\n%s", path, string(want), got)
	}
}
