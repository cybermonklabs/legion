//go:build testhooks

package events

import (
	"fmt"
	"runtime"
	"testing"
	"weak"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The test reset hook reads the horizons NewHorizon made to check that it reset every horizon of
// its server, and names a horizon it left out by where it was made. So each horizon NewHorizon
// makes is listed with the HorizonDB it was given and the file and line of its caller, the file
// named from internal/dispatch, and the record keeps none alive: a horizon nothing holds leaves
// the list once a collection has reclaimed it.
func TestNewHorizonRecordsEachHorizonWithItsDatabaseAndSite(t *testing.T) {
	// Not parallel: it runs runtime.GC, a collection of the whole test process's heap.
	made := recordedHorizon(t, &scriptedHorizonDB{})
	testwait.Eventually(t, "a horizon nothing holds to leave MadeHorizons after a collection", func() bool {
		runtime.GC()
		_, listed := madeHorizonOf(made)
		return !listed
	})
}

// recordedHorizon makes a horizon on db, fails t unless MadeHorizons lists it with db and the file
// and line of its NewHorizon call, and answers it through a weak pointer alone, so its caller holds
// nothing that keeps it alive.
//
//go:noinline
func recordedHorizon(t *testing.T, db HorizonDB) weak.Pointer[Horizon] {
	t.Helper()
	horizon := NewHorizon(db)
	_, _, line, _ := runtime.Caller(0)
	want := MadeHorizon{Horizon: horizon, DB: db, Site: fmt.Sprintf("events/horizon_testhooks_test.go:%d", line-1)}
	got, listed := madeHorizonOf(weak.Make(horizon))
	if !listed {
		t.Fatalf("MadeHorizons does not list the horizon NewHorizon just made (want %+v)", want)
	}
	if got != want {
		t.Fatalf("MadeHorizons lists the horizon NewHorizon just made as %+v, want %+v", got, want)
	}
	return weak.Make(horizon)
}

// madeHorizonOf is the entry MadeHorizons lists for the horizon made points at, if it lists one.
//
//go:noinline
func madeHorizonOf(made weak.Pointer[Horizon]) (MadeHorizon, bool) {
	for _, m := range MadeHorizons() {
		if weak.Make(m.Horizon) == made {
			return m, true
		}
	}
	return MadeHorizon{}, false
}
