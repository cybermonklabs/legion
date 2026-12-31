package legion

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A raise of a fence times its two locks under their rows: the activation lock and the project's
// gate, each with one wait and, after its commit, one hold.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestARaiseTimesTheFencesLocksByTheirRows(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	registry := metrics.New()
	advisorystore.Instrument(registry)
	result, err := RaiseFence(ctx, database.Pool, "TIMERS", 1, "lock timers test", RaiseHooks{})
	if err != nil || !result.Raised {
		t.Fatalf("raise the fence to 1: %+v, %v", result, err)
	}
	for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
		text := string(registry.Text(metric))
		for _, lock := range []string{"legion-fence-activation", "legion-fence-gate"} {
			if want := metric + `_count{lock="` + lock + `"} 1`; !strings.Contains(text, want+"\n") {
				t.Errorf("%s has no line %q after one raise; it reads:\n%s", metric, want, text)
			}
		}
	}
}
