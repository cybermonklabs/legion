//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func legionIssueSubscription(key string) core.DeliveryLiveView {
	return core.DeliveryLiveView{Kind: issueLegionKind, Issue: apitest.IssueMember(key)}
}

const legionIssueSub = "i"

func notified(channel, payload string) func(core.DeliveryHubNoteForTest) bool {
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "notified" && core.DeliveryHubNoteChannelForTest(&note) == channel && core.DeliveryHubNotePayloadForTest(&note) == payload
	}
}

type legionIssuePage struct {
	hub  string
	rig  *testserver.HubRig
	conn *testserver.FakeLiveConn
	key  string
	view string
	held json.RawMessage
}

func openLegionIssuePage(t *testing.T, hub string, rig *testserver.HubRig, key string) *legionIssuePage {
	t.Helper()
	view := legionIssueSubscription(key)
	spec, refusal := core.ParseDeliveryLiveViewForTest(view)
	if refusal != nil {
		t.Fatalf("the legion_issue view of %s: refusal = %+v, want none", key, refusal)
	}
	page := &legionIssuePage{hub: hub, rig: rig, conn: testserver.NewFakeLiveConn(), key: key, view: core.DeliveryLiveSpecKeyForTest(&spec)}
	rig.Hub.Subscribe(page.conn, testserver.SubscribeFrame(legionIssueSub, view))
	snapshot := page.conn.Snapshot(t, legionIssueSub)
	requireLegionNames(t, key, apitest.DecodeLegionIssue(t, snapshot.Body))
	apitest.RequireSameBody(t, "hub "+hub+"'s snapshot of "+key, snapshot.Body,
		apitest.GetBody(t, rig.Handler, "/api/v1/issues/"+key+"/legion"))
	page.held = snapshot.Body
	return page
}

func (p *legionIssuePage) Answer(t *testing.T) apitest.WireLegionIssue {
	t.Helper()
	return apitest.DecodeLegionIssue(t, p.held)
}

func (p *legionIssuePage) what() string { return p.key + " at hub " + p.hub }

func (p *legionIssuePage) Next(t *testing.T, stored time.Time, set ...string) apitest.WireLegionIssue {
	t.Helper()
	delta, sent := p.conn.DeltaSent(t, legionIssueSub)
	took := sent.Sub(stored)
	t.Logf("hub %s sent %s's delta %v after its store", p.hub, p.key, took.Round(time.Millisecond))
	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatalf("encode %s's delta: %v", p.what(), err)
	}
	if len(delta.Items) != 0 || len(delta.Maps) != 0 || len(delta.Counts) != 0 ||
		len(delta.Revs.Items) != 0 || len(delta.Revs.Maps) != 0 || len(delta.Revs.Counts) != 0 {
		t.Fatalf("L-14: %s's delta carries a list, a map or a count, which the issue's body has none of: %s", p.what(), raw)
	}
	for _, members := range [][]string{slices.Collect(maps.Keys(delta.Set)), slices.Collect(maps.Keys(delta.Revs.Fields))} {
		for _, member := range members {
			if !slices.Contains(apitest.WireLegionIssueMembers, member) {
				t.Fatalf("L-14: %s's delta names %q, which is no member of the issue's body: %s", p.what(), member, raw)
			}
		}
	}
	if got, want := slices.Sorted(maps.Keys(delta.Set)), slices.Sorted(slices.Values(set)); !slices.Equal(got, want) {
		t.Fatalf("%s's delta sets %v, want %v: %s", p.what(), got, want, raw)
	}
	p.held = testserver.RequireLandsOnRead(t, p.rig.Handler, p.rig.Database, issueLegionKind, p.held, delta, "")
	answer := p.Answer(t)
	requireLegionNames(t, p.key, answer)
	return answer
}

func (p *legionIssuePage) step(t *testing.T, stored time.Time, body legionIssueBody, set ...string) apitest.WireLegionIssue {
	t.Helper()
	answer := p.Next(t, stored, set...)
	requireLegionBody(t, p.what(), answer, body)
	return answer
}

func (p *legionIssuePage) runsRise(t *testing.T, stored time.Time, body legionIssueBody, what string) {
	t.Helper()
	before := p.Answer(t).RunsRevision
	if after := p.step(t, stored, body, "runs_revision").RunsRevision; after <= before {
		t.Fatalf("%s: %s's runs revision went from %d to %d, want it to rise", what, p.what(), before, after)
	}
}

func (p *legionIssuePage) Mark(t *testing.T) int {
	t.Helper()
	settleLegionHub(t, p.rig)
	return p.rig.Mark()
}

func settleLegionHub(t *testing.T, rig *testserver.HubRig) {
	t.Helper()
	if rig.Clock.StandsStill() {
		passLegionDue(t, rig)
		return
	}
	rig.Settle(t)
}

func (p *legionIssuePage) unread(t *testing.T, start int, row, channel, payload string) {
	t.Helper()
	p.rig.WaitFor(t, start, fmt.Sprintf("%s: hub %s to route the notification on %s of %q", row, p.hub, channel, payload), notified(channel, payload))
	if owed := p.rig.OwesView(p.view); owed != "" {
		t.Fatalf("%s: once hub %s routed the notification on %s of %q, it owes %s's view (%s) %s, want nothing", row, p.hub, channel, payload, p.key, p.view, owed)
	}
	p.conn.Empty(t, row+", at "+p.what())
	p.requireNoRecomputeSince(t, start, row)
}

func (p *legionIssuePage) requireNoRecomputeSince(t *testing.T, start int, row string) {
	t.Helper()
	if n := p.rig.Count(start, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && core.DeliveryHubNoteViewForTest(&note) == p.view
	}); n != 0 {
		t.Fatalf("%s: hub %s began %d recomputes of %s's view (%s) since its mark, want 0", row, p.hub, n, p.key, p.view)
	}
}

func announce(t *testing.T, rig *testserver.HubRig, project string) time.Time {
	t.Helper()
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, project)
	return time.Now()
}

func TestAnIssuesLegionLiveView(t *testing.T) {
	t.Parallel()
	legionLiveViewRows(t)
}

func legionLiveViewRows(t *testing.T) {
	var blind atomic.Bool
	var dials apitest.ListenerDials
	handlerA, databaseA, depsA := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := testserver.HubOn(t, handlerA, databaseA, depsA, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		dial := (*core.DeliveryHubDialForTest(hub))
		(*core.DeliveryHubDialForTest(hub)) = dials.Wrap(func(ctx context.Context) (*pgx.Conn, error) {
			if blind.Load() {
				return nil, context.DeadlineExceeded
			}
			return dial(ctx)
		})
		(*core.DeliveryHubBackoffForTest(hub)) = func(int) time.Duration { return 50 * time.Millisecond }
	})
	handlerB, databaseB, depsB := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.SecondProcess(t, rig.Database)})
	rigB := testserver.HubOn(t, handlerB, databaseB, depsB, testserver.NewStillHubClock(), nil)
	notesAt := func() [2]int { return [2]int{rig.Mark(), rigB.Mark()} }
	passQuietWindow := func(from [2]int, channel, payload string) {
		t.Helper()
		for i, hub := range []*testserver.HubRig{rig, rigB} {
			passLegionQuietWindow(t, hub, fmt.Sprintf("hub %c", 'A'+i), from[i], channel, payload)
		}
	}

	apitest.SeedLegionProjects(t, rig.Handler, "LIVE", "OTHER", "BARE")
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
	}
	for number, title := range map[int]string{
		1: "The issue the page shows", 2: "Another issue of its project",
		3: "The first root in the line", 4: "The second root in the line",
		5: "The root waiting on an ask",
	} {
		apitest.SeedLegionIssue(t, rig.Database, "LIVE", number, title, string(rune('a'+number)), nil, "")
	}
	apitest.SeedLegionIssue(t, rig.Database, "OTHER", 1, "An issue of another project", "a", nil, "")
	apitest.SeedLegionIssue(t, rig.Database, "BARE", 1, "An issue of a project that names no daemon", "a", nil, "")
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	tick := func() time.Time {
		at = at.Add(time.Minute)
		return at
	}
	observe := func(project, key, field, value string, when time.Time) {
		t.Helper()
		apitest.SeedLegionObservation(t, rig.Database, project, key, field, value, when)
	}
	claim := legion.ClaimFieldPrefix
	started := tick()
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"planning"`, started)
	observe("LIVE", "LIVE-1", claim+"architect", `"working"`, started)
	observe("LIVE", "LIVE-1", claim+"tester", `"idle"`, started)
	for _, key := range []string{"LIVE-2", "LIVE-3", "LIVE-4"} {
		observe("LIVE", key, legion.FieldPhase, `"admitted"`, started)
	}
	observe("LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-4", "LIVE-1"], "blocked": []}`, started)
	observe("LIVE", "LIVE-5", legion.FieldPhase, `"awaiting_person"`, started)
	observe("LIVE", "LIVE-5", legion.FieldWaitingOn, `{"kind":"ask","ask":"8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b",`+
		`"since":"2026-11-23T08:40:00Z","answeredAt":"2026-11-23T08:55:00Z","answeredBy":"ask","url":"https://dispatch.example/asks/1"}`, started)
	observe("OTHER", "OTHER-1", legion.FieldPhase, `"planning"`, started)
	observe("BARE", "BARE-1", legion.FieldPhase, `"implementing"`, started)
	observe("BARE", "BARE-1", claim+"implementer", `"working"`, started)
	observe("BARE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 1, "active": ["BARE-1"], "waiting": [], "blocked": []}`, started)
	firstRead := tick()
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		apitest.SeedLegionRead(t, rig.Database, project, firstRead, "")
	}
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("remove BARE's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}

	state := legionIssueWant{
		phase: "planning", since: started,
		roles: []apitest.WireLegionRole{{Role: "architect", State: "working"}, {Role: "tester", State: "idle"}},
		line:  &apitest.WireLegionWaitingLine{Place: 3, Length: 3}, blockedBy: []string{},
	}
	body := legionIssueBody{configured: true, state: &state, read: &apitest.WireLegionRead{At: firstRead, OK: true}}
	pages := []*legionIssuePage{openLegionIssuePage(t, "A", rig, "LIVE-1"), openLegionIssuePage(t, "B", rigB, "LIVE-1")}
	for _, page := range pages {
		requireLegionBody(t, page.what(), page.Answer(t), body)
	}
	waits := legionIssueBody{configured: true, read: &apitest.WireLegionRead{At: firstRead, OK: true}, state: &legionIssueWant{
		phase: "awaiting_person", since: started, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		waitingOn: map[string]any{
			"kind": "ask", "ask": "8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b", "since": "2026-11-23T08:40:00Z",
			"answered_at": "2026-11-23T08:55:00Z", "answered_by": "ask",
		},
	}}
	for _, page := range []*legionIssuePage{openLegionIssuePage(t, "A", rig, "LIVE-5"), openLegionIssuePage(t, "B", rigB, "LIVE-5")} {
		requireLegionBody(t, page.what(), page.Answer(t), waits)
	}
	rig.WaitFor(t, 0, "hub A's listener's first connection", testserver.ListenerConnected)
	rigB.WaitFor(t, 0, "hub B's listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, rig)
	settleLegionHub(t, rigB)

	state.phase, state.since, state.seen = "implementing", tick(), true
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"implementing"`, state.since)
	body.read = &apitest.WireLegionRead{At: tick(), OK: true}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", body.read.At, "")
	from := notesAt()
	stored := announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read", "state")
	}

	state.roles = []apitest.WireLegionRole{{Role: "architect", State: "working"}, {Role: "tester", State: "working"}}
	observe("LIVE", "LIVE-1", claim+"tester", `"working"`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	state.slot = new(1)
	observe("LIVE", "LIVE-1", legion.FieldSlot, `1`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	state.line = &apitest.WireLegionWaitingLine{Place: 2, Length: 3}
	observe("LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-1", "LIVE-4"], "blocked": []}`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	failure := "the Legion daemon could not be read: context deadline exceeded"
	body.read = &apitest.WireLegionRead{At: tick(), OK: false, Error: &failure}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", body.read.At, failure)
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read")
	}

	body.read = &apitest.WireLegionRead{At: tick(), OK: true}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", body.read.At, "")
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read")
	}

	from = notesAt()
	apitest.PutStepOK(t, rig.Handler, "LIVE-1", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("LIVE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-8, a step write that makes a run")
	}

	from = notesAt()
	apitest.PutRatingOK(t, rig.Handler, "LIVE-1", uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("LIVE"), 1),
		map[string]any{"rating": 4, "rating_reason": "The plan fit the work."}))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-9, a rating write that makes a retro's record")
	}

	marks := map[*legionIssuePage]int{}
	for _, page := range pages {
		marks[page] = page.Mark(t)
	}
	observe("OTHER", "OTHER-1", legion.FieldPhase, `"testing"`, tick())
	apitest.SeedLegionRead(t, rig.Database, "OTHER", tick(), "")
	announce(t, rig, "OTHER")
	for _, page := range pages {
		page.unread(t, marks[page], "L-10, a notify of another project", legion.StateChannel, "OTHER")
	}

	for _, page := range pages {
		marks[page] = page.Mark(t)
	}
	apitest.PutStepOK(t, rig.Handler, "LIVE-2", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("LIVE")))
	for _, page := range pages {
		page.unread(t, marks[page], "L-11, a run of another issue", workflowstore.RunsChannel, "LIVE-2")
	}

	ctx := t.Context()
	held, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("L-12: begin run A's write: %v", err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	if err := store.LockOwnersShared(ctx, held, store.IssueOwner("LIVE-1")); err != nil {
		t.Fatalf("L-12: lock LIVE-1 for run A's write: %v", err)
	}
	if _, _, err := workflowstore.PutStep(ctx, held, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "LIVE-1", Project: new("LIVE"), Task: new("default"), Place: new(3),
		Kind: new(workflowstore.StepKindStep), Role: new("tester"), Type: new("testing"),
		Agent: new("legion-live-live-1-tester"), Generation: new(int64(1)), StartedAt: new(apitest.StepStart),
	}, model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + "LIVE"}, time.Now()); err != nil {
		t.Fatalf("L-12: write run A: %v", err)
	}
	from = notesAt()
	apitest.PutStepOK(t, rig.Handler, "LIVE-1", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("LIVE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-12, run B's write, committed while run A's is open")
	}
	from = notesAt()
	if err := held.Commit(ctx); err != nil {
		t.Fatalf("L-12: commit run A's write: %v", err)
	}
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-12, run A's write, which began first and committed last")
	}

	bare := legionIssueBody{configured: false}
	barePages := []*legionIssuePage{openLegionIssuePage(t, "A", rig, "BARE-1"), openLegionIssuePage(t, "B", rigB, "BARE-1")}
	for _, page := range barePages {
		answer := page.Answer(t)
		requireLegionBody(t, page.what(), answer, bare)
		if answer.RunsRevision != 0 {
			t.Fatalf("L-15: %s's runs revision is %d, want 0: no run of it was written", page.what(), answer.RunsRevision)
		}
	}

	from = notesAt()
	apitest.PutStepOK(t, rig.Handler, "BARE-1", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("BARE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "BARE-1")
	for _, page := range barePages {
		page.runsRise(t, stored, bare, "L-16, a run of an issue of a project that names no daemon")
	}

	from = notesAt()
	apitest.NameLegionDaemon(t, rig.Handler, "BARE", "http://legion-bare.invalid:13370")
	stored = time.Now()
	passQuietWindow(from, legion.StateChannel, "BARE")
	named := legionIssueBody{configured: true, state: &legionIssueWant{
		phase: "implementing", since: started, roles: []apitest.WireLegionRole{{Role: "implementer", State: "working"}}, blockedBy: []string{},
	}, read: &apitest.WireLegionRead{At: firstRead, OK: true}}
	for _, page := range barePages {
		page.step(t, stored, named, "configured", "read", "state")
	}

	revisions := map[*legionIssuePage]int64{}
	for _, page := range barePages {
		revisions[page] = page.Answer(t).RunsRevision
	}
	from = notesAt()
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("L-18: remove BARE's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	stored = time.Now()
	passQuietWindow(from, legion.StateChannel, "BARE")
	for _, page := range barePages {
		if after := page.step(t, stored, bare, "configured", "read", "state").RunsRevision; after != revisions[page] {
			t.Fatalf("L-18: %s's runs revision went from %d to %d as its daemon was removed, want it kept", page.what(), revisions[page], after)
		}
	}

	from = notesAt()
	apitest.PutStepOK(t, rig.Handler, "BARE-1", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("BARE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "BARE-1")
	for _, page := range barePages {
		page.runsRise(t, stored, bare, "L-19, a run once the daemon was removed again")
	}

	settleLegionHub(t, rig)
	start := rig.Mark()
	blind.Store(true)
	apitest.TerminateListener(t, rig.Database, &dials)
	state.phase, state.since = "testing", tick()
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"testing"`, state.since)
	testwait.Quiet(t, "the frames of "+pages[0].what()+" while hub A's listener is down", pages[0].conn.Frames, core.ViewMaxWaitForTest,
		"L-13: no state of the hub tells a phase it cannot hear from one it hears some other way, and the only later "+
			"action whose effect would, the listener's reconnection, is what makes it hear the phase; the span is "+
			"viewMaxWait from the store, the latest a hub that marked the view by then would begin its recompute")
	pages[0].requireNoRecomputeSince(t, start, "L-13, while hub A's listener is down")
	if owed := rig.OwesView(pages[0].view); owed != "" {
		t.Fatalf("L-13: while hub A's listener is down, it owes %s's view (%s) %s, want nothing", pages[0].what(), pages[0].view, owed)
	}
	blind.Store(false)
	rig.WaitFor(t, start, "L-13, hub A's listener's reconnection", testserver.ListenerConnected)
	heard := time.Now()
	passLegionDue(t, rig)
	pages[0].step(t, heard, body, "state")
}

func TestAnIssuesLegionLiveViewOfAKeyDispatchDoesNotHoldIsRefusedAsTheRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE")
	apitest.NameLegionDaemon(t, rig.Handler, "LIVE", "http://legion-live.invalid:13370")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame(legionIssueSub, legionIssueSubscription("LIVE-999")))
	refusal := conn.Refusal(t, legionIssueSub, "NOT_FOUND")
	rig.RequireNothingSent(t, conn, "the refusal of a key Dispatch does not hold")
	routed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/LIVE-999/legion", nil, "alice")
	var answer apitest.RefusalAnswer
	if err := json.Unmarshal(routed.Body.Bytes(), &answer); err != nil || routed.Code != http.StatusNotFound || answer.Code != "NOT_FOUND" {
		t.Fatalf("GET /api/v1/issues/LIVE-999/legion: status=%d body=%s, want 404 NOT_FOUND", routed.Code, routed.Body.String())
	}
	if refusal.Message != answer.Error {
		t.Errorf("the refusal's message = %q, want the route's %q", refusal.Message, answer.Error)
	}
}

func TestAnIssuesLegionLiveViewOfAnIssueTheDaemonDoesNotRecordAnswersNullThenItsState(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE")
	apitest.NameLegionDaemon(t, rig.Handler, "LIVE", "http://legion-live.invalid:13370")
	key := apitest.SeedLegionIssue(t, rig.Database, "LIVE", 5, "An issue the daemon has not recorded", "a", nil, "")
	read := &apitest.WireLegionRead{At: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), OK: true}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", read.At, "")

	page := openLegionIssuePage(t, "A", rig, key)
	requireLegionBody(t, page.what(), page.Answer(t), legionIssueBody{configured: true, read: read})
	rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, rig)

	phased := read.At.Add(time.Minute)
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", key, legion.FieldPhase, `"planning"`, phased)
	from := rig.Mark()
	stored := announce(t, rig, "LIVE")
	passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "LIVE")
	page.step(t, stored, legionIssueBody{configured: true, read: read, state: &legionIssueWant{
		phase: "planning", since: phased, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
	}}, "state")
}

func passLegionQuietWindow(t *testing.T, rig *testserver.HubRig, hub string, from int, channel, payload string) {
	t.Helper()
	rig.WaitFor(t, from, fmt.Sprintf("%s to route the notification on %s of %q", hub, channel, payload), notified(channel, payload))
	passLegionDue(t, rig)
}

func passLegionDue(t *testing.T, rig *testserver.HubRig) {
	t.Helper()
	testwait.Until(t, "the dirty Legion views to finish their scheduled recomputes (view keys and due moments)", func() ([]string, bool) {
		rig.Settle(t)
		now := rig.Clock.Now()
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		var at time.Time
		var dirty []string
		for key, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)) {
			if !core.DeliveryViewDirtyForTest(view) || core.DeliveryLiveClassesReadsOfForTest(core.DeliveryLiveSpecClassesForTest(core.DeliveryViewSpecForTest(view))) != core.ViewReadsLegionForTest {
				continue
			}
			due, _, scheduled := core.DeliveryViewDueAtForTest(view)
			if !scheduled {
				dirty = append(dirty, key+"(computing)")
				continue
			}
			dirty = append(dirty, fmt.Sprintf("%s(due %s)", key, due.Format(time.RFC3339Nano)))
			if at.IsZero() || due.Before(at) {
				at = due
			}
		}
		core.DeliveryHubMuForTest(rig.Hub).Unlock()
		slices.Sort(dirty)
		if !at.IsZero() {
			rig.Clock.Advance(max(0, at.Sub(now)))
		}
		return dirty, len(dirty) == 0
	})
}

type heldLegionIssue struct {
	rig                *testserver.HubRig
	held, blocker, ask string
}

func newHeldLegionIssue(t *testing.T) heldLegionIssue {
	t.Helper()
	return newHeldLegionIssueOn(t, testserver.TestServerOptions{})
}

func newHeldLegionIssueOn(t *testing.T, options testserver.TestServerOptions) heldLegionIssue {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, options)
	return seedHeldLegionIssue(t, testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil))
}

func seedHeldLegionIssue(t *testing.T, rig *testserver.HubRig) heldLegionIssue {
	t.Helper()
	world, handler, database, deps := heldLegionIssue{rig: rig}, rig.Handler, rig.Database, rig.Deps
	apitest.SeedLegionProjects(t, handler, "SEEN", "HIDE")
	apitest.NameLegionDaemon(t, handler, "SEEN", "http://legion-seen.internal:13370")
	apitest.NameLegionDaemon(t, handler, "HIDE", "http://legion-hide.internal:13370")
	world.held = apitest.SeedLegionIssue(t, database, "SEEN", 1, "Held by work of another project", "a", nil, "")
	world.blocker = apitest.SeedLegionIssue(t, database, "HIDE", 1, "The work that holds it", "a", nil, "")
	world.ask = apitest.CreateSessionAsk(t, handler, world.blocker, "Which way?")
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionObservation(t, database, "HIDE", world.blocker, legion.FieldPhase, `"planning"`, at)
	apitest.SeedLegionObservation(t, database, "SEEN", world.held, legion.FieldPhase, `"awaiting_person"`, at)
	apitest.SeedLegionObservation(t, database, "SEEN", world.held, legion.FieldWaitingOn, fmt.Sprintf(`{"kind":"ask","ask":%q}`, world.ask), at)
	apitest.SeedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission,
		fmt.Sprintf(`{"cap":1,"active":[],"waiting":[%[1]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[1]q]}]}`, world.blocker, world.held), at)
	testserver.SeedMember(t, database, deps, "limited@example.com", "restricted", "SEEN")
	testserver.SeedMember(t, database, deps, "full@example.com", "full", "")
	return world
}

func (world heldLegionIssue) Open(t *testing.T, login, issue string) *testserver.FakeLiveConn {
	t.Helper()
	caller := model.BrowserActor(login)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(world.rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %s sees: %v", login, err)
	}
	caller.Viewer = &viewer
	frame := testserver.SubscribeFrame(legionIssueSub, legionIssueSubscription(issue))
	frame.Caller, (*core.DeliverySubscriptionReaderEpochForTest(&frame)) = caller, api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Epoch()
	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, frame)
	return conn
}

func (world heldLegionIssue) requireBlocker(t *testing.T, what string, body []byte, named bool) {
	t.Helper()
	for _, secret := range []string{world.blocker, world.ask} {
		if strings.Contains(string(body), secret) != named {
			t.Errorf("%s names %s: %t, want %t: %s", what, secret, !named, named, body)
		}
	}
}

func TestAnIssuesLegionLiveViewNamesItsReaderWhatTheRouteDoes(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "HIDE", "alice")
	for login, sees := range map[string]bool{"alice": true, "full@example.com": false, "limited@example.com": false} {
		live := world.Open(t, login, world.held).Snapshot(t, legionIssueSub).Body
		route := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, "/api/v1/issues/"+world.held+"/legion", nil, login)
		apitest.RequireTaken(t, "the route's read as "+login, route, http.StatusOK)
		world.requireBlocker(t, login+"'s live view of "+world.held, live, sees)
		if got, want := apitest.DecodeLegionIssue(t, live), apitest.DecodeLegionIssue(t, route.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("%s's live view of %s differs from the route's read:\nlive:  %s\nroute: %s", login, world.held, live, route.Body.String())
		}
		hidden := world.Open(t, login, world.blocker)
		if sees {
			hidden.Snapshot(t, legionIssueSub)
		} else {
			hidden.Refusal(t, legionIssueSub, "NOT_FOUND")
		}
	}
}

func TestAReaderWhoJoinsALegionIssueViewDuringItsReadIsCheckedBeforeItAnswers(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	pause := testserver.PauseNotes(world.rig.Hub)
	begun := pause.At(testserver.NoteIs("recompute begin"))
	alice := world.Open(t, "alice", world.held)
	begun.Wait(t, "recompute begin")
	joined := world.Open(t, "full@example.com", world.held)
	apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "HIDE", "alice")
	begun.Proceed()
	passLegionDue(t, world.rig)
	world.requireBlocker(t, "the view of the reader who opened it", alice.Snapshot(t, legionIssueSub).Body, true)
	world.requireBlocker(t, "the view of the reader who joined during its read", joined.Snapshot(t, legionIssueSub).Body, false)
}

func TestALegionIssueViewSharedWhileEverythingWasPublicSplitsOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	readers := map[string]bool{"alice": true, "full@example.com": false}
	pages := map[string]*testserver.FakeLiveConn{}
	for login := range readers {
		pages[login] = world.Open(t, login, world.held)
		world.requireBlocker(t, login+"'s view while everything is public", pages[login].Snapshot(t, legionIssueSub).Body, true)
		world.rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
		settleLegionHub(t, world.rig)
	}
	apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "HIDE", "alice")
	world.touch(t, 5)
	for login, sees := range readers {
		body := pages[login].Snapshot(t, legionIssueSub).Body
		world.requireBlocker(t, login+"'s next view", body, sees)
		if !strings.Contains(string(body), "architect") {
			t.Errorf("%s's next view lacks the change that sent it: %s", login, body)
		}
	}
}

func (world heldLegionIssue) subscribe(t *testing.T, caller model.Actor, view core.DeliveryLiveView) *testserver.FakeLiveConn {
	t.Helper()
	return world.resume(t, caller, view, nil)
}

func (world heldLegionIssue) resume(t *testing.T, caller model.Actor, view core.DeliveryLiveView, held *core.DeliveryLiveResume) *testserver.FakeLiveConn {
	t.Helper()
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(world.rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %v sees: %v", caller, err)
	}
	caller.Viewer = &viewer
	frame := testserver.SubscribeFrame(legionIssueSub, view)
	frame.Caller, (*core.DeliverySubscriptionReaderEpochForTest(&frame)), frame.Visible = caller, api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Epoch(), viewer.Sees
	frame.Resume = held
	conn := testserver.NewFakeLiveConn()
	world.rig.Hub.Subscribe(conn, frame)
	passLegionDue(t, world.rig)
	return conn
}

func (world heldLegionIssue) touch(t *testing.T, minute int) {
	t.Helper()
	at := time.Date(2026, 12, 20, 9, minute, 0, 0, time.UTC)
	for project, issue := range map[string]string{"SEEN": world.held, "HIDE": world.blocker} {
		apitest.SeedLegionObservation(t, world.rig.Database, project, issue, legion.ClaimFieldPrefix+"architect", fmt.Sprintf(`"working %d"`, minute), at)
		apitest.SeedLegionObservation(t, world.rig.Database, project, issue, legion.InTurnFieldPrefix+"architect", strconv.FormatBool(minute == 7), at)
		from := world.rig.Mark()
		announce(t, world.rig, project)
		passLegionQuietWindow(t, world.rig, "the hub", from, legion.StateChannel, project)
	}
}

func TestAPageRefusedALegionViewIsAnsweredWhenItResumesOnceItsReaderIsLetInAgain(t *testing.T) {
	t.Parallel()
	const person = "full@example.com"
	for name, row := range map[string]struct {
		view    func(heldLegionIssue) core.DeliveryLiveView
		refused string
	}{
		"an issue": {func(w heldLegionIssue) core.DeliveryLiveView { return legionIssueSubscription(w.blocker) }, "NOT_FOUND"},
		"a board":  {func(heldLegionIssue) core.DeliveryLiveView { return testserver.LegionView("HIDE") }, "PROJECT_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newHeldLegionIssue(t)
			rig, caller := world.rig, model.BrowserActor(person)
			apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", "alice")
			testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
			world.subscribe(t, model.BrowserActor("alice"), row.view(world))
			page := world.subscribe(t, caller, row.view(world))
			held := page.Snapshot(t, legionIssueSub)
			rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
			settleLegionHub(t, rig)
			apitest.AccessWrite(t, rig.Database, "take the grant away", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "HIDE", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
			api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(rig.Hub)).Invalidate()
			from := rig.Mark()
			announce(t, rig, "HIDE")
			passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "HIDE")
			page.Refusal(t, legionIssueSub, row.refused)
			rig.Hub.Close(page)

			testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
			api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(rig.Hub)).Invalidate()
			page = world.resume(t, caller, row.view(world), &core.DeliveryLiveResume{Seq: held.Seq, Revs: held.Revs})
			if sent := sentTo(page); !strings.Contains(sent, `"type":"snapshot"`) {
				t.Errorf("the page that was refused and let in again is sent %q, want the whole answer", sent)
			}
		})
	}
}

func TestAResumedLegionViewIsSentNoSecondSnapshotWhereEverythingIsPublic(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	caller := model.BrowserActor("full@example.com")
	for name, view := range map[string]core.DeliveryLiveView{"an issue": legionIssueSubscription(world.held), "a board": testserver.LegionView("SEEN")} {
		page := world.subscribe(t, caller, view)
		held := page.Snapshot(t, legionIssueSub)
		world.rig.Hub.Close(page)
		if sent := sentTo(world.resume(t, caller, view, &core.DeliveryLiveResume{Seq: held.Seq, Revs: held.Revs})); strings.Contains(sent, `"type":"snapshot"`) {
			t.Errorf("the page of %s that holds the newest answer is sent %q, want no second snapshot", name, sent)
		}
	}
}

func TestALegionBoardIsAnsweredWholeOnceItsProjectNamesItsDaemonAgain(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	rig := world.rig
	page := world.subscribe(t, model.BrowserActor("alice"), testserver.LegionView("SEEN"))
	page.Snapshot(t, legionIssueSub)
	rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, rig)

	from := rig.Mark()
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/projects/SEEN/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("remove SEEN's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "SEEN")
	page.Refusal(t, legionIssueSub, "LEGION_NOT_CONFIGURED")

	from = rig.Mark()
	apitest.NameLegionDaemon(t, rig.Handler, "SEEN", "http://legion-seen.internal:13370")
	passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "SEEN")
	if sent := sentTo(page); !strings.Contains(sent, `"type":"snapshot"`) {
		t.Errorf("the page of a board whose project names its daemon again is sent %q, want the whole answer", sent)
	}
}

func sentTo(conn *testserver.FakeLiveConn) string {
	var frames []byte
	for {
		select {
		case sent := <-conn.Frames:
			raw, _ := json.Marshal(sent.Frame)
			frames = append(append(frames, raw...), '\n')
		default:
			return string(frames)
		}
	}
}

func TestALiveLegionAnswerReadUnderAGrantTakenAwaySinceIsNotSent(t *testing.T) {
	t.Parallel()
	const person = "full@example.com"
	gate := storetest.NewStatementGate()
	world := newHeldLegionIssueOn(t, testserver.TestServerOptions{Tracer: gate})
	rig := world.rig
	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", "alice")
	position := testserver.PauseNotes(rig.Hub).At(testserver.NoteIs("recompute position"))
	page := world.Open(t, person, world.held)
	position.Wait(t, "recompute position")
	testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
	reading, resume := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, "from legion_observations") },
		func(context.Context, *pgx.Conn) { reading <- struct{}{}; <-resume })
	position.Proceed()
	testwait.Receive(t, "the issue's Legion state to be read under the grant", reading)
	apitest.AccessWrite(t, rig.Database, "take the grant away", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "HIDE", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	release()
	passLegionDue(t, rig)
	world.requireBlocker(t, "the answer after the grant is gone", page.Snapshot(t, legionIssueSub).Body, false)
	world.requireBlocker(t, "the answer kept for a page opened later", world.Open(t, person, world.held).Snapshot(t, legionIssueSub).Body, false)
}

func TestALiveLegionBoardIsReadUnderTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	const person = "full@example.com"
	world := newHeldLegionIssue(t)
	rig := world.rig
	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", "alice")
	testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
	reader := model.BrowserActor(person)
	looked, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), reader)
	if err != nil {
		t.Fatalf("look up what %s sees: %v", person, err)
	}
	reader.Viewer = &looked
	board := func(t *testing.T, granted bool) {
		t.Helper()
		spec := *core.NewDeliveryLiveSpecForTest(core.DeliveryLiveSpecFieldsForTest{Kind: core.LegionBoardViewForTest, Project: "SEEN", Reader: &reader, Visible: looked.Sees})
		ctx := api.ServerRequestContextForTest(api.DeliveryHubServerForTest(rig.Hub), core.SocketReaderContextForTest(t.Context(), reader))
		var read core.DeliveryViewReadForTest
		body, err := core.DeliveryHubReadLegionBoardViewForTest(rig.Hub, ctx, spec, time.Now(), &read)
		if err != nil {
			t.Fatalf("read the board, the grant standing %t: %v", granted, err)
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the board: %v", err)
		}
		if named := strings.Contains(string(encoded), world.blocker); named != granted {
			t.Errorf("the board names %s of HIDE: %t, the grant standing %t: %s", world.blocker, named, granted, encoded)
		}
		if sees := slices.Contains(core.DeliveryViewReadViewerForTest(&read).Sees, "HIDE"); sees != granted {
			t.Errorf("the board was read for a reader who sees HIDE: %t, the grant standing %t", sees, granted)
		}
	}
	board(t, true)
	apitest.AccessWrite(t, rig.Database, "take the grant away", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "HIDE", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	board(t, false)
}

func TestARefusalReadDuringALossThatIsOverIsNotSent(t *testing.T) {
	t.Parallel()
	const person = "full@example.com"
	world := newHeldLegionIssue(t)
	rig := world.rig
	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", "alice")
	testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
	pause := testserver.PauseNotes(rig.Hub)
	position := pause.At(testserver.NoteIs("recompute position"))
	page := world.Open(t, person, world.blocker)
	position.Wait(t, "recompute position")
	apitest.AccessWrite(t, rig.Database, "take the grant away", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "HIDE", access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	read := pause.At(testserver.NoteIs("recompute read"))
	position.Proceed()
	read.Wait(t, "recompute read")
	testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "HIDE")
	read.Proceed()
	passLegionDue(t, rig)
	if body := page.Snapshot(t, legionIssueSub).Body; !strings.Contains(string(body), `"planning"`) {
		t.Errorf("the page whose loss was over before its answer is sent %s, want the issue it may see", body)
	}
}

// Two credentials of one person see the same until the person is granted a private project that the token
// does not list, so one view for both would give the token what the browser may read since. The board
// names the blockers that the daemon reports to every reader, so its rows look at the priority's source.
func TestALiveLegionViewIsReadForOneCredentialAlone(t *testing.T) {
	t.Parallel()
	const person = "full@example.com"
	for name, row := range map[string]struct {
		view   func(heldLegionIssue) core.DeliveryLiveView
		secret func(heldLegionIssue) string
		change string
		ended  bool
	}{
		"a visible issue": {
			func(w heldLegionIssue) core.DeliveryLiveView { return legionIssueSubscription(w.held) },
			func(w heldLegionIssue) string { return w.ask },
			`"working 7"`,
			false,
		},
		"a hidden issue": {
			func(w heldLegionIssue) core.DeliveryLiveView { return legionIssueSubscription(w.blocker) },
			func(w heldLegionIssue) string { return `"planning"` },
			"",
			true,
		},
		"the board": {
			func(heldLegionIssue) core.DeliveryLiveView { return testserver.LegionView("SEEN") },
			func(w heldLegionIssue) string { return `"priority_from":"` + w.blocker + `"` },
			`"roles":["architect"]`,
			false,
		},
	} {
		for _, first := range []string{"browser", "token"} {
			for _, noticed := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, the %s first, the grant noticed %t", name, first, noticed), func(t *testing.T) {
					t.Parallel()
					world := newHeldLegionIssue(t)
					apitest.LegionExec(t, world.rig.Database, `update issues set priority = 1 where key = $1`, world.blocker)
					below := apitest.SeedLegionIssue(t, world.rig.Database, "SEEN", 2, "Below hidden work", "b", nil, world.blocker)
					apitest.SeedLegionObservation(t, world.rig.Database, "SEEN", below, legion.FieldPhase, `"planning"`, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
					apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "HIDE", "alice")
					owner := person
					callers := map[string]model.Actor{
						"browser": model.BrowserActor(person),
						"token":   {Kind: "session", Owner: &owner, Credential: &model.Credential{TokenID: uuid.NewString(), TokenName: "a token that lists no project"}},
					}
					second := map[string]string{"browser": "token", "token": "browser"}[first]
					world.subscribe(t, model.BrowserActor("alice"), row.view(world))
					conns := map[string]*testserver.FakeLiveConn{}
					for _, who := range []string{first, second} {
						conns[who] = world.subscribe(t, callers[who], row.view(world))
						if sent := sentTo(conns[who]); sent == "" || strings.Contains(sent, row.secret(world)) {
							t.Fatalf("the %s is sent %q before the grant, want an answer that names nothing of HIDE", who, sent)
						}
					}
					world.rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
					settleLegionHub(t, world.rig)

					testserver.SeedMember(t, world.rig.Database, world.rig.Deps, person, "full", "HIDE")
					if noticed {
						api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.rig.Hub)).Invalidate()
					}
					if row.ended {
						for _, who := range []string{first, second} {
							conns[who] = world.subscribe(t, callers[who], row.view(world))
						}
					}
					for minute := range 3 {
						world.touch(t, 5+minute)
					}
					sent := sentTo(conns["token"])
					if strings.Contains(sent, row.secret(world)) {
						t.Errorf("the token, which does not see HIDE, is sent %s", sent)
					}
					if !strings.Contains(sent, row.change) {
						t.Errorf("the token is sent %s, which lacks %s, a change of an issue it sees", sent, row.change)
					}
					if sent := sentTo(conns["browser"]); !strings.Contains(sent, row.secret(world)) {
						t.Errorf("the browser, which sees HIDE since the grant, is sent %s, want it to hold %s", sent, row.secret(world))
					}
				})
			}
		}
	}
}

func TestALegionBoardOpenedWhileEverythingWasPublicNamesNothingMadePrivateSince(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	conns := map[string]*testserver.FakeLiveConn{}
	for _, login := range []string{"alice", "full@example.com"} {
		conns[login] = world.subscribe(t, model.BrowserActor(login), testserver.LegionView("SEEN"))
	}
	world.rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, world.rig)

	apitest.SeedLegionProjects(t, world.rig.Handler, "NEW")
	above := apitest.SeedLegionIssue(t, world.rig.Database, "NEW", 1, "Work of a project made since", "a", nil, "")
	apitest.LegionExec(t, world.rig.Database, `update issues set priority = 1 where key = $1`, above)
	apitest.LegionExec(t, world.rig.Database, `update issues set parent_key = $1 where key = $2`, above, world.held)
	apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "NEW", "alice")
	world.touch(t, 5)

	source := `"priority_from":"` + above + `"`
	for login, sees := range map[string]bool{"alice": true, "full@example.com": false} {
		if sent := sentTo(conns[login]); strings.Contains(sent, source) != sees || !strings.Contains(sent, `"resolved_priority":1`) {
			t.Errorf("the board of %s, who sees NEW: %t, is sent %s", login, sees, sent)
		}
	}
}
