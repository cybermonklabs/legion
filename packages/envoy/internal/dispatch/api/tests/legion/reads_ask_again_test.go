//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// eventfulReplay runs atReplay once, inside a replay.
type eventfulReplay struct {
	*agentstream.Memory
	atReplay func()
	asked    atomic.Int32
}

func (source *eventfulReplay) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	source.asked.Add(1)
	runOnce(&source.atReplay)
	return source.Memory.Replay(ctx, sessionID)
}

// recordAgainRuns records a run of againStays and one of againUnplaced on the issue of SEEN. Only the live view of againStays
// answers.
func recordAgainRuns(t *testing.T, f *testserver.SightFixture) *eventfulReplay {
	t.Helper()
	daemon := testserver.NewBrokerCaller(t)
	token := "steps-daemon-" + daemon.Jkt
	f.Rig.Broker.Says(token, testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.SightSeen))
	for index, session := range []string{againStays, againUnplaced} {
		started := apitest.StepStart.Add(time.Duration(index) * time.Hour)
		run := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.SightSeen)), map[string]any{
			"session": session, "started_at": started, "ended_at": started.Add(time.Minute), "result": "passed"})
		apitest.WantStatus(t, "record a run of "+session, f.Rig.Serve(daemon.Presenting(t, http.MethodPut,
			"/api/v1/issues/"+f.Seen.Issue+"/steps/"+uuid.NewString(), token, run)), http.StatusOK)
		apitest.SeedExec(t, f.Rig.Database, "leave the session the project that it had", `delete from session_projects where session_id = $1 and project_key = $2`, session, apitest.SightSeen)
	}
	source := &eventfulReplay{Memory: agentstream.NewMemory()}
	source.SetReplay(againStays, agentstream.Frame(`{"v":1,"type":"replay","frames":[]}`))
	api.ServerDepsForTest(f.Rig.Served).AgentStream = source
	return source
}

func recordFirstMessage(t *testing.T, f *testserver.SightFixture, issue, session string) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "the first message to the session", `insert into messages (id, issue_key, author, body, target)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A first message.', 'session:' || $3::text)`, uuid.NewString(), issue, session)
}

func moveToHidden(t *testing.T, f *testserver.SightFixture, session string) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "leave the session no other project", `delete from session_projects where session_id = $1`, session)
	apitest.SeedExec(t, f.Rig.Database, "move the session", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightHidden)
}

func makeTheMembersOwn(t *testing.T, f *testserver.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `update session_projects set project_key = $2 where session_id = $1`, againStays, apitest.SightSeen)
	apitest.SeedExec(t, f.Rig.Database, "tie the session to the member", `insert into session_owners (session_id, login) values ($1, $2)`, againStays, apitest.SightOutsider)
	keepEachProjectOfTheMember(t, f)
}

func keepEachProjectOfTheMember(t *testing.T, f *testserver.SightFixture) {
	t.Helper()
	rows, err := f.Rig.Database.Pool.Query(t.Context(), `select key from projects where visibility = 'public'`)
	if err != nil {
		t.Fatalf("read the public projects: %v", err)
	}
	public, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the public projects: %v", err)
	}
	for _, project := range public {
		testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", project)
	}
}

func memberOfAnotherKind(t *testing.T, f *testserver.SightFixture) {
	t.Helper()
	apitest.AccessWrite(t, f.Rig.Database, "change the kind of the member", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, apitest.SightOutsider, model.MemberRestricted)
		return err
	})
	api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
}

func TestAReadAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	const list, followers, bindings, series, replay = "the list of sessions", "the followers", "the bindings", "the series", "the replay"
	const otherKind, otherProject, twoProjects = "the kind", "the project", "two projects"
	const session, conversation, workedIn, madeRun = "the session", "the project of a conversation", "a project that the session worked in", "the project that made a run"
	each, comma := "id="+strings.Join([]string{againLeaves, againStays, againTwice, againUnplaced}, "&id="), strings.Join([]string{againLeaves, againStays, againTwice, againUnplaced}, ",")
	type read struct{ target, change, during string }
	reads := []read{
		{"/api/v1/agents/known?" + each, otherKind, bindings}, {"/api/v2/known-sessions?" + each, otherKind, bindings},
		{"/api/v2/agents?include=pod&ids=" + comma, otherKind, bindings}, {"/api/v2/agents?include=pod&ids=" + comma, otherKind, series},
		{"/api/v1/issues/{key}/steps", otherKind, bindings}, {"/api/v1/issues/{key}/steps", otherKind, replay},
		{"/api/v1/issues/{key}/steps", otherProject, bindings}, {"/api/v1/issues/{key}/steps", otherProject, replay},
		{"/api/v1/issues/{key}/steps", session, replay}, {"/api/v1/issues/{key}/steps", conversation, replay}, {"/api/v1/issues/{key}/steps", workedIn, replay},
		{"/api/v1/issues/{key}/steps", otherKind, list}, {"/api/v1/issues/{key}/steps", otherProject, list},
		{"/api/v1/issues/{key}/steps", madeRun, bindings}, {"/api/v1/issues/{key}/steps", madeRun, replay},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads = append(reads, read{version + "/agents", otherKind, bindings}, read{version + "/agents/states?" + each, otherKind, bindings},
			read{version + "/agents/pods?" + each, otherKind, bindings}, read{version + "/agents/pods?" + each, otherKind, series},
			read{version + "/agents", otherKind, list}, read{version + "/agents", otherProject, list},
			read{version + "/agents/states?" + each, otherKind, list}, read{version + "/agents/states?" + each, otherProject, list},
			read{version + "/agents/pods?" + each, otherKind, list}, read{version + "/agents/pods?" + each, otherProject, list},
			read{version + "/issues/{key}/subscribers", otherKind, bindings}, read{version + "/issues/{key}/subscribers", twoProjects, bindings},
			read{version + "/artifacts/{id}/subscribers", otherProject, bindings},
			read{version + "/issues/{key}/subscribers", otherKind, followers}, read{version + "/issues/{key}/subscribers", otherProject, followers},
			read{version + "/artifacts/{id}/subscribers", otherKind, followers}, read{version + "/artifacts/{id}/subscribers", otherProject, followers})
	}
	for _, asked := range reads {
		t.Run(asked.target+", "+asked.change+", "+asked.during, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, _, turn := newAgainRig(t, reader, nil)
			source, listener := recordAgainRuns(t, f), listenTo(f)
			if asked.during == list {
				*core.RosterCacheTtlForTest(api.ServerRostersForTest(f.Rig.Served)) = 0
			}
			if asked.during == list || asked.during == followers {
				reader.BindingsInMemory, reader.SeriesInMemory = true, true
			}
			change, ofSteps := turn, strings.HasSuffix(asked.target, "/steps")
			if ofSteps && (asked.during == list || asked.change == otherKind && asked.during == bindings) {
				recordFirstMessage(t, f, f.Seen.Issue, againStays)
			}
			switch asked.change {
			case otherKind:
				testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", apitest.SightSeen)
				change = func() { memberOfAnotherKind(t, f) }
				if ofSteps && asked.during != replay {
					makeTheMembersOwn(t, f)
				}
			case session:
				change = func() { moveToHidden(t, f, againStays) }
			case conversation:
				f.HiddenNoLonger(t)
				recordFirstMessage(t, f, againOtherIssue, againUnplaced)
				change = func() { makePrivate(t, f, "OTHER") }
			case workedIn:
				f.HiddenNoLonger(t)
				apitest.SeedExec(t, f.Rig.Database, "the second project of the session", `insert into agent_sessions (id, target_project_keys) values ($1, array[$2]::text[])
					on conflict (id) do update set target_project_keys = excluded.target_project_keys`, againStays, apitest.SightHidden)
				change = func() { makePrivate(t, f, apitest.SightHidden) }
			case madeRun:
				f.HiddenNoLonger(t)
				apitest.SeedExec(t, f.Rig.Database, "the maker of a run", `update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $2::text)
					where kind = 'step' and attributes->>'session' = $1`, againStays, apitest.SightHidden)
				if asked.during == bindings {
					recordFirstMessage(t, f, f.Seen.Issue, againStays)
					testserver.CreateTestIssue(t, f.Rig.Handler, "THIRD", "An issue of a third project")
					makePrivate(t, f, "THIRD")
				}
				change = func() { makePrivate(t, f, apitest.SightHidden) }
			case twoProjects:
				apitest.SeedExec(t, f.Rig.Database, "move a session", `update session_projects set project_key = $2 where session_id = $1`, againTwice, apitest.SightHidden)
				change = func() {
					f.HiddenNoLonger(t)
					turn()
				}
			}
			target := ofSeen(f, asked.target)
			get := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightOutsider)
			}
			before := get().Body.String()
			if !strings.Contains(before, `"`+againStays+`"`) || strings.Contains(before, `"`+againTwice+`"`) {
				t.Fatalf("UNKNOWN: before the change GET %s answers %s, want %s in it and not %s", target, before, againStays, againTwice)
			}
			seriesBefore, replaysBefore, happened := len(reader.Asked), source.asked.Load(), false
			event := func() {
				change()
				happened = true
			}
			switch asked.during {
			case list:
				listener.atList = event
			case followers:
				listener.atFollowers = event
			case bindings:
				reader.atBindings = event
			case series:
				reader.atSeries = event
			case replay:
				source.atReplay = event
			}
			answer := get()
			if !happened {
				t.Fatalf("UNKNOWN: GET %s did not make the wait that the change happens in", target)
			}
			asksFirst := asked.change == otherKind || asked.change == otherProject && ofSteps
			if asksFirst && asked.during == bindings && (len(reader.Asked) > seriesBefore || source.asked.Load() > replaysBefore) {
				t.Errorf("GET %s goes on to ask for the series or for a replay, want it to ask first what it asked before the wait", target)
			}
			if next := get(); answer.Code != next.Code || answer.Body.String() != next.Body.String() {
				t.Errorf("GET %s answers %d %s after the wait, want what the next read answers: %d %s", target, answer.Code, answer.Body, next.Code, next.Body)
			} else if next.Body.String() == before {
				t.Fatalf("UNKNOWN: GET %s answers %s before the change and after it", target, before)
			}
		})
	}
}

func ofSeen(f *testserver.SightFixture, target string) string {
	return strings.NewReplacer("{key}", f.Seen.Issue, "{id}", f.Seen.Document).Replace(target)
}

// ownerReads counts the checks of an issue or a document by routing.SightPath, and the reads of an issue with its project.
type ownerReads struct{ count atomic.Int32 }

func (reads *ownerReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "join public.projects p on p.key = i.project_key") ||
		strings.HasSuffix(query.SQL, " from issues i where i.key = $1") || strings.HasSuffix(query.SQL, " from artifacts a where a.id = $1") {
		reads.count.Add(1)
	}
	return ctx
}

func (*ownerReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAReadAsksForItsIssueOrDocumentOnceMoreOnlyAfterAWait(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]struct{ always, afterBindings, afterReplay int32 }{
		"/api/v1/issues/{key}/subscribers": {3, 1, 0}, "/api/v2/issues/{key}/subscribers": {3, 1, 0}, "/api/v1/artifacts/{id}/subscribers": {2, 1, 0},
		"/api/v2/artifacts/{id}/subscribers": {2, 1, 0}, "/api/v1/issues/{key}/steps": {3, 3, 3},
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			reader, reads := &eventfulPodReader{}, &ownerReads{}
			f, get, _ := newAgainRig(t, reader, apitest.TracePublicSocketStore(t, storetest.Open(t), reads))
			source := recordAgainRuns(t, f)
			deps := api.ServerDepsForTest(f.Rig.Served)
			get("/api/v2/agents")
			for _, from := range []struct{ bindingsInMemory, replays bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
				reader.BindingsInMemory, deps.AgentStream = from.bindingsInMemory, nil
				if from.replays {
					deps.AgentStream = source
				}
				before := reads.count.Load()
				get(ofSeen(f, path))
				got := reads.count.Load() - before
				asks := want.always
				if !from.bindingsInMemory {
					asks += want.afterBindings
				}
				if from.replays {
					asks += want.afterReplay
				}
				if got != asks {
					t.Errorf("GET %s, bindings from memory %t and a live view to ask %t, asks for its issue or document %d times, want %d", path, from.bindingsInMemory, from.replays, got, asks)
				}
			}
		})
	}
}

func TestASessionWhoseFirstMessageArrivesDuringTheReadOfTheStepsIsNamedOnce(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{}
	f, get, _ := newAgainRig(t, reader, nil)
	recordAgainRuns(t, f)
	named := func() []string {
		t.Helper()
		return apitest.DecodeAnswer[model.IssueSteps](t, []byte(get("/api/v1/issues/"+f.Seen.Issue+"/steps"))).ConversationSessions
	}
	if before := named(); !slices.Equal(before, []string{againStays}) {
		t.Fatalf("UNKNOWN: before the message the steps name %v, want %s by its live view", before, againStays)
	}
	happened := false
	reader.atBindings = func() {
		recordFirstMessage(t, f, f.Seen.Issue, againStays)
		happened = true
	}
	if after := named(); !happened || !slices.Equal(after, []string{againStays}) {
		t.Errorf("the steps name %v (the message arrived during the read: %t), want %s once", after, happened, againStays)
	}
}

// requestReads counts the statements of requests, and those of them that the requests' access timers hold.
type requestReads struct{ all, timed atomic.Int32 }

func (reads *requestReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	timer := core.AuthTimeOfForTest(ctx)
	if timer == nil {
		return ctx
	}
	reads.all.Add(1)
	lock := core.AuthTimeMuForTest(timer)
	lock.Lock()
	defer lock.Unlock()
	if core.AuthTimeOpenForTest(timer) > 0 {
		reads.timed.Add(1)
	}
	return ctx
}

func (*requestReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheWaitForTheListCostsOneReadAndNoWaitCostsNone(t *testing.T) {
	t.Parallel()
	reader, reads := &eventfulPodReader{}, &requestReads{}
	reader.BindingsInMemory = true
	f, get, _ := newAgainRig(t, reader, apitest.TracePublicSocketStore(t, storetest.Open(t), reads))
	sends := func() (all, timed int32) {
		t.Helper()
		allBefore, timedBefore := reads.all.Load(), reads.timed.Load()
		get("/api/v2/agents/states?id=" + againStays)
		return reads.all.Load() - allBefore, reads.timed.Load() - timedBefore
	}
	sends()
	all, timed := sends()
	apitest.SeedExec(t, f.Rig.Database, "forget the stored list", `delete from route_roster`)
	core.RosterCacheForgetForTest(api.ServerRostersForTest(f.Rig.Served))
	waitedAll, waitedTimed := sends()
	if timed == 0 || waitedAll != all+1 || waitedTimed != timed+1 {
		t.Errorf("the states send %d statements with the wait, %d of them on the access timer, and %d without it, %d on the timer: want one more of each with it",
			waitedAll, waitedTimed, all, timed)
	}
}
