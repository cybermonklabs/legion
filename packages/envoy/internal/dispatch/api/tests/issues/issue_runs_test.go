//go:build testhooks

package issues_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type mixedRuns struct {
	testserver.TaskWorkflowRig
	path                                              string
	native, first, unplanned, second, waiting, beside string
	worker                                            testserver.TourCaller
	binding                                           string
}

func newRunsRig(t *testing.T, tour *testserver.RouteTour) testserver.TaskWorkflowRig {
	t.Helper()
	issue := tour.Issue(t)
	return testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue,
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func newMixedRuns(t *testing.T, trace pgx.QueryTracer) mixedRuns {
	t.Helper()
	rig := newRunsRig(t, testserver.NewRouteTourTracing(t, trace))
	mixed := mixedRuns{
		TaskWorkflowRig: rig,
		path:            "/api/v2/issues/" + rig.Issue.Key + "/runs",
		first:           uuid.NewString(), unplanned: uuid.NewString(), second: uuid.NewString(), waiting: uuid.NewString(),
		beside: uuid.NewString(),
	}
	mixed.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("apart"), apitest.GraphTask("later", "work", "apart"))
	team := uuid.NewString()
	mixed.native = mixed.Take(t, "work", team)
	mixed.worker = mixed.Worker(t, "issue-runs-worker")
	mixed.binding = mixed.Confirm(t, mixed.native, team, mixed.worker)
	mixed.write(t, mixed.first, "later", 1, map[string]any{"started_at": apitest.At(0), "session": "issue-runs-first"})
	mixed.write(t, mixed.unplanned, "aside", 1, map[string]any{"started_at": apitest.At(1)})
	mixed.write(t, mixed.second, "later", 2, map[string]any{"started_at": apitest.At(10)})
	mixed.write(t, mixed.waiting+"/commit-set", "later", 2, map[string]any{"start_commit": apitest.HeadX})
	mixed.write(t, mixed.beside, "work", 2, map[string]any{"started_at": apitest.At(11)})
	return mixed
}

func (mixed mixedRuns) write(t *testing.T, run, task string, generation int, fields map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "write the run "+run, mixed.Call(t, http.MethodPut, "/steps/"+run, mixed.Daemon, apitest.WithFields(map[string]any{
		"task": task, "step": 1, "kind": "step", "role": "implementer", "generation": generation,
	}, fields)), http.StatusOK)
}

func (mixed mixedRuns) made() []string {
	return []string{mixed.native, mixed.first, mixed.unplanned, mixed.second, mixed.waiting, mixed.beside}
}

func runIDsInOrder(runs []model.StepRecord) []string {
	ids := make([]string, len(runs))
	for index, run := range runs {
		ids[index] = run.ID
	}
	return ids
}

func sortedRunIDs(runs []model.StepRecord) []string {
	ids := runIDsInOrder(runs)
	slices.Sort(ids)
	return ids
}

func readAs[T any](t *testing.T, handler http.Handler, path, login string) T {
	t.Helper()
	return apitest.DecodeBody[T](t, apitest.WantStatus(t, "read "+path+" as "+login,
		apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK))
}

func TestTheRunsOfAnIssueAreWholeAndKeepTheirOrder(t *testing.T) {
	t.Parallel()
	mixed := newMixedRuns(t, nil)
	before := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	if got := runIDsInOrder(before.Runs); !slices.Equal(got, mixed.made()) {
		t.Fatalf("the runs are %v, want %v in the order in which they were made", got, mixed.made())
	}
	type place struct {
		task       string
		generation int64
	}
	want := []place{{"work", 1}, {"later", 1}, {"aside", 1}, {"later", 2}, {"later", 2}, {"work", 2}}
	for index, run := range before.Runs {
		if got := (place{run.Task, run.Generation}); got != want[index] {
			t.Errorf("the run %s is of %+v, want %+v", run.ID, got, want[index])
		}
	}
	var planned []string
	for _, task := range before.Tasks {
		planned = append(planned, task.Task)
	}
	if !slices.Equal(planned, []string{"work", "apart", "later"}) {
		t.Errorf("the tasks are %v, want those of the plan: work, apart and later", planned)
	}

	mixed.write(t, mixed.waiting, "later", 2, map[string]any{"started_at": apitest.At(-60)})
	mixed.write(t, mixed.second, "later", 2, map[string]any{"result": "passed", "ended_at": apitest.At(25)})
	after := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	if got := runIDsInOrder(after.Runs); !slices.Equal(got, mixed.made()) {
		t.Fatalf("after one run started and another ended the runs are %v, want the order %v of before", got, mixed.made())
	}
	if started := after.Runs[4].StartedAt; started == nil || !started.Equal(apitest.At(-60)) {
		t.Errorf("the run that waited started at %v, want %s", started, apitest.At(-60))
	}
	if ended := after.Runs[3]; ended.EndedAt == nil || ended.Result != "passed" {
		t.Errorf("the run that ended is %s, want its end and its result", apitest.AsJSON(t, ended))
	}
}

func TestTheRunsOfAnIssueTellWhatTheReadsTheyReplaceTell(t *testing.T) {
	t.Parallel()
	type records = []map[string]any
	mixed := newMixedRuns(t, nil)
	issue := mixed.Issue.Key
	testserver.PublishRoleHolderSessionSet(t, mixed.Handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: "ses-architect", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester")},
		{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
	})
	apitest.WantStatus(t, "write an attestation", mixed.Call(t, http.MethodPut, "/attestations/1/default/default/3", testserver.TourBearer("agent-token"), map[string]any{
		"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)),
		"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": apitest.HeadX, "read_head": apitest.HeadX, "verdict": "pass",
	}), http.StatusOK)

	now := readAs[struct {
		Tasks        records         `json:"tasks"`
		Runs         records         `json:"runs"`
		Attestations records         `json:"attestations"`
		Holders      records         `json:"holders"`
		Revision     float64         `json:"holders_revision"`
		Next         json.RawMessage `json:"next"`
	}](t, mixed.Handler, mixed.path, "alice")
	if len(now.Runs) != len(mixed.made()) || len(now.Attestations) != 1 || len(now.Holders) != 3 || now.Revision == 0 {
		t.Fatalf("the runs answer holds %d runs, %d attestations and %d holders at revision %v, want %d, 1 and 3 at a revision",
			len(now.Runs), len(now.Attestations), len(now.Holders), now.Revision, len(mixed.made()))
	}
	if string(now.Next) != "null" {
		t.Errorf("the runs answer holds the next page %q, want null on an answer that leaves no run out", now.Next)
	}
	same := func(t *testing.T, what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the runs answer holds\n%s\nwant\n%s", what, apitest.AsJSON(t, got), apitest.AsJSON(t, want))
		}
	}
	byID := func(runs records) map[string]map[string]any {
		held := make(map[string]map[string]any, len(runs))
		for _, run := range runs {
			held[run["id"].(string)] = run
		}
		return held
	}

	old := "/api/v2/issues/" + issue
	same(t, "GET "+old+"/steps", byID(now.Runs), byID(readAs[struct {
		Items records `json:"items"`
	}](t, mixed.Handler, old+"/steps?limit=200", "alice").Items))
	for path, tasks := range map[string]records{
		old + "/step-tasks": readAs[struct {
			Items records `json:"items"`
		}](t, mixed.Handler, old+"/step-tasks?limit=200", "alice").Items,
		"/api/v1/issues/" + issue + "/steps": readAs[struct {
			Tasks records `json:"tasks"`
		}](t, mixed.Handler, "/api/v1/issues/"+issue+"/steps", "alice").Tasks,
	} {
		var runs records
		for _, task := range tasks {
			for _, run := range task["steps"].([]any) {
				runs = append(runs, run.(map[string]any))
			}
		}
		same(t, "the runs of GET "+path, byID(now.Runs), byID(runs))
	}
	same(t, "GET "+old+"/attestations", now.Attestations, readAs[struct {
		Attestations records `json:"attestations"`
	}](t, mixed.Handler, old+"/attestations", "alice").Attestations)
	same(t, "GET "+old+"/role-holder-session-set", now.Holders, readAs[struct {
		Holders records `json:"holders"`
	}](t, mixed.Handler, old+"/role-holder-session-set", "alice").Holders)

	stepped := newRunsRig(t, mixed.RouteTour)
	stepped.SetPlan(t, map[string]any{"id": "work", "steps": []string{"implementer", "tester"}, "needs": []string{}},
		map[string]any{"id": "later", "steps": []string{"implementer"}, "needs": []string{"work"}})
	mixedRuns{TaskWorkflowRig: stepped}.write(t, uuid.NewString(), "work", 1, map[string]any{"started_at": apitest.At(0)})
	planned := readAs[struct {
		Tasks records `json:"tasks"`
	}](t, mixed.Handler, "/api/v2/issues/"+stepped.Issue.Key+"/runs", "alice").Tasks
	listed := readAs[struct {
		Items records `json:"items"`
	}](t, mixed.Handler, "/api/v2/issues/"+stepped.Issue.Key+"/step-tasks", "alice").Items
	for _, task := range listed {
		delete(task, "steps")
	}
	if len(planned) != 2 {
		t.Errorf("the runs answer holds the tasks %v, want the two of the plan", planned)
	}
	same(t, "the tasks of GET /step-tasks for a plan that names the steps of its tasks", planned, listed)

	type folded struct {
		Holders  []model.IssueRoleHolderRecord `json:"holders"`
		Revision *int64                        `json:"revision"`
	}
	runs := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	chosen := map[string]legionkit.IssueRoleHolderSetRecord{}
	for _, holder := range runs.Holders {
		if held, known := chosen[holder.Role]; !known || worksBefore(holder, held) {
			chosen[holder.Role] = holder
		}
	}
	for _, path := range []string{old + "/role-holder-set", "/api/v1/issues/" + issue + "/role-holders"} {
		answer := readAs[folded](t, mixed.Handler, path, "alice")
		if len(answer.Holders) != len(chosen) {
			t.Errorf("GET %s answers %+v, want one session of each role of %+v", path, answer.Holders, chosen)
		}
		for _, holder := range answer.Holders {
			if got := chosen[holder.Role]; got.Session != holder.Session || !got.RecordedAt.Equal(holder.RecordedAt) {
				t.Errorf("GET %s gives %s the holder %+v, and the runs answer gives it %+v", path, holder.Role, holder, got)
			}
		}
		if answer.Revision != nil && *answer.Revision != runs.HoldersRevision {
			t.Errorf("GET %s answers the revision %d, and the runs answer %d", path, *answer.Revision, runs.HoldersRevision)
		}
	}
}

func worksBefore(left, right legionkit.IssueRoleHolderSetRecord) bool {
	if left.WorksStep != right.WorksStep {
		return left.WorksStep
	}
	return cmp.Or(left.RecordedAt.Compare(right.RecordedAt), strings.Compare(left.Session, right.Session)) > 0
}

func TestTheRunsOfAnIssueAtAPastTime(t *testing.T) {
	t.Parallel()
	mixed := newMixedRuns(t, nil)
	live := func(tag string) *httptest.ResponseRecorder {
		t.Helper()
		return mixed.Serve(conditionalRead(t, mixed.path, tag))
	}
	type answer = map[string]any
	runsOf := func(read answer) []any { return read["runs"].([]any) }
	then := apitest.DecodeBody[answer](t, apitest.WantStatus(t, "read the runs before the cut", live(""), http.StatusOK))
	cut := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, cut.Time())

	mixed.write(t, mixed.first, "later", 1, map[string]any{"result": "passed", "ended_at": apitest.At(25)})
	mixed.write(t, mixed.waiting, "later", 2, map[string]any{"started_at": apitest.At(30)})
	mixed.write(t, uuid.NewString(), "later", 2, map[string]any{"started_at": apitest.At(40)})
	apitest.WantStatus(t, "report the native run", mixed.Submit(t, mixed.native, mixed.binding, mixed.worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	team := uuid.NewString()
	mixed.Confirm(t, mixed.Take(t, "apart", team), team, mixed.Worker(t, "issue-runs-later-worker"))
	now := apitest.WantStatus(t, "read the runs after the cut", live(""), http.StatusOK)
	if got := len(runsOf(apitest.DecodeBody[answer](t, now))); got != len(mixed.made())+2 {
		t.Fatalf("the present answer holds %d runs, want the %d of before the cut and two more", got, len(mixed.made()))
	}

	past := apitest.WantStatus(t, "read the runs at the cut", mixed.Serve(conditionalRead(t, testserver.WithAsOf(t, mixed.path, cut), "")), http.StatusOK)
	read := apitest.DecodeBody[answer](t, past)
	for _, member := range []string{"holders", "holders_revision"} {
		if value, given := read[member]; given {
			t.Errorf("the answer at the cut holds %s %v, and no record gives it", member, value)
		}
		delete(then, member)
	}
	if got, want := len(runsOf(read)), len(runsOf(then)); got != want {
		t.Fatalf("the answer at the cut holds %d runs, want the %d of then", got, want)
	}
	for index, run := range runsOf(read) {
		held := runsOf(then)[index].(answer)
		for member, value := range run.(answer) {
			if !reflect.DeepEqual(value, held[member]) {
				t.Errorf("the run %v at the cut has the %s %v, want the %v of then", held["id"], member, value, held[member])
			}
		}
		for member := range held {
			if _, given := run.(answer)[member]; !given && held["id"] != mixed.native {
				t.Errorf("the run %v at the cut has no %s, and a record gives it", held["id"], member)
			}
		}
	}
	for _, member := range []string{"issue", "tasks", "attestations"} {
		if !reflect.DeepEqual(read[member], then[member]) {
			t.Errorf("the %s at the cut are %v, want the %v of then", member, read[member], then[member])
		}
	}

	liveTag, pastTag := now.Header().Get("ETag"), past.Header().Get("ETag")
	if liveTag == "" || pastTag == liveTag {
		t.Errorf("the present answer has the tag %q and the one at the cut %q, want two tags", liveTag, pastTag)
	}
	apitest.WantStatus(t, "read the cut with the present answer's tag",
		mixed.Serve(conditionalRead(t, testserver.WithAsOf(t, mixed.path, cut), liveTag)), http.StatusOK)
	if pastTag != "" {
		apitest.WantStatus(t, "read the present with the tag of the cut", live(pastTag), http.StatusOK)
	}
	apitest.WantStatus(t, "read the present with its own tag", live(liveTag), http.StatusNotModified)
}

func conditionalRead(t *testing.T, path, tag string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	return request
}

func TestTheRunsOfAnIssueRefuseWhatNoRecordGivesAtAPastTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	issue := testserver.CreateTestIssue(t, handler, "LEG", "An issue made after the cut")
	path := "/api/v2/issues/" + issue + "/runs"
	get := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	}
	apitest.ExpectRefusal(t, "an issue made after the cut", get(testserver.WithAsOf(t, path, cut)), http.StatusNotFound, "ISSUE_NOT_FOUND")
	later := asof.CutAt(apitest.DatabaseClock(t, database))
	apitest.AwaitDatabasePast(t, database, later.Time())
	apitest.ExpectRefusal(t, "the open conversations of a past time",
		get(testserver.WithAsOf(t, path+"?include=conversation_sessions", later)), http.StatusBadRequest, "AS_OF_NOT_SERVED")
	apitest.WantStatus(t, "read an issue with no plan and no run at a past time", get(testserver.WithAsOf(t, path, later)), http.StatusOK)
}

func TestTheRunsOfAnIssueHideTheRunsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.BrokerTestProject)
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with the runs of two projects", nil)
	hidden, seen := uuid.NewString(), uuid.NewString()
	for minute, run := range []struct{ project, id string }{{apitest.PrivateTestProject, hidden}, {apitest.BrokerTestProject, seen}} {
		token := "issue-runs-daemon-" + run.project
		rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, run.project))
		apitest.RequireTaken(t, "write the run of "+run.project, rig.Send(t, token, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+run.id,
			apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(run.project)), map[string]any{"started_at": apitest.At(minute)})), http.StatusOK)
	}
	rig.MakePrivate(t)

	daemon, agent := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject), apitest.LiveNamedToken(rig.Caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.PrivateTestProject}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-outsiders-agent-that-names-it"
	rig.Broker.Says(daemonToken, daemon)
	rig.Broker.Says(agentToken, agent)
	byToken := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	byPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	for _, reader := range []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
		want []string
	}{
		{"the hidden project's owner", byPerson(apitest.BrokerTestPerson), []string{hidden, seen}},
		{"an agent that names the hidden project", byToken(apitest.NamingToken), []string{hidden, seen}},
		{"the hidden project's own daemon for an outsider", byToken(daemonToken), []string{hidden, seen}},
		{"an agent that names another project", byToken(apitest.ScopedToken), []string{seen}},
		{"an outsider's agent that names the hidden project", byToken(agentToken), []string{seen}},
		{"an outsider", byPerson(apitest.SightOutsider), []string{seen}},
		{"a restricted member", byPerson(apitest.SightRestricted), []string{seen}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			old := apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, apitest.WantStatus(t, "read the steps",
				reader.read("/api/v2/issues/"+issue+"/steps"), http.StatusOK))
			for _, path := range []string{"/api/v2/issues/" + issue + "/runs", testserver.WithAsOf(t, "/api/v2/issues/"+issue+"/runs", cut)} {
				response := apitest.WantStatus(t, "read "+path, reader.read(path), http.StatusOK)
				read := apitest.DecodeBody[apiissues.IssueRuns](t, response)
				if got := runIDsInOrder(read.Runs); !slices.Equal(got, reader.want) {
					t.Errorf("GET %s answers the runs %v, want %v", path, got, reader.want)
				}
				if got, want := sortedRunIDs(read.Runs), sortedRunIDs(old.Items); !slices.Equal(got, want) {
					t.Errorf("GET %s answers the runs %v, and the steps read %v", path, got, want)
				}
				for index, run := range read.Runs {
					if run.Attempt != index+1 {
						t.Errorf("GET %s gives the run %s the attempt %d, want %d, its place among the runs that the reader sees", path, run.ID, run.Attempt, index+1)
					}
				}
				if body := response.Body.String(); len(reader.want) == 1 && (strings.Contains(body, hidden) || strings.Contains(body, apitest.PrivateTestProject)) {
					t.Errorf("GET %s names the hidden run or its project: %s", path, body)
				}
			}
		})
	}
}

func TestTheRunsOfAnIssueHideTheNativeRunOfAHiddenTeam(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	taker, team, attempt := issuestest.TakeNativeStepFromPrivateTeam(t, source)
	worker := taker.Worker(t, "issue-runs-private-team")
	apitest.WantStatus(t, "confirm the private team's launch", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, attempt)}), http.StatusOK)
	outsider := testserver.OutageByItsDaemon(t, source.RouteTour, source.Project(t), nil).As
	for _, reader := range []struct {
		name   string
		caller testserver.TourCaller
		want   []string
	}{
		{"the team's daemon", taker.Daemon, []string{attempt}},
		{"another project's daemon", outsider, []string{}},
	} {
		response := apitest.WantStatus(t, "read the runs as "+reader.name, source.Call(t, http.MethodGet, "/runs", reader.caller, nil), http.StatusOK)
		if got := runIDsInOrder(apitest.DecodeBody[apiissues.IssueRuns](t, response).Runs); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads the runs %v, want %v", reader.name, got, reader.want)
		}
		if body := response.Body.String(); len(reader.want) == 0 && strings.Contains(body, attempt) {
			t.Errorf("the answer to %s names the hidden run: %s", reader.name, body)
		}
	}
}

func TestTheRunsOfAnIssueDoNotMixOldAccessWithNewRuns(t *testing.T) {
	t.Parallel()
	const project = "RUNSNAP"
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := testserver.CreateTestIssue(t, writer, project, "An issue that turns private")
	path := "/api/v2/issues/" + issue + "/runs"
	var run string
	commits.Arm(func() {
		run = apitest.StartRun(t, writer, project, issue, "work", "implementer", 1, 1, apitest.StepStart)
		testserver.MakeProjectPrivate(t, database, deps, project)
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	if !commits.Fired() || run == "" {
		t.Fatal("no run landed while the request read project access")
	}
	apitest.ExpectRefusal(t, "a read that began before the project turned private", response, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if got := runIDsInOrder(readAs[apiissues.IssueRuns](t, handler, path, "alice").Runs); !slices.Equal(got, []string{run}) {
		t.Errorf("the owner reads the runs %v, want the new run %s", got, run)
	}
}

func TestTheRunsOfAnIssueTakeTheSameStatementsForAnyNumberOfRuns(t *testing.T) {
	t.Parallel()
	trips := &testserver.RoundTrips{}
	mixed := newMixedRuns(t, trips)
	count := func(path string) []string {
		t.Helper()
		trips.Take()
		apitest.WantStatus(t, "read "+path, apitest.CountedGet(t, mixed.Handler, path), http.StatusOK)
		return trips.Take()
	}
	cut := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, cut.Time())
	paths := []string{mixed.path, testserver.WithAsOf(t, mixed.path, cut)}
	few := make([][]string, len(paths))
	for index, path := range paths {
		count(path)
		few[index] = count(path)
	}
	for index := range 60 {
		mixed.write(t, uuid.NewString(), []string{"later", "aside", "another"}[index%3], 1+index%2,
			map[string]any{"started_at": apitest.StepStart.Add(time.Duration(index) * time.Hour)})
	}
	later := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, later.Time())
	paths[1] = testserver.WithAsOf(t, mixed.path, later)
	for index, path := range paths {
		if many := count(path); len(many) != len(few[index]) {
			t.Errorf("GET %s sends %d statements with 65 runs and %d with 5, want the same number:\n%s",
				path, len(many), len(few[index]), strings.Join(many, "\n---\n"))
		}
	}
	for table, want := range map[string]int{
		"public.workflow_task_attempts a": 1, "issue_role_session_holders": 1, "'attestation_run'": 1,
	} {
		got := 0
		for _, statement := range few[0] {
			if strings.Contains(statement, table) {
				got++
			}
		}
		if got != want {
			t.Errorf("a read of the runs names %s in %d statements, want %d", table, got, want)
		}
	}
}
