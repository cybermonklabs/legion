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

// An observer is given each run whole; a second observer replaces it until the first is put back,
// and Observe(nil) leaves none set.
func TestTheObserverGetsEachRunAndCanBePutBack(t *testing.T) {
	// Not parallel: Observe sets the package's one observer.
	observeFor(t, nil)
	var first, second []Run
	if previous := Observe(func(r Run) { first = append(first, r) }); previous != nil {
		t.Fatal("Observe with no observer set returned an observer it replaced")
	}
	if !Observed() {
		t.Fatal("Observed() = false with an observer set")
	}
	want := run()
	Report(want)
	if len(first) != 1 || first[0] != want {
		t.Fatalf("the observer got %+v, want [%+v]", first, want)
	}

	replaced := Observe(func(r Run) { second = append(second, r) })
	if replaced == nil {
		t.Fatal("Observe over an observer returned nil, not the observer it replaced")
	}
	Report(Run{Database: "dispatch_test", Version: 15, Name: "backfill_ranks"})
	if len(first) != 1 || len(second) != 1 || second[0].Version != 15 {
		t.Fatalf("after a second Observe the first observer got %d runs and the second %+v, want 1 and one run of version 15", len(first), second)
	}

	Observe(replaced)
	Report(Run{Version: 16})
	if len(first) != 2 || first[1].Version != 16 || len(second) != 1 {
		t.Fatalf("after the first observer was put back it got %+v and the second %d runs, want a second run of version 16 and 1", first, len(second))
	}

	if Observe(nil) == nil {
		t.Fatal("Observe(nil) over an observer returned nil, not the observer it cleared")
	}
	if Observed() {
		t.Fatal("Observed() = true after Observe(nil)")
	}
	Report(Run{Version: 17})
	if len(first) != 2 || len(second) != 1 {
		t.Fatalf("a run reported after Observe(nil) reached an observer: %d and %d runs, want 2 and 1", len(first), len(second))
	}
}
