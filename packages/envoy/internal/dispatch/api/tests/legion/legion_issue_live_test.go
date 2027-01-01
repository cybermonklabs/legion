//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	apitest.AnnounceLegionRead(t, rig.Database, project)
	return time.Now()
}

func TestAnIssuesLegionLiveView(t *testing.T) {
	t.Parallel()
	legionLiveViewRows(t)
}

func legionLiveViewRows(t *testing.T) {
	handlerA, databaseA, depsA := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := testserver.HubOn(t, handlerA, databaseA, depsA, testserver.NewStillHubClock(), nil)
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
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v2/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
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

	apitest.SeedTaskRun(t, rig.Database, apitest.TaskRun{Issue: "LIVE-1", TaskKey: "default/work", Role: "tester", Started: time.Now(),
		Starts: []apitest.TaskRunStart{{Session: "worker"}}})
	actor := model.Actor{Kind: "system", ID: "test"}
	owner := core.IssueOwner("LIVE-1").Event(actor)
	for _, event := range []model.Event{
		model.WorkflowTaskChanged.New(owner, actor, report.TaskChanged{Task: "work"}),
		model.WorkflowReportAccepted.New(owner, actor, report.Wake{Run: uuid.NewString(), Receipt: uuid.NewString()}),
		core.OwnerEventForTest(core.IssueOwner("LIVE-1"), model.CheckStateChangedEventType, actor, model.CheckStateChangedEventPayload{Check: new("proof"), State: new("yes")}),
	} {
		appended := testserver.AppendHubEvent(t, rig, event)
		stored = time.Now()
		for _, hub := range []*testserver.HubRig{rig, rigB} {
			hub.WaitForEventCursor(t, appended.ID, "a "+event.Type+" of LIVE-1")
			passLegionDue(t, hub)
		}
		for _, page := range pages {
			page.runsRise(t, stored, body, "a "+event.Type+" of an issue whose run an attempt holds")
		}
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
	passQuietWindow(from, legion.StateChannel, "")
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
	if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v2/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("L-18: remove BARE's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	stored = time.Now()
	passQuietWindow(from, legion.StateChannel, "")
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
	reconnect := rig.Notices.Drop(t)
	state.phase, state.since = "testing", tick()
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"testing"`, state.since)
	rig.Settle(t)
	rig.Clock.Advance(core.ViewMaxWaitForTest)
	rig.Settle(t)
	if owed := rig.OwesView(pages[0].view); owed != "" {
		t.Fatalf("L-13: while hub A's listener is down, it owes %s's view (%s) %s, want nothing", pages[0].what(), pages[0].view, owed)
	}
	pages[0].conn.Empty(t, "L-13, while hub A's listener is down, at "+pages[0].what())
	pages[0].requireNoRecomputeSince(t, start, "L-13, while hub A's listener is down")
	reconnect()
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

const noLegionRow = "9000000000000"

func TestTheHubTakesAnOlderServersKeysAndPassesOverANumberWithNoRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE", "OTHER")
	for _, project := range []string{"LIVE", "OTHER"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
	}
	key := apitest.SeedLegionIssue(t, rig.Database, "LIVE", 5, "An issue two builds write", "a", nil, "")
	read := &apitest.WireLegionRead{At: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), OK: true}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", read.At, "")
	page := openLegionIssuePage(t, "A", rig, key)
	settleLegionHub(t, rig)

	phased := read.At.Add(time.Minute)
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", key, legion.FieldPhase, `"planning"`, phased)
	from := rig.Mark()
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "LIVE")
	stored := time.Now()
	passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "LIVE")
	page.step(t, stored, legionIssueBody{configured: true, read: read, state: &legionIssueWant{
		phase: "planning", since: phased, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
	}}, "state")

	from = page.Mark(t)
	apitest.NotifyChannel(t, rig.Database, workflowstore.RunsChannel, key)
	passLegionQuietWindow(t, rig, "the hub", from, workflowstore.RunsChannel, key)
	rig.WaitFor(t, from, "the reread that the key of the issue asks for", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && core.DeliveryHubNoteViewForTest(&note) == page.view
	})

	from = page.Mark(t)
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, noLegionRow)
	apitest.NotifyChannel(t, rig.Database, workflowstore.RunsChannel, noLegionRow)
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "OTHER")
	page.unread(t, from, "two numbers with no row, then the key of another project", legion.StateChannel, "OTHER")
}

// TestALookUpBehindALockEndsAndTheHubRereadsItsLegionPages leaves the page only one reason for a
// reread, the look-up's own limit: the hub's store has no statement_timeout, and the number has no
// row, so a look-up that outlasts the lock marks nothing.
func TestALookUpBehindALockEndsAndTheHubRereadsItsLegionPages(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	unbounded := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	})
	rig := testserver.HubOnStore(t, handler, database, deps, unbounded, testserver.NewStillHubClock(), nil)
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE")
	apitest.NameLegionDaemon(t, rig.Handler, "LIVE", "http://legion-live.invalid:13370")
	key := apitest.SeedLegionIssue(t, rig.Database, "LIVE", 5, "An issue behind a lock", "a", nil, "")
	read := &apitest.WireLegionRead{At: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), OK: true}
	apitest.SeedLegionRead(t, rig.Database, "LIVE", read.At, "")
	page := openLegionIssuePage(t, "A", rig, key)
	settleLegionHub(t, rig)

	phased := read.At.Add(time.Minute)
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", key, legion.FieldPhase, `"planning"`, phased)
	release := apitest.HoldLock(t, rig.Database, `lock table legion_reads in access exclusive mode`)
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, noLegionRow)
	testwait.Until(t, "the hub to owe the page the reread that a look-up past its limit asks for", func() (string, bool) {
		owed := rig.OwesView(page.view)
		return owed, owed != ""
	})
	release()
	stored := time.Now()
	passLegionDue(t, rig)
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
