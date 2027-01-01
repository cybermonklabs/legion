//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func sessionsHeardWhileReading(t *testing.T, rig *testserver.HubRig) map[string]string {
	t.Helper()
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	defer core.DeliveryHubMuForTest(rig.Hub).Unlock()
	heard, reading := map[string]string{}, 0
	for _, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)) {
		if !core.DeliveryViewReadingForTest(view) {
			continue
		}
		reading++
		maps.Copy(heard, core.DeliveryViewHeardSessionsForTest(view))
	}
	if reading != 1 {
		t.Fatalf("views whose read is under way = %d, want the one this test holds", reading)
	}
	return heard
}

func hubSessionTitles(t *testing.T, body json.RawMessage) map[string]string {
	t.Helper()
	var read struct {
		SessionTitles map[string]string `json:"session_titles"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode a body's session_titles: %v", err)
	}
	return read.SessionTitles
}

func TestTheLiveHubKeepsASessionsNameWhenAnEventCarriesNoTitle(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Hold the project"})

	const (
		named    = "ses_release_sender"
		nameless = "ses_never_titled"
	)
	for index, session := range []string{named, nameless} {
		pr := apitest.HubPR(index+1, rig.Clock.Now().Add(-2*time.Hour))
		pr.Sessions = []string{session}
		apitest.UpsertPR(t, rig.Database, pr)
	}
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)
	if got := hubSessionTitles(t, held); got[named] != named || got[nameless] != nameless {
		t.Fatalf("the snapshot's session_titles = %v, want both sessions by their bare ids", got)
	}

	start := rig.Mark()
	titled := testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated",
		model.Actor{Kind: "session", ID: named, Origin: &model.ActorOrigin{SessionTitle: "Release sender"}}, model.UserStateEventPayload{}))
	rig.WaitForEvent(t, start, "the titled write on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == titled.ID
	})
	rig.PassQuiet(t)
	delta := conn.Delta(t, "t")
	if got := liveMapValues(t, delta, "session_titles"); got[named] != "Release sender" {
		t.Fatalf("the delta's session_titles = %v, want %s under the title it stamped", got, named)
	}
	held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, delta)

	start = rig.Mark()
	writeWithoutATitle(t, rig, named)
	rig.RequireNothingSentPastQuiet(t, conn, "two session writes that carry no title")
	if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("the writes carrying no title recomputed the view %d times, want none", n)
	}

	start = rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(3, rig.Clock.Now().Add(-time.Hour)))
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	writeWithoutATitle(t, rig, named)
	if heard := sessionsHeardWhileReading(t, rig); len(heard) != 0 {
		t.Fatalf("the held read heard %v, want nothing recorded for a write that carries no title", heard)
	}
	point.proceed()

	again := conn.Delta(t, "t")
	if title, changed := liveMapValues(t, again, "session_titles")[named]; changed && title != "Release sender" {
		t.Fatalf("the delta renames %s to %v, want the name it stamped kept", named, title)
	}
	held = testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, again, "")
	if got := hubSessionTitles(t, held); got[named] != "Release sender" || got[nameless] != nameless {
		t.Fatalf("the page holds session_titles = %v, want %s named %q and %s by its bare id", got, named, "Release sender", nameless)
	}
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 1 {
		t.Fatalf("recomputes for the merge and the titleless writes during its read = %d, want 1", n)
	}
}

func writeWithoutATitle(t *testing.T, rig *testserver.HubRig, session string) {
	t.Helper()
	start := rig.Mark()
	written := testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated",
		model.Actor{Kind: "session", ID: session}, model.UserStateEventPayload{}))
	rig.WaitForEvent(t, start, "the write carrying no origin on the hub's feed", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == written.ID
	})
	recordSessionTitles(t, rig.Database, time.Now().UTC(), map[string]string{session: ""})
	rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the write carrying an empty title")
}
