//go:build held_allocation_ownership

package held_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/intake/held"
)

func TestTheHeldCalibrationAllocationOwnership(t *testing.T) {
	runHeldAllocationOwnershipDiagnostic(t, false)
}

func TestTheHeldCalibrationAllocationOwnershipControl(t *testing.T) {
	runHeldAllocationOwnershipDiagnostic(t, true)
}

func runHeldAllocationOwnershipDiagnostic(t *testing.T, control bool) {
	t.Helper()
	server := startHeldServer(t)
	const count = 1024
	const shape = "long-sender"
	fill := server.control(t, proofCommand{Operation: "fill", Shape: shape, Count: count})
	if fill.Count != count {
		t.Fatalf("external fill: %d records, want %d", fill.Count, count)
	}
	role := "ownership"
	if control {
		role = "ownership-control"
	}
	cmd := exec.CommandContext(t.Context(), heldCopy(t))
	cmd.Env = append(os.Environ(), heldHelperRole+"="+role, "ENVOY_HELD_TEST_URL="+server.URL,
		"ENVOY_HELD_TEST_SHAPE="+shape, fmt.Sprintf("ENVOY_HELD_TEST_COUNT=%d", count), "GOMAXPROCS=2",
		"GODEBUG="+os.Getenv("GODEBUG")+",memprofilerate=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated %s: %v\n%s", role, err, output)
	}
	t.Logf("allocation-ownership diagnostic (not an ordinary calibration pass): %s", output)
	var report allocationOwnershipRead
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("isolated %s answer: %v", role, err)
	}
	if report.Error != "" {
		t.Fatal(report.Error)
	}
	for _, checkpoint := range []*allocationOwnershipCheckpoint{&report.Baseline, &report.Retained} {
		selected := 0
		for i, sample := range checkpoint.Samples {
			if !sample.Captured || !sample.Complete || sample.RequiredRecords != len(sample.Profile) {
				t.Fatalf("candidate %d lacks a complete bounded allocation profile", i)
			}
			if sample.Memory.HeapAlloc < checkpoint.Samples[selected].Memory.HeapAlloc {
				selected = i
			}
		}
		if checkpoint.Selected != selected {
			t.Fatalf("selected profile candidate=%d, want minimum-HeapAlloc candidate %d", checkpoint.Selected, selected)
		}
	}
	r := report.Calibration
	if r.Shape != shape || r.Count != count || r.ServerPID != server.PID || r.PID == server.PID ||
		r.Processors != 2 || r.Decodes != count || len(r.Stages) != 3 {
		t.Fatalf("wrong diagnostic population/process/occupancy: %+v", r)
	}
	if r.Baseline != int64(report.Baseline.Samples[report.Baseline.Selected].Memory.HeapAlloc) || r.Retained != report.HeapDelta {
		t.Fatal("reported calibration does not use the selected profile candidates' heap readings")
	}
	for _, stage := range r.Stages {
		if stage.Peak != [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute} {
			t.Fatalf("%s did not hold both configured refresh pools full: %+v", stage.Stage, stage)
		}
	}
	if control {
		var beforeBytes, afterBytes, beforeObjects, afterObjects int64
		for _, site := range report.Sites {
			for _, frame := range site.Frames {
				if strings.HasSuffix(frame.Function, ".allocationOwnershipRetainedControl") {
					if site.ObjectBytes != 65536 {
						t.Fatalf("retained control allocation size=%d, want 65536", site.ObjectBytes)
					}
					beforeBytes += site.BaselineBytes
					afterBytes += site.RetainedBytes
					beforeObjects += site.BaselineObjects
					afterObjects += site.RetainedObjects
					break
				}
			}
		}
		if beforeBytes != 0 || afterBytes != 65536 || beforeObjects != 0 || afterObjects != 1 {
			t.Fatalf("retained control site: bytes %d->%d objects %d->%d, want 0->65536 B and 0->1 objects", beforeBytes, afterBytes, beforeObjects, afterObjects)
		}
		adjusted := r
		adjusted.Retained -= afterBytes - beforeBytes
		if !t.Run("without identified retained site", func(t *testing.T) {
			assertRetainedCalibration(t, adjusted)
		}) {
			t.Fatal("retained-site control unqualified: the unchanged assertion rejects the otherwise identical row after deducting only the identified 65536 B")
		}
		t.Log("identified retained-site control: 0->65536 B and 0->1 objects; the unchanged assertion accepts the row without only that site's bytes")
		if t.Run("unchanged retained assertion", func(t *testing.T) {
			assertRetainedCalibration(t, r)
		}) {
			t.Fatal("retained-site control passed the unchanged retained assertion")
		}
		return
	}
	assertRetainedCalibration(t, r)
}
