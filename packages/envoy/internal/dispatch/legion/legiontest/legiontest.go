// Package legiontest seeds legionseed's Legion history into a test's database. It is an ordinary
// package rather than a _test.go file, as store/storetest is, so that every package whose tests
// need such a history can import it (Go cannot share test-only code across packages), and only
// test files import it (internal/textcheck). legionseed.Write is the one writer of that history,
// and Seed calls it; SeedOneTree and WriteOneTreeCases call legionseed's WriteOneTree and
// WriteOneTreeCases.
package legiontest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Seed writes one project's Legion history into the database (legionseed.Write), fails the test
// if it cannot, logs one line naming what it wrote, and answers it.
func Seed(t testing.TB, pool *store.Pool, spec legionseed.Spec) legionseed.Fixture {
	t.Helper()
	fixture, err := legionseed.Write(t.Context(), pool, spec)
	if err != nil {
		t.Fatalf("seed the Legion history: %v", err)
	}
	t.Log(fixture.Summary())
	return fixture
}

// SeedOneTree writes the history of nine trees joined into one, ending at now, into the database
// (legionseed.WriteOneTree), fails the test if it cannot, logs what it wrote and under which root
// it joined the trees, and answers it.
func SeedOneTree(t testing.TB, pool *store.Pool, now time.Time) legionseed.Fixture {
	t.Helper()
	fixture, err := legionseed.WriteOneTree(t.Context(), pool, now)
	if err != nil {
		t.Fatalf("seed the Legion history of one tree: %v", err)
	}
	t.Log(fixture.Summary())
	t.Logf("joined the %d trees of %s under %s", len(fixture.Roots), fixture.Project, fixture.Roots[0])
	return fixture
}

// WriteOneTreeCases writes the cases of legionseed.WriteOneTreeCases over SeedOneTree's history
// fixture, fails the test if it cannot, logs the issues it wrote on, and answers what it wrote.
func WriteOneTreeCases(t testing.TB, pool *store.Pool, fixture legionseed.Fixture) legionseed.OneTreeCases {
	t.Helper()
	cases, err := legionseed.WriteOneTreeCases(t.Context(), pool, fixture)
	if err != nil {
		t.Fatalf("write the cases of the one tree of %s: %v", fixture.Project, err)
	}
	t.Logf("wrote the cases of the one tree of %s on %v", fixture.Project, cases.Keys)
	return cases
}
