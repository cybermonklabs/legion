package store

import (
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every name in held_exempt.txt names a migration the binary embeds and appears once: a typo in
// the file would hold an already-applied migration to heldTables and stop a database that is
// behind from catching up through it.
func TestHeldExemptNamesAreUniqueEmbeddedMigrations(t *testing.T) {
	t.Parallel()
	shipped, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	known := make(map[string]struct{}, len(shipped))
	for _, m := range shipped {
		known[m.Name] = struct{}{}
	}
	names := heldExemptNames(heldExemptFile)
	if len(names) == 0 {
		t.Fatal("held_exempt.txt holds no migration names")
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, dup := seen[name]; dup {
			t.Errorf("held_exempt.txt names %q more than once", name)
		}
		seen[name] = struct{}{}
		if _, ok := known[name]; !ok {
			t.Errorf("held_exempt.txt names %q, which is not a migration of migrationFiles", name)
		}
	}
}

// heldTables holds every relation of lockSample whose free share p is below the cut from
// pgmigrate.AttemptsWithin(pgmigrate.LockTimeout) — where (1 − p)^n >= 0.01 — and leaves off every
// sampled relation at or above it. The six relations least often free in the sample are on it.
func TestHeldTablesFollowTheSampleAndTheRunnersConstants(t *testing.T) {
	t.Parallel()
	if len(heldTables.Relations) == 0 {
		t.Fatal("heldTables holds no relations")
	}
	n := pgmigrate.AttemptsWithin(pgmigrate.LockTimeout)
	cut := 1 - math.Pow(heldMiss, 1/float64(n))
	held := make(map[string]pgmigrate.HeldRelation, len(heldTables.Relations))
	for _, r := range heldTables.Relations {
		if _, dup := held[r.Name]; dup {
			t.Errorf("heldTables names %q more than once", r.Name)
		}
		held[r.Name] = r
	}
	sampled := make(map[string]sampledRelation, len(lockSample))
	for _, r := range lockSample {
		if _, dup := sampled[r.name]; dup {
			t.Errorf("lockSample names %q more than once", r.name)
		}
		sampled[r.name] = r
		p := r.share()
		_, listed := held[r.name]
		switch {
		case p < cut && !listed:
			t.Errorf("sampled relation %q has free share %.4f below the cut %.4f (n = %d), want it in heldTables", r.name, p, cut, n)
		case p >= cut && listed:
			t.Errorf("sampled relation %q has free share %.4f at or above the cut %.4f (n = %d), want it left off heldTables", r.name, p, cut, n)
		case listed && math.Pow(1-p, float64(n)) < heldMiss:
			t.Errorf("held relation %q has (1 - p)^%d = %.5f < %.2f", r.name, n, math.Pow(1-p, float64(n)), heldMiss)
		case !listed && math.Pow(1-p, float64(n)) >= heldMiss:
			t.Errorf("omitted relation %q has (1 - p)^%d = %.5f >= %.2f", r.name, n, math.Pow(1-p, float64(n)), heldMiss)
		}
	}
	for name := range held {
		if _, ok := sampled[name]; !ok {
			t.Errorf("heldTables names %q, which is not in lockSample", name)
		}
	}
	for _, name := range []string{"artifacts", "issues", "comments", "asks", "graph_tuples", "graph_nodes"} {
		if _, ok := held[name]; !ok {
			t.Errorf("heldTables leaves off %q, one of the sample's least-free relations", name)
		}
	}
}
