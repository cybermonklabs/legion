//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type decisionStory struct {
	testserver.TaskSettlementFixture
	replaced testserver.TourCaller
	current  testserver.TourCaller
	held     decisionStoryState
}

type decisionStoryState struct {
	Project string
	Status  string
	Parent  string
	Plan    string
	Custody string
	Team    string
}

func newDecisionStory(t *testing.T) decisionStory {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.GraphTester("check", "join"))
	project := core.LegionProjectOfForTest(f.Issue.Key)
	parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the issue's parent",
		apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The parent of the decided work", "force": true,
		}, "alice"), http.StatusCreated))
	apitest.SetIssueStatus(t, f.Handler, parent.Key, "in_progress")
	apitest.WantStatus(t, "put the issue below its parent", f.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"parent": parent.Key}), http.StatusOK)
	testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
	s := decisionStory{TaskSettlementFixture: f, replaced: f.Worker(t, "session-architect")}
	s.held = s.state(t)
	if s.held.Project != project || s.held.Status != "in_progress" || s.held.Parent != parent.Key || s.held.Plan == "" ||
		s.held.Custody == "" || s.held.Team != f.Team {
		t.Fatalf("the team's custody of the plan is %+v, want team %s holding a selected plan of an in-progress issue of %s under %s",
			s.held, f.Team, project, parent.Key)
	}
	apitest.WantStatus(t, "replace only the team's architect session", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-architect-new"}}}), http.StatusOK)
	s.current = f.Worker(t, "session-architect-new")
	if after := s.state(t); after != s.held {
		t.Fatalf("replacing the architect changed the team's custody: before %+v, after %+v", s.held, after)
	}
	return s
}

func (s decisionStory) state(t *testing.T) decisionStoryState {
	t.Helper()
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the issue's workflow",
		s.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	issue := apitest.DecodeBody[struct {
		Status string  `json:"status"`
		Parent *string `json:"parent"`
	}](t, apitest.WantStatus(t, "read the issue", s.Call(t, http.MethodGet, "", testserver.TourPerson("alice"), nil), http.StatusOK))
	state := decisionStoryState{Project: workflow.Project, Status: issue.Status}
	if issue.Parent != nil {
		state.Parent = *issue.Parent
	}
	if workflow.Plan != nil {
		state.Plan = workflow.Plan.ID
	}
	if workflow.PlanCustody != nil {
		state.Custody, state.Team = workflow.PlanCustody.Attempt, workflow.PlanCustody.TeamRun
	}
	return state
}

func (s decisionStory) selection(generation int, tester string) map[string]any {
	return map[string]any{"source": "default", "generation": generation, "tasks": []map[string]any{
		apitest.JoinedTask(), apitest.GraphTester(tester, "join"),
	}}
}

func (s decisionStory) decide(t *testing.T, plan string, caller testserver.TourCaller, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := s.RequestFor(t, http.MethodPut, "/plans/"+plan, caller, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return s.Serve(request)
}

func (s decisionStory) decisions(t *testing.T) []apitest.RecordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	return apitest.PlanEventsOf(t, s.Database, s.Issue.Key)
}

func (s decisionStory) requireNoDecision(t *testing.T, what string, before []apitest.RecordedEvent[model.PlanRecordedEventPayload], state decisionStoryState) {
	t.Helper()
	if after := s.decisions(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("%s committed plan decisions %+v, want none beyond %+v", what, after[len(before):], before)
	}
	if after := s.state(t); after != state {
		t.Fatalf("%s changed the issue: before %+v, after %+v", what, state, after)
	}
}

func (s decisionStory) launch(t *testing.T, attempt string, number int, worker testserver.TourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind a launch of the attempt", s.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+strconv.Itoa(number)+apitest.DurableReportBind,
		s.Daemon, map[string]any{
			"team_run": s.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead,
			"readiness_revision": s.LaunchRevision(t, attempt),
		}), http.StatusOK)
	return binding
}
