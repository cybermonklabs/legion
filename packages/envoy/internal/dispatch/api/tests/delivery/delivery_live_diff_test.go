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

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var liveLegionAt = time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)

func liveLegionIssue(phase string, since time.Time, role string, readAt time.Time) core.LegionIssueResponse {
	return core.LegionIssueResponse{
		Issue: "ACME-2", Project: "ACME", Configured: true, RunsRevision: 7,
		State: &core.LegionIssueStateForTest{
			Phase: phase, PhaseSince: since, PhaseStartSeen: true, Roles: []legion.RoleClaim{{Role: role, State: "working", InTurn: true}},
			Slot: new(0), BlockedBy: []string{}, Needs: []string{},
		},
		Read: &core.LegionIssueReadForTest{At: readAt, OK: true},
	}
}

func liveDiff(t *testing.T, held, next core.DeliveryLiveEncodedForTest) (core.DeliveryLiveDelta, bool) {
	t.Helper()
	delta, ok := core.DiffDeliveryBodyForTest(next, core.DeliveryLiveEncodedRevsForTest(&held))
	if got, want := testserver.LiveApply(t, held, delta), testserver.LiveDecoded(t, next); !reflect.DeepEqual(got, want) {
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

func TestAnIssueReadAgainWithNothingMovedSendsNothing(t *testing.T) {
	t.Parallel()
	issue := liveLegionIssue(legion.PhaseImplementing, liveLegionAt, "implementer", liveLegionAt)
	held := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	if delta, ok := liveDiff(t, held, testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)); ok {
		t.Fatalf("an unchanged issue sent %+v", delta)
	}
}

func TestAPageThatHoldsARevisionOfEachFieldIsSentOnlyTheOnesThatMoved(t *testing.T) {
	t.Parallel()
	issue := liveLegionIssue(legion.PhaseImplementing, liveLegionAt, "implementer", liveLegionAt)
	page := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	issue.RunsRevision++
	now := testserver.MustEncodeLive(t, core.LegionIssueViewForTest, issue)
	delta, ok := liveDiff(t, page, now)
	if set := slices.Sorted(maps.Keys(delta.Set)); !ok || !slices.Equal(set, []string{"runs_revision"}) {
		t.Fatalf("an issue whose runs alone moved sets %v, want the runs' revision alone", set)
	}
	if more, ok := core.DiffDeliveryBodyForTest(now, liveRevsAfter(page, delta)); ok {
		t.Errorf("after the delta the page is sent %+v more", more)
	}
}

// TestTheLiveFixturesAreWhatTheDiffWrites holds packages/contracts/fixtures/live, which the
// contracts' and the dashboard's Bun tests read, to the frames this package writes: the
// snapshot of one issue's Legion state, the delta of a phase that starts, which sends the state and
// the daemon's read, each whole, and the snapshot a page subscribing afterwards gets, whose body the
// delta gives when it is applied to the first; an error, the event feed's start, one of its
// events and its end, and an agent view's responder verdict, the one agent frame whose data Dispatch
// writes itself. `go test -tags testhooks -run TestTheLiveFixturesAreWhatTheDiffWrites -update`
// rewrites them.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets pmdoc's block ID generator for the whole process (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
func TestTheLiveFixturesAreWhatTheDiffWrites(t *testing.T) {
	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	legionHeld := testserver.MustEncodeLive(t, core.LegionIssueViewForTest,
		liveLegionIssue(legion.PhaseImplementing, liveLegionAt.Add(-3*time.Hour), "implementer", liveLegionAt.Add(-30*time.Second)))
	legionNext := testserver.MustEncodeLive(t, core.LegionIssueViewForTest,
		liveLegionIssue(legion.PhaseReviewing, legionNextAt.Add(-time.Minute), "reviewer", legionNextAt.Add(-30*time.Second)))
	legionDelta, ok := liveDiff(t, legionHeld, legionNext)
	if !ok {
		t.Fatal("the Legion issue's change sent no delta")
	}
	if set := slices.Sorted(maps.Keys(legionDelta.Set)); !slices.Equal(set, []string{"read", "state"}) {
		t.Fatalf("the Legion issue's delta sends the fields %v, want the read and the state", set)
	}
	legionDelta.Sub, legionDelta.Seq = "legion-issue-1", "0"

	event := testserver.LiveFixtureEventFrame(t)
	frames := map[string]any{
		"legion_issue_snapshot.json": core.DeliveryLiveEncodedSnapshotForTest(legionHeld, "legion-issue-1"),
		"legion_issue_delta.json":    legionDelta,
		"legion_issue_after.json":    core.DeliveryLiveEncodedSnapshotForTest(legionNext, "legion-issue-1"),
		"heartbeat.json":             core.LiveHeartbeatForTest,
		"error.json": dispatchwire.LiveError{
			Type: "error", Sub: "legion-issue-1", Code: "NOT_FOUND",
			Message: "not found",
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
