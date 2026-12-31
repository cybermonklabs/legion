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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

func issueFactsChange(project, issue string, closedBefore, closedAfter time.Time) delivery.Change {
	return delivery.Change{Seq: 1, Kind: delivery.ChangeKindIssueFacts, Repo: project, Ref: issue, TOld: &closedBefore, TNew: &closedAfter}
}

func boardViewShowing(project string, issues ...string) *core.DeliveryViewForTest {
	return viewShowingIssues(*core.NewDeliveryLiveSpecForTest(core.DeliveryLiveSpecFieldsForTest{Kind: core.LegionBoardViewForTest, Project: project}), issues)
}

func viewShowingIssues(spec core.DeliveryLiveSpecForTest, issues []string) *core.DeliveryViewForTest {
	view := core.NewDeliveryViewForTest(core.DeliveryViewFieldsForTest{Spec: spec, Issues: map[string]struct{}{}})
	for _, issue := range issues {
		core.DeliveryViewIssuesForTest(view)[issue] = struct{}{}
	}
	return view
}

// TestAnIssueFactsChangeTouchesTheLegionBoardOfItsProject: a write of one issue's stored Legion
// facts marks the Legion board of that issue's project and no other view at all. The board's
// answer reads no stored facts row, so its recompute sends nothing where nothing it shows moved;
// the mark is how the change log's outbox, which only the facts consumer and the filings write,
// still wakes a view while that consumer runs (TestTheHubDrainsBeforeItReadsTheLog).
//
// No delivery view is woken, whichever issue it names: no timeline, measures or pipeline answer
// can move when a facts row does. That matters on a burst: a build's whole read of a project
// rewrites every row whose values or writer moved, and the build a project's record names computes
// again every row the other build of a roll wrote, and each rewrite logs a change, so one such
// pass would otherwise force a whole Delivery recompute on every subscribed page.
func TestAnIssueFactsChangeTouchesTheLegionBoardOfItsProject(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	change := issueFactsChange("INFRA", "INFRA-7", now.Add(-26*time.Hour), now.Add(-2*time.Hour))

	type viewCase struct {
		what string
		view *core.DeliveryViewForTest
		want bool
	}
	tests := []viewCase{
		{"a Legion board of the project that shows the issue", boardViewShowing("INFRA", "INFRA-7", "INFRA-8"), true},
		{"a Legion board of the project that shows other issues", boardViewShowing("INFRA", "INFRA-8"), true},
		{"a Legion board of the project that shows none", boardViewShowing("INFRA"), true},
		{"a Legion board of another project", boardViewShowing("OPS", "OPS-7"), false},
	}
	for _, kind := range slices.Sorted(maps.Keys(core.DeliveryLiveKindsForTest)) {
		if kind == core.LegionBoardViewForTest {
			continue
		}
		for _, key := range []string{change.Ref, "INFRA-8"} {
			spec := *core.NewDeliveryLiveSpecForTest(core.DeliveryLiveSpecFieldsForTest{Kind: kind, Project: change.Repo, Issue: key, Preset: 7})
			tests = append(tests, viewCase{kind + " showing " + key, viewShowingIssues(spec, []string{key}), false})
		}
	}
	woken, left := 0, 0
	for _, test := range tests {
		got := core.DeliveryViewTouchedByForTest(test.view, change, now)
		if got != test.want {
			t.Errorf("%s: touchedBy = %t, want %t", test.what, got, test.want)
		}
		if got {
			woken++
		} else {
			left++
		}
	}
	t.Logf("a change of %s in %s: %d of %d views woken, %d left", change.Ref, change.Repo, woken, len(tests), left)
}

func TestAnIssueFilingsChangeRecomputesNoView(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	change := delivery.Change{Seq: 1, Kind: delivery.ChangeKindIssueFilings, Repo: "INFRA", Ref: "INFRA-7", TNew: &now}
	for kind := range core.DeliveryLiveKindsForTest {
		view := viewShowingIssues(*core.NewDeliveryLiveSpecForTest(core.DeliveryLiveSpecFieldsForTest{Kind: kind, Project: change.Repo, Issue: change.Ref, Preset: 7}), []string{change.Ref})
		if core.DeliveryViewTouchedByForTest(view, change, now) {
			t.Errorf("an issue_filings change touched the %s view", kind)
		}
	}
}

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
			if set, items, maps, counts := liveSections(delta); !slices.Equal(set, row.set) || len(items)+len(maps)+len(counts) != 0 {
				t.Fatalf("set, items, maps, counts = %v, %v, %v, %v, want %v and nothing else", set, items, maps, counts, row.set)
			}
		})
	}
}

func writeIssueFacts(t *testing.T, database *store.Store, project, issue, root string, first, last time.Time, closed *time.Time) {
	t.Helper()
	row := legionfacts.Row{
		Project: project, Issue: issue, UpdatedAt: time.Now().UTC(),
		ClosedFacts: metrics.ClosedFacts{IssueFacts: metrics.IssueFacts{
			OpenedAt: first, ClosedAt: closed, Root: root == issue, Tree: root, WorkFirstAt: &first, WorkLastAt: &last,
		}},
	}
	if _, err := legionfacts.WriteProject(t.Context(), database.Pool,
		legionfacts.ProjectWrite{Project: project, Rows: []legionfacts.Row{row}, Stated: []string{issue}}); err != nil {
		t.Fatalf("write the stored facts of %s: %v", issue, err)
	}
}

func recomputeOfView(t *testing.T, frame core.DeliveryLiveView, othersSeen ...string) func(core.DeliveryHubNoteForTest) bool {
	t.Helper()
	key := keyOfView(t, frame, othersSeen...)
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && core.DeliveryHubNoteViewForTest(&note) == key && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseChangeForTest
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
