//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestThePlanHolderOfAPrivateProjectSelectsItsPlan(t *testing.T) {
	t.Parallel()
	work, next := map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "next", "role": "tester"}
	t.Run("the issue's own daemon", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		testserver.ActivateTaskTeam(t, rig)
		attempt := rig.PlanCustody(t).Attempt
		apitest.WantStatus(t, "select the plan while its project is public", rig.SelectPlan(t, rig.Daemon, attempt, work), http.StatusOK)
		rig.MakePrivateNamingItsWriter(t, core.LegionProjectOfForTest(rig.Issue.Key))
		apitest.WantStatus(t, "select the next plan of the private project", rig.SelectPlan(t, rig.Daemon, attempt, work, next), http.StatusOK)
		apitest.WantStatus(t, "refuse an attempt that does not hold the plan", rig.SelectPlan(t, rig.Daemon, uuid.NewString(), work), http.StatusConflict)
	})
	t.Run("the daemon of the team that took the plan", func(t *testing.T) {
		t.Parallel()
		source := testserver.NewTaskWorkflowRig(t)
		testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
		source.SetPlan(t, work)
		holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
		other, _ := testserver.ActiveTaskTeam(t, source.RouteTour)
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source's plan task", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
			apitest.OutsideTaskTakeBody(holder.Issue.Key, team, source.PlanCustody(t).ReadinessRevision, "acme/source", "planner")), http.StatusOK))
		apitest.WantStatus(t, "select the source's plan while the team's project is public", source.SelectPlan(t, holder.Daemon, grant.Attempt, work), http.StatusOK)
		source.MakePrivateNamingItsWriter(t, core.LegionProjectOfForTest(holder.Issue.Key))
		apitest.WantStatus(t, "select the source's next plan from the team's private project", source.SelectPlan(t, holder.Daemon, grant.Attempt, work, next), http.StatusOK)
		apitest.WantStatus(t, "refuse a daemon that does not hold the plan", source.SelectPlan(t, other.Daemon, grant.Attempt, work), http.StatusForbidden)
	})
	t.Run("a need of a team's project hidden from its daemon's person", func(t *testing.T) {
		t.Parallel()
		source := testserver.NewTaskWorkflowRig(t)
		testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
		source.SetPlan(t, work)
		holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source's plan task", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
			apitest.OutsideTaskTakeBody(holder.Issue.Key, team, source.PlanCustody(t).ReadinessRevision, "acme/source", "planner")), http.StatusOK))
		project := core.LegionProjectOfForTest(holder.Issue.Key)
		apitest.MakeProjectPrivateTo(t, source.Database, api.ServerDepsForTest(source.Served).Events, project, "bob")
		missing, plan := project+"-999999", uuid.NewString()
		stored := func() [2]int64 {
			return [2]int64{apitest.EventHead(t, source.Database), apitest.CountRows(t, source.Database, `select count(*) from workflow_nodes`)}
		}
		needing := func(key string) *httptest.ResponseRecorder {
			return source.Call(t, http.MethodPut, "/plans/"+plan, holder.Daemon, map[string]any{
				"source": "default", "generation": 1, "tasks": []map[string]any{apitest.GraphTask("work", "dispatch://"+key)},
				"plan_attempt": grant.Attempt, "architect_session": "session-architect",
			})
		}
		before := stored()
		hidden, absent := needing(holder.Issue.Key), needing(missing)
		if hidden.Code < http.StatusBadRequest {
			t.Errorf("a plan that needs the hidden %s: %d %s, want a refusal", holder.Issue.Key, hidden.Code, hidden.Body)
		}
		if differences := apitest.AnswerDifferences(hidden, absent, strings.NewReplacer(missing, holder.Issue.Key)); len(differences) != 0 {
			t.Errorf("a plan that needs the hidden %s %s", holder.Issue.Key, strings.Join(differences, "; "))
		}
		if after := stored(); after != before {
			t.Errorf("the refused plans moved the event head and the workflow nodes from %v to %v", before, after)
		}
	})
	t.Run("the holder of an imported plan whose text changed", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
		document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
		apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
		team := testserver.ActivateTaskTeam(t, rig)
		attempt := rig.PlanCustody(t).Attempt
		planID, importID := uuid.NewString(), uuid.NewString()
		apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
			"import_id": importID,
			"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
				"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
			"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
				"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-retained-implementer").Token, "binding_id": uuid.NewString(),
					"placement": map[string]any{"workspace": "issue", "place_key": "default/build"}}}}},
		}), importID, planID, 1)
		rig.MakePrivateNamingItsWriter(t, core.LegionProjectOfForTest(rig.Issue.Key))
		selectText := func(attempt string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{}, "artifact_id": document.ID, "previous_version": 1, "version": 2,
				"plan_attempt": attempt, "architect_session": "session-architect",
			})
		}
		apitest.WantStatus(t, "refuse an attempt that does not hold the plan", selectText(uuid.NewString()), http.StatusConflict)
		selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the new text of the private project's plan", selectText(attempt), http.StatusOK))
		if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].Text != newText {
			t.Errorf("the holder selected %+v, want version 2 with the text %q", selected, newText)
		}
		step := func() *httptest.ResponseRecorder {
			request := rig.RequestFor(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{}, "artifact_id": document.ID, "previous_version": 1, "version": 2,
				"plan_attempt": attempt, "architect_session": "session-architect",
			})
			request.Header.Set(contracts.IdempotencyKeyHeader, "the-plan-of-the-private-project")
			request.Header.Set(contracts.DispatchInvocationIDHeader, "plan-text-edit")
			request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
			return rig.Serve(request)
		}
		stored := apitest.WantStatus(t, "send the selection as a step", step(), http.StatusOK)
		repeated := apitest.WantStatus(t, "repeat the step", step(), http.StatusOK)
		if apitest.Replayed(stored) || !apitest.Replayed(repeated) {
			t.Errorf("the repeat was answered with headers %v, want the stored answer", repeated.Header())
		}
	})
}

func TestAPlanOfAPrivateProjectBindsNoPullRequestOfOtherWork(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	check := map[string]any{"id": "check", "role": "reviewer", "pull_request": 73}
	bound := func(t *testing.T, rig testserver.TaskWorkflowRig) string {
		t.Helper()
		var issue string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(issue_key, ','), '') from workflow_task_pull_requests where repo = $1 and number = 73`, repo).Scan(&issue); err != nil {
			t.Fatal(err)
		}
		return issue
	}
	refuse := func(t *testing.T, rig testserver.TaskWorkflowRig, want, hidden string) {
		t.Helper()
		before := bound(t, rig)
		answer := apitest.WantStatus(t, "refuse the other work's pull request", rig.SelectPlan(t, rig.Daemon, "", check), http.StatusBadRequest).Body.String()
		if !strings.Contains(answer, want) || hidden != "" && strings.Contains(answer, hidden) {
			t.Errorf("the refusal is %s, want %q and no %q", answer, want, hidden)
		}
		if after := bound(t, rig); after != before {
			t.Errorf("the refused plan moved the pull request from %q to %q", before, after)
		}
	}
	second := func(t *testing.T, rig testserver.TaskWorkflowRig, project string) testserver.TaskWorkflowRig {
		t.Helper()
		other := rig
		other.Issue = apitest.TourIssue{Key: testserver.CreateProjectIssue(t, rig.Handler, project, "Other work of the repository", "Its scope")}
		return other
	}
	t.Run("a pull request bound in the same private project names its task", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		project := core.LegionProjectOfForTest(rig.Issue.Key)
		rig.ServeRepositoryRead(repo)
		testserver.SetDefaultRepository(t, rig.Handler, project, repo)
		testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
		other := second(t, rig, project)
		rig.SetPlan(t, check)
		rig.MakePrivateNamingItsWriter(t, project)
		refuse(t, other, "is already bound to task check in "+rig.Issue.Key, "")
	})
	for _, test := range []struct {
		name    string
		project func(*testing.T, testserver.TaskWorkflowRig) string
	}{
		{"a pull request that names an issue of the same private project", func(_ *testing.T, rig testserver.TaskWorkflowRig) string {
			return core.LegionProjectOfForTest(rig.Issue.Key)
		}},
		{"a pull request that names an issue of a hidden project", func(t *testing.T, rig testserver.TaskWorkflowRig) string { return rig.Project(t) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			project := test.project(t, rig)
			for _, each := range []string{core.LegionProjectOfForTest(rig.Issue.Key), project} {
				testserver.SetDefaultRepository(t, rig.Handler, each, repo)
			}
			other := second(t, rig, project).Issue.Key
			calls := testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repo, "Dispatch: "+other)
			if project == core.LegionProjectOfForTest(rig.Issue.Key) {
				rig.MakePrivateNamingItsWriter(t, project)
			} else {
				apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, project, "bob")
			}
			refuse(t, rig, "already belongs to other work", other)
			if calls.Load() == 0 {
				t.Error("the plan never read the named pull request from GitHub, so its text decided nothing")
			}
		})
	}
}

func TestATerminalPullRequestBoundByAPlanTellsAHiddenDependentOfItsInput(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(apitest.CloseRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.CloseRepo)
	input, dependent := rig.RouteTour.Issue(t).Key, rig.RouteTour.Issue(t).Key
	apitest.WantStatus(t, "block the dependent by the input alone", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+dependent,
		map[string]any{"status": "todo", "blocked_by": []string{input}}, "alice"), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.CloseRepo, apitest.HeadCommit)
	apitest.SeedJoinedPulls(t, rig.Database, input, nil, true)
	apitest.FinishJoinedPull(t, rig.Database)
	for _, hidden := range []string{input, dependent} {
		apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, core.LegionProjectOfForTest(hidden), "bob")
		apitest.WantStatus(t, "hide "+hidden+" from the daemon that writes the plan", rig.Serve(rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
			Method: http.MethodGet, Pattern: "/api/v2/issues/" + hidden}}), testserver.TourRequest{As: rig.Daemon}, "")), http.StatusNotFound)
	}
	after := apitest.EventHead(t, rig.Database)
	answer := apitest.WantStatus(t, "bind the terminal pull request", rig.SelectPlan(t, rig.Daemon, "",
		map[string]any{"id": "check", "role": "reviewer", "pull_request": 1360}), http.StatusOK).Body.String()
	for _, hidden := range []string{input, dependent} {
		if strings.Contains(answer, hidden) {
			t.Errorf("the plan's answer names the hidden %s: %s", hidden, answer)
		}
	}
	testserver.DependencyEventAfter(t, rig.RouteTour, rig.Issue.Key, delivery.FinalizedEventType, after)
	testserver.DependencyEventAfter(t, rig.RouteTour, dependent, model.IssueEligibilityChangedEventType, after)
}
