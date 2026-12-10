package redeliver_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
)

// Dispatch's sweep skips the stopped marker (redeliver.StoppedKey): a running sweep and an
// operator's sweep of a window of its own, beside a failed delivery they redeliver, decide nothing
// of the marker and write nothing over it, so the marker a stopped replica wrote reads back with
// the revision and the value it was written at, as the processor and the replica's rewrite read
// it.
func TestDispatchsSweepSkipsTheMarker(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	written := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	revision, err := redeliver.WriteStopped(h.state, "example-replica", written)
	if err != nil {
		t.Fatalf("write the stopped marker: %v", err)
	}
	h.fail("guid-beside-the-marker", http.StatusServiceUnavailable, time.Minute)

	for _, opts := range []redeliver.Options{{}, {Since: h.clock.Now().Add(-time.Hour)}} {
		report := h.sweep(opts)
		for _, decision := range report.Decisions {
			if decision.GUID == redeliver.StoppedKey {
				t.Errorf("a sweep (%+v) decided the stopped marker as a delivery: %+v", opts, decision)
			}
		}
		if outcome(report, "guid-beside-the-marker") == "" {
			t.Errorf("a sweep (%+v) decided nothing of the failed delivery beside the marker", opts)
		}
		h.clock.Advance(3 * time.Minute)
	}
	if got := h.requests(); len(got) != 1 {
		t.Errorf("redelivery requests %v, want the one failed delivery's", got)
	}
	entry, err := h.state.Get(redeliver.StoppedKey)
	if err != nil {
		t.Fatalf("read the stopped marker after the sweeps: %v", err)
	}
	if entry.Revision() != revision {
		t.Errorf("the stopped marker's revision after the sweeps = %d, want %d: a sweep wrote over it", entry.Revision(), revision)
	}
	stopped, held, err := redeliver.ReadStopped(h.state)
	if err != nil || !held || stopped != (redeliver.Stopped{Replica: "example-replica", At: written}) {
		t.Errorf("the stopped marker read back as %+v, held %t, %v; want example-replica's of %s", stopped, held, err, written)
	}
	if !slices.Contains(h.keys(), redeliver.StoppedKey) {
		t.Errorf("the bucket's keys %v hold no stopped marker", h.keys())
	}
}
