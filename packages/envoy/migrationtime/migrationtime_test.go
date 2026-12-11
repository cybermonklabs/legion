package migrationtime

import (
	"testing"
	"time"
)

// run is a migration as a daemon store reports one: a timestamp version wider than an int32.
func run() Run {
	return Run{
		Database: "legion_test_0123abcd",
		Version:  20261117064152,
		Name:     "add_issue_ranks",
		Start:    time.Date(2026, 12, 4, 15, 32, 34, 271045000, time.UTC),
		Seconds:  0.125,
		Failed:   true,
	}
}

// observeFor sets fn as the observer until t ends, and then puts back the observer it replaced.
func observeFor(t *testing.T, fn func(Run)) {
	t.Helper()
	previous := Observe(fn)
	t.Cleanup(func() { Observe(previous) })
}

// With no observer set, as in every production process, a reporting place asks Observed, which
// answers false, and Report gives the run to no one; neither allocates.
func TestNoObserverIsSetAndThePathAllocatesNothing(t *testing.T) {
	// Not parallel: Observe sets the package's one observer.
	observeFor(t, nil)
	if Observed() {
		t.Fatal("Observed() = true with no observer set")
	}
	Report(run())

	r := run()
	if allocs := testing.AllocsPerRun(100, func() {
		if Observed() {
			Report(r)
		}
	}); allocs != 0 {
		t.Errorf("a reporting place with no observer set allocates %v times a migration, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() { Report(r) }); allocs != 0 {
		t.Errorf("Report with no observer set allocates %v times, want 0", allocs)
	}
}
