//go:build testhooks

package workflow_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// One issue keeps its plan with one team while that team's architect is replaced, then passes the
// plan to another team. Only the current architect of the current holder decides, a changed request
// under a used key decides nothing, and the earlier launch of the issue's task reports nothing that
// counts once its replacement has started.
func TestOnlyTheCurrentHoldersCurrentArchitectDecidesAndNoStaleRequestChangesTheWork(t *testing.T) {
	t.Parallel()
	s := newDecisionStory(t)
	start := s.decisions(t)

	apitest.WantStatus(t, "the replaced architect cannot decide the plan",
		s.decide(t, uuid.NewString(), s.replaced, s.selection(2, "replaced"), ""), http.StatusForbidden)
	apitest.WantStatus(t, "the daemon cannot relay a replaced architect's plan",
		s.decide(t, uuid.NewString(), s.Daemon, apitest.WithFields(s.selection(2, "relayed"), map[string]any{
			"plan_attempt": s.held.Custody, "architect_session": s.replaced.Token,
		}), ""), http.StatusForbidden)
	s.requireNoDecision(t, "the replaced architect's writes", start, s.held)

	join := s.Take(t, "join", s.Team)
	earlier := s.Worker(t, "session-earlier-joiner")
	earlierBinding := s.launch(t, join, 1, earlier)
	apitest.WantStatus(t, "end the earlier launch before its replacement starts", s.Call(t, http.MethodDelete,
		"/runs/"+join+"/launches/1?cancel=true", s.Daemon, nil), http.StatusOK)
	replacement := s.Worker(t, "session-replacement-joiner")
	replacementBinding := s.launch(t, join, 2, replacement)
	started := apitest.TaskAttemptIn(t, s.Workflow(t), join)
	if len(started.Launches) != 2 || !started.Launches[0].Retired || started.Launches[1].Retired ||
		started.Launches[1].Session != replacement.Token || started.Report != nil {
		t.Fatalf("the replacement did not start on the same attempt: %+v", started)
	}
	accepted := func() int64 {
		t.Helper()
		return apitest.CountRows(t, s.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, s.Issue.Key)
	}
	acceptedBefore := accepted()
	facts := report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead}
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "answer the earlier launch's report",
		s.Submit(t, join, earlierBinding, earlier, facts), http.StatusOK))
	if late.Status != report.Historical || !late.ForLaunch(s.Issue.Key, join, 1, earlier.Token) {
		t.Fatalf("the earlier launch's report was taken as %+v, want history of launch 1 alone", late)
	}
	if got := accepted(); got != acceptedBefore {
		t.Fatalf("the earlier launch's report accepted %d reports, want none", got-acceptedBefore)
	}
	if after := apitest.TaskAttemptIn(t, s.Workflow(t), join); !reflect.DeepEqual(after, started) {
		t.Fatalf("the earlier launch's report changed its replacement: before %+v, after %+v", started, after)
	}
	current := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the replacement reports the same work",
		s.Serve(s.ReportRequest(t, join, replacement, report.Submission{Launch: 2, BindingID: replacementBinding, Facts: facts}, uuid.NewString())), http.StatusOK))
	if current.Status != report.Accepted || !current.ForLaunch(s.Issue.Key, join, 2, replacement.Token) || accepted() != acceptedBefore+1 ||
		apitest.TaskAttemptIn(t, s.Workflow(t), join).Report.ID != current.ID {
		t.Fatalf("the replacement's report is %+v, want the one accepted report of launch 2", current)
	}

	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "a person closes the first team's plan task", s.Call(t, http.MethodPost, "/tasks/@plan/release/close",
		testserver.TourPerson("alice"), map[string]any{"team_run": s.Team, "attempt": s.held.Custody}), http.StatusOK))
	apitest.WantStatus(t, "a person opens the plan task once the first team has stopped", s.Call(t, http.MethodPost, "/tasks/@plan/release/open",
		testserver.TourPerson("alice"), map[string]any{"team_run": s.Team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}),
		http.StatusOK)
	opened := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the released plan task",
		s.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if opened.PlanCustody == nil || !opened.PlanCustody.Ready {
		t.Fatalf("the released plan task is not ready for another team: %+v", opened.PlanCustody)
	}
	holder, team := testserver.ActiveTaskTeam(t, s.RouteTour)
	apitest.WantStatus(t, "name the other team's own architect", holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-holder-architect"}}}), http.StatusOK)
	architect := holder.Worker(t, "session-holder-architect")
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the other team takes the same plan task",
		s.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.WithFields(apitest.OutsideTaskTakeBody(
			holder.Issue.Key, team, opened.PlanCustody.ReadinessRevision, apitest.SettlementRepo, "planner"),
			map[string]any{"architect_session": architect.Token})), http.StatusOK))
	moved := s.state(t)
	if grant.TeamRun != team || moved.Custody != grant.Attempt || moved.Team != team || moved.Plan != s.held.Plan ||
		moved.Status != s.held.Status || moved.Parent != s.held.Parent {
		t.Fatalf("custody moved to %+v under grant %+v, want team %s holding the same plan of the same issue", moved, grant, team)
	}
	transferred := s.decisions(t)
	apitest.WantStatus(t, "the former holder cannot select a plan",
		s.decide(t, uuid.NewString(), s.current, s.selection(2, "former-holder"), ""), http.StatusForbidden)
	apitest.WantStatus(t, "the former holder's daemon cannot relay its old grant",
		s.decide(t, uuid.NewString(), s.Daemon, apitest.WithFields(s.selection(2, "former-grant"), map[string]any{
			"plan_attempt": s.held.Custody, "architect_session": s.current.Token,
		}), ""), http.StatusConflict)
	s.requireNoDecision(t, "the former holder's writes", transferred, moved)

	plan, key := uuid.NewString(), uuid.NewString()
	body := s.selection(2, "holder")
	decided := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the current holder's architect decides the plan",
		s.decide(t, plan, architect, body, key), http.StatusOK))
	committed := s.decisions(t)
	if len(committed) != len(transferred)+1 {
		t.Fatalf("the current holder's decision committed %d plan decisions, want one", len(committed)-len(transferred))
	}
	decision := committed[len(committed)-1]
	if decided.ID != plan || len(decided.Tasks) != 2 || decided.Tasks[1].ID != "holder" ||
		decision.Actor.Kind != "session" || decision.Actor.ID != architect.Token || !reflect.DeepEqual(decision.Record.PlanRecord, decided) {
		t.Fatalf("the current holder's decision stored %+v by %+v, want plan %s by %s as answered %+v",
			decision.Record.PlanRecord, decision.Actor, plan, architect.Token, decided)
	}
	decidedState := s.state(t)
	if decidedState.Plan != plan || decidedState.Custody != grant.Attempt {
		t.Fatalf("the current holder's decision left %+v, want plan %s under grant %s", decidedState, plan, grant.Attempt)
	}

	changed := s.decide(t, plan, architect, s.selection(2, "changed"), key)
	apitest.WantStatus(t, "refuse the changed request under the decision's key", changed, http.StatusUnprocessableEntity)
	refusal := apitest.RequireRefused(t, changed, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	if apitest.Replayed(changed) || refusal.Error != contracts.IdempotencyKeyHeader+` "`+key+`" was already used for a different request; this request was not run: a changed request needs a new key` {
		t.Fatalf("the changed request under the decision's key answered %s, want the key refused as reused", changed.Body.String())
	}
	s.requireNoDecision(t, "the changed request under the decision's key", committed, decidedState)
	stored := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the decided plan",
		s.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if stored.Plan == nil || !reflect.DeepEqual(stored.Plan.Tasks, decided.Tasks) {
		t.Fatalf("the stored plan is %+v, want the decided tasks %+v", stored.Plan, decided.Tasks)
	}
}
