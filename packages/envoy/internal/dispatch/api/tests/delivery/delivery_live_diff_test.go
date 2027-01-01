//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

var liveLegionAt = time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)

func liveLegionBoard(at time.Time, started bool) core.LegionBoardResponseForTest {
	grown := at.Sub(liveLegionAt).Minutes()
	cards := map[string][]core.LegionBoardCardForTest{
		legion.ColumnImplementing: {{
			Key: "ACME-2", Title: "The implementer's child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseImplementing, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Slot: new(0),
			Roles: []string{"implementer"}, BlockedBy: []string{}, Needs: []string{}, SlotUse: new(legion.SlotUseWorking), Tree: "ACME-1",
		}},
		legion.ColumnAwaitingChildren: {{
			Key: "ACME-1", Title: "The parent waiting on its child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseAwaitingChildren, PhaseSince: new(liveLegionAt.Add(-4 * time.Hour)), Roles: []string{},
			BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			Waiting: &core.LegionBoardWaitingForTest{
				Reason: legion.WaitingBlocked, Since: new(liveLegionAt.Add(-4 * time.Hour)),
				BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			},
			Tree: "ACME-1",
		}},
	}
	queued := core.LegionBoardCardForTest{
		Key: "ACME-3", Title: "The queued root", Priority: new(2), ResolvedPriority: new(2),
		Phase: legion.PhaseAdmitted, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Roles: []string{},
		BlockedBy: []string{}, Needs: []string{}, Tree: "ACME-3",
	}
	segments := []telemetry.IssueSegment{
		{Project: "ACME", IssueKey: "ACME-1", IssueType: "task", Kind: "stage", Segment: "design", Segments: 1, Minutes: new(120.0), ComputedAt: new(liveLegionAt.Add(-10 * time.Minute))},
		{Project: "ACME", IssueKey: "ACME-2", IssueType: "task", Kind: "stage", Segment: "implementing", Segments: 1, Minutes: new(180 + grown), Open: 1, ComputedAt: new(liveLegionAt.Add(-10 * time.Minute))},
	}
	slots := 1
	if started {
		queued.Slot, queued.Roles, queued.SlotUse = new(1), []string{"architect"}, new(legion.SlotUseWorking)
		cards[legion.ColumnDesign] = []core.LegionBoardCardForTest{queued}
		segments = append(segments, telemetry.IssueSegment{
			Project: "ACME", IssueKey: "ACME-3", IssueType: "task", Kind: "stage", Segment: "design", Segments: 1, Minutes: new(15.0), Open: 1, ComputedAt: new(at.Add(-time.Minute)),
		})
		slots = 2
	} else {
		queued.WaitingPlace = new(1)
		queued.Waiting = &core.LegionBoardWaitingForTest{Reason: legion.WaitingReady, Since: new(liveLegionAt.Add(-3 * time.Hour)), BlockedBy: []string{}, Needs: []string{}}
		cards[legion.ColumnQueue] = []core.LegionBoardCardForTest{queued}
	}
	columns := make([]core.LegionBoardColumnForTest, 0, len(legion.Columns))
	for _, column := range legion.Columns {
		held := cards[column.ID]
		if held == nil {
			held = []core.LegionBoardCardForTest{}
		}
		columns = append(columns, core.LegionBoardColumnForTest{ID: column.ID, Label: core.LegionBoardColumnLabelsForTest[column.ID], Cards: held})
	}
	header := core.LegionBoardHeaderForTest{
		SlotsInUse: slots, SlotCap: new(3), Trees: 2, QueueLength: len(cards[legion.ColumnQueue]),
		ReadAt: new(at.Add(-30 * time.Second)), ReadOK: true,
	}
	numbers := core.LegionBoardTelemetryForTest{
		State:    core.TelemetryConfiguredForTest,
		Window:   delivery.DeliveryWindowView{From: at.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest), To: at},
		Segments: segments,
		Stages: []telemetry.IssueStage{{
			Project: "ACME", IssueKey: "ACME-2", IssueType: "task", Stage: "implementing", Visits: 2, OpenVisits: 1,
			Minutes: new(45.0), SendBacks: 1, RepeatVisits: 1, RepeatMinutes: new(0.0), OpenSince: new(liveLegionAt.Add(-3 * time.Hour)), ComputedAt: new(liveLegionAt.Add(-10 * time.Minute)),
		}},
		StageStats: []telemetry.StageStat{{
			Project: "ACME", IssueType: "task", Kind: "stage", Segment: "implementing", Ended: 4,
			P50Minutes: new(90.0), P90Minutes: new(240.0), Hours: new(9.5), Share: new(0.5),
		}},
		TypeSummaries: []telemetry.TypeSummary{{
			Project: "ACME", IssueType: "task", Finished: 4, FinishedLast7Days: 4, P50HoursToFinish: new(20.0),
			P90HoursToFinish: new(48.0), OpenVisits: 2, OldestOpenVisitMinutes: new(240.0), OpenVisitMinutes: []float64{240, 180},
			LargestSegment: new("implementing"), LargestShare: new(0.5),
		}},
	}
	return core.LegionBoardResponseForTest{
		Project: "ACME", Header: header, Columns: columns, Telemetry: numbers,
		Settings: map[string]json.RawMessage{"max_slots": json.RawMessage(`3`)}, ComputedAt: at,
	}
}

func liveDiff(t *testing.T, held, next core.DeliveryLiveEncodedForTest) (core.DeliveryLiveDelta, bool) {
	t.Helper()
	delta, ok := core.DiffDeliveryBodyForTest(next, core.DeliveryLiveEncodedRevsForTest(&held))
	if got, want := testserver.LiveComparable(t, testserver.LiveApply(t, held, delta)), testserver.LiveComparable(t, next); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta does not land on the next body:\napplied: %v\nnext:    %v", got, want)
	}
	if got, want := liveRevsAfter(held, delta), core.DeliveryLiveEncodedRevsForTest(&next); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta's revisions do not land on the next body's:\napplied: %v\nnext:    %v", got, want)
	}
	return delta, ok
}

func liveRevsAfter(held core.DeliveryLiveEncodedForTest, delta core.DeliveryLiveDelta) core.DeliveryLiveRevs {
	fields := maps.Clone(core.DeliveryLiveEncodedRevsForTest(&held).Fields)
	maps.Copy(fields, delta.Revs.Fields)
	return core.DeliveryLiveRevs{Fields: fields}
}

func TestABoardReadAgainWithNothingMovedSendsNothing(t *testing.T) {
	t.Parallel()
	board := liveLegionBoard(liveLegionAt, false)
	held := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, board)
	if delta, ok := liveDiff(t, held, testserver.MustEncodeLive(t, core.LegionBoardViewForTest, board)); ok {
		t.Fatalf("an unchanged board sent %+v", delta)
	}
	board.ComputedAt = liveLegionAt.Add(5 * time.Minute)
	board.Telemetry.Window.To = board.ComputedAt
	if delta, ok := liveDiff(t, held, testserver.MustEncodeLive(t, core.LegionBoardViewForTest, board)); ok {
		t.Errorf("a board read again five minutes later, with nothing else moved, sent %+v", delta)
	}
}

func TestAPageThatHoldsARevisionOfEachFieldIsSentOnlyTheOnesThatMoved(t *testing.T) {
	t.Parallel()
	board := liveLegionBoard(liveLegionAt, false)
	page := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, board)
	board.Settings = map[string]json.RawMessage{"max_slots": json.RawMessage(`4`)}
	now := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, board)
	delta, ok := liveDiff(t, page, now)
	if set := slices.Sorted(maps.Keys(delta.Set)); !ok || !slices.Equal(set, []string{"settings"}) {
		t.Fatalf("a board whose settings alone moved sets %v, want the settings alone", set)
	}
	if more, ok := core.DiffDeliveryBodyForTest(now, liveRevsAfter(page, delta)); ok {
		t.Errorf("after the delta the page is sent %+v more", more)
	}
}

// TestTheLiveFixturesAreWhatTheDiffWrites holds packages/contracts/fixtures/live, which the
// contracts' and the dashboard's Bun tests read, to the frames this package writes: a Legion board's
// snapshot, the delta of a root that starts, which sends the columns, the header and the event
// store's numbers that moved, each whole, and the snapshot a page subscribing afterwards gets, whose
// body the delta gives when it is applied to the first; an error, the event feed's start, one of its
// events and its end, and an agent view's responder verdict, the one agent frame whose data Dispatch
// writes itself. `go test -tags testhooks -run TestTheLiveFixturesAreWhatTheDiffWrites -update`
// rewrites them.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets pmdoc's block ID generator for the whole process (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
func TestTheLiveFixturesAreWhatTheDiffWrites(t *testing.T) {
	legionHeld := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(liveLegionAt, false))
	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	legionNext := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(legionNextAt, true))
	legionDelta, ok := liveDiff(t, legionHeld, legionNext)
	if !ok {
		t.Fatal("the Legion board's change sent no delta")
	}
	if set := slices.Sorted(maps.Keys(legionDelta.Set)); !slices.Equal(set, []string{"columns", "header", "telemetry"}) {
		t.Fatalf("the Legion board's delta sends the fields %v, want the columns, the header and the telemetry", set)
	}
	legionSnapshotAt, legionChangedAt := liveLegionAt.Add(-time.Minute), legionNextAt.Add(-time.Minute)
	legionDelta.Sub, legionDelta.Seq, legionDelta.ChangedAt = "legion-1", "42", &legionChangedAt

	event := testserver.LiveFixtureEventFrame(t)
	frames := map[string]any{
		"legion_snapshot.json": core.DeliveryLiveEncodedSnapshotForTest(legionHeld, "legion-1", 41, &legionSnapshotAt),
		"legion_delta.json":    legionDelta,
		"legion_after.json":    core.DeliveryLiveEncodedSnapshotForTest(legionNext, "legion-1", 42, &legionChangedAt),
		"heartbeat.json":       core.LiveHeartbeatForTest,
		"error.json": dispatchwire.LiveError{
			Type: "error", Sub: "legion-1", Code: "LEGION_NOT_CONFIGURED",
			Message: core.LegionNotConfigured(core.ApiV2),
		},
		"events_start.json": access.LiveEventsStartForTest("events-1", 41, true),
		"event.json":        event,
		"ended.json":        access.LiveEndedForTest("events-1", access.LiveEndedBehindForTest),
		"agent.json":        access.LiveAgentFrameForTest("agent-1", access.AgentEventResponderForTest, access.ResponderEventForTest(true)),
	}
	for name, frame := range frames {
		got, err := json.MarshalIndent(frame, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		got = append(got, '\n')
		path := filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "live", name)
		if *apitest.UpdateFixtures {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (run with -update to write it): %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the frame the diff writes (run with -update):\n%s", path, got)
		}
	}
}

// TestTheClientLiveFixturesAreFramesTheSocketReads holds the page's frames in
// packages/contracts/fixtures/live, which the contracts' Bun tests hold to LiveSubscribe and
// LiveUnsubscribe key for key, to what the socket reads: each decodes into the struct the socket
// decodes it into, and each subscribe's resume decodes as its view's kind's. The decode here
// refuses a member the struct does not declare, where the socket ignores one
// (decodeSocketClientFrame, so a newer build's page is served): a key the contract gains that the
// server does not read fails here, rather than reaching every page as a member the server quietly
// drops.
func TestTheClientLiveFixturesAreFramesTheSocketReads(t *testing.T) {
	t.Parallel()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "live", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return data
	}
	for name, kind := range map[string]string{
		"subscribe_legion_issue.json": core.LegionIssueViewForTest,
		"subscribe_events.json":       access.LiveEventsViewForTest,
		"subscribe_agent.json":        access.LiveAgentViewForTest,
	} {
		frame := apitest.DecodeSocketFrameAs[access.LiveSubscribe](t, read(name))
		if frame.Type != "subscribe" || frame.Sub == "" || frame.View.Kind != kind {
			t.Errorf("%s = %+v, want a subscribe to a %s view", name, frame, kind)
			continue
		}
		var err error
		complete := false
		switch kind {
		case core.LegionIssueViewForTest:
			var resume *core.DeliveryLiveResume
			resume, err = access.DecodeLiveResumeForTest[core.DeliveryLiveResume](frame.Resume)
			complete = resume != nil && frame.View.Issue != nil
		case access.LiveEventsViewForTest:
			var resume *core.EventsLiveResume
			resume, err = access.DecodeLiveResumeForTest[core.EventsLiveResume](frame.Resume)
			complete = resume != nil
		case access.LiveAgentViewForTest:
			complete = !access.HasLiveResumeForTest(frame.Resume) && frame.View.SessionID != nil
		}
		if err != nil || !complete {
			t.Errorf("%s = %+v with resume %s, want every member its view's kind takes, as that kind's (%v)", name, frame, frame.Resume, err)
		}
	}
	unsubscribe := apitest.DecodeSocketFrameAs[access.LiveUnsubscribe](t, read("unsubscribe.json"))
	if unsubscribe.Type != "unsubscribe" || unsubscribe.Sub == "" {
		t.Errorf("unsubscribe.json = %+v, want an unsubscribe the socket reads", unsubscribe)
	}
}
