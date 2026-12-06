// Package legiontest seeds legionseed's Legion history into a test's database. It is an ordinary
// package rather than a _test.go file, as store/storetest is, so that every package whose tests
// need such a history can import it (Go cannot share test-only code across packages), and only
// test files import it (internal/textcheck). A command writes the same history through
// legionseed.Write, the one writer of it, which Seed calls too.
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

// SeedOneTree writes the history the checks of main's pass and main's four reads of events run
// over (legionseed.OneTreeSpec) and joins its nine trees into one (legionseed.JoinTrees), fails the
// test if it cannot, and answers Seed's Fixture, whose Roots are the nine trees' roots in tree
// order: the first is the one tree's root, and every later one now hangs under it.
func SeedOneTree(t testing.TB, pool *store.Pool, now time.Time) legionseed.Fixture {
	t.Helper()
	fixture := Seed(t, pool, legionseed.OneTreeSpec(now))
	if err := legionseed.JoinTrees(t.Context(), pool, fixture); err != nil {
		t.Fatalf("join the trees of %s into one: %v", fixture.Project, err)
	}
	t.Logf("joined the %d trees of %s under %s", len(fixture.Roots), fixture.Project, fixture.Roots[0])
	return fixture
}

// WriteOneTreeCases writes the events of legionseed.WriteOneTreeCases' cases over SeedOneTree's
// history fixture, fails the test if it cannot, and answers what it wrote.
func WriteOneTreeCases(t testing.TB, pool *store.Pool, fixture legionseed.Fixture) legionseed.OneTreeCases {
	t.Helper()
	cases, err := legionseed.WriteOneTreeCases(t.Context(), pool, fixture)
	if err != nil {
		t.Fatalf("write the cases of the one tree of %s: %v", fixture.Project, err)
	}
	t.Logf("wrote the cases of the one tree of %s on %v", fixture.Project, cases.Keys)
	return cases
}
