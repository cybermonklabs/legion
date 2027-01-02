package outbox

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// TestTheMarkedExpiriesAreReadOnlyWithTheControllerDeliveryGate: a listener writes a marked expiry
// only for a copy it deferred to a controller holder, and controller claims need the controller
// delivery gate. So with the gate off the pass reads no marked expiries, though their table exists,
// and a reader that fails, as one does where the stream of kept notices is absent, does not fail the
// pass. The control turns the gate on: the pass reads them, and the reader's error fails the pass.
func TestTheMarkedExpiriesAreReadOnlyWithTheControllerDeliveryGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		gate   bool
		reads  int64
		failed bool
	}{
		{name: "gate off", gate: false, reads: 0, failed: false},
		{name: "control: gate on", gate: true, reads: 1, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			var exists bool
			if err := rig.database.Pool.QueryRow(t.Context(),
				`select to_regclass('public.outbox_marked_role_copy_expiries') is not null`).Scan(&exists); err != nil || !exists {
				t.Fatalf("the marked expiry table exists=%t (%v), want it there", exists, err)
			}
			var reads atomic.Int64
			deps := rig.deps()
			deps.ControllerDeliveryGate = tc.gate
			deps.ReadMarkedExpiries = func(context.Context, int) ([]bus.MarkedExpiryDelivery, error) {
				reads.Add(1)
				return nil, errors.New("no stream of kept notices")
			}
			_, failed := holding(t, deps).passKeptExpiries(t.Context(), unfenced{})
			if got := reads.Load(); got != tc.reads || failed != tc.failed {
				t.Fatalf("the pass read the marked expiries %d times and failed=%t, want %d reads and failed=%t",
					got, failed, tc.reads, tc.failed)
			}
		})
	}
}
