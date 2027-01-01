//go:build testhooks

package delivery_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

// TestWhatTheLegionViewSendsForEachChange: the board is sent field by field, each whole, and a
// recompute that moved only the clock sends nothing: the body's computed_at is left out of every
// delta, and the telemetry block's revision leaves out its window, the seven days up to the read.
// A card that moves sends the columns, and a number of the event store that moves sends the
// telemetry block, with the window of the recompute that sent it.
func TestWhatTheLegionViewSendsForEachChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	const key = "ACME-1"
	body := func(column, phase string, minutes float64, clock time.Time) core.LegionBoardResponseForTest {
		population := core.NewLegionBoardPopulationForTest(core.LegionBoardPopulationFieldsForTest{
			Project: "ACME",
			Cards:   map[string][]core.LegionBoardCardForTest{column: {{Key: key, Phase: phase}}},
			Telemetry: core.LegionBoardTelemetryForTest{
				State:  core.TelemetryConfiguredForTest,
				Window: delivery.DeliveryWindowView{From: clock.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest), To: clock},
				Segments: []telemetry.IssueSegment{{
					Project: "ACME", IssueKey: key, Kind: "stage", Segment: "implementing", Segments: 1, Minutes: &minutes, ComputedAt: &at,
				}},
				Stages: []telemetry.IssueStage{}, StageStats: []telemetry.StageStat{}, TypeSummaries: []telemetry.TypeSummary{},
			},
		})
		return core.LegionBoardComputeForTest(population, clock)
	}
	held := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, body(legion.ColumnImplementing, legion.PhaseImplementing, 60, at))
	for _, row := range []struct {
		name  string
		after core.LegionBoardResponseForTest
		set   []string
	}{
		{"only the clock moves", body(legion.ColumnImplementing, legion.PhaseImplementing, 60, later), nil},
		{"a card moves", body(legion.ColumnTesting, legion.PhaseTesting, 60, later), []string{"columns"}},
		{"a number moves", body(legion.ColumnImplementing, legion.PhaseImplementing, 120, later), []string{"telemetry"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			delta, sent := core.DiffDeliveryBodyForTest(testserver.MustEncodeLive(t, core.LegionBoardViewForTest, row.after), core.DeliveryLiveEncodedRevsForTest(&held))
			if sent != (row.set != nil) {
				t.Fatalf("sent = %t, want %t: %+v", sent, row.set != nil, delta)
			}
			if !sent {
				return
			}
			if set := slices.Sorted(maps.Keys(delta.Set)); !slices.Equal(set, row.set) {
				t.Fatalf("the delta sets %v, want %v and nothing else", set, row.set)
			}
		})
	}
}

func keyOfView(t *testing.T, frame core.DeliveryLiveView, othersSeen ...string) string {
	t.Helper()
	spec, refusal := core.ParseDeliveryLiveViewForTest(frame)
	if refusal == nil && core.DeliveryLiveSpecKindForTest(&spec) == core.LegionBoardViewForTest {
		seen := append([]string{core.DeliveryLiveSpecProjectForTest(&spec)}, othersSeen...)
		slices.Sort(seen)
		refusal = core.DeliveryLiveSpecSeenByForTest(&spec, seen)
	}
	if refusal != nil {
		t.Fatalf("read the %s view: %+v", frame.Kind, refusal)
	}
	return core.DeliveryLiveSpecKeyForTest(&spec)
}
