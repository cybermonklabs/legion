package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestUnplannedIssueOffersOneStablePlanTask(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	setIssueStatus(t, rig.handler, rig.issue.Key, "backlog")
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), "acme/source")
	read := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the backlogged source workflow",
			rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	start := read()
	if start.Plan != nil || start.PlanCustody == nil || len(start.Tasks) != 0 || len(start.Attempts) != 0 ||
		start.PlanCustody.Key != "@plan" || !start.PlanCustody.Ready || start.PlanCustody.ReadinessRevision < 1 {
		t.Fatalf("unplanned source has plan %v and workflow %+v; want its one ready plan task", start.Plan, start.TaskWorkflow)
	}
	plan := start.PlanCustody
	if again := read(); again.PlanCustody == nil || again.PlanCustody.Key != plan.Key || again.PlanCustody.ReadinessRevision != plan.ReadinessRevision {
		t.Fatalf("plan task changed on read: before %+v, after %+v", plan, again.PlanCustody)
	}
	taker, team := activeTaskTeam(t, rig.routeTour)
	other, otherTeam := activeTaskTeam(t, rig.routeTour)
	body := outsideTaskTakeBody(taker.issue.Key, team, plan.ReadinessRevision, "acme/source", "planner")
	path := "/tasks/" + plan.Key
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the unplanned source's plan task",
		rig.call(t, http.MethodPost, path+"/take", taker.daemon, body), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("grant %+v does not name the taking team and an attempt", grant)
	}
	held := read()
	if held.Plan != nil || len(held.Tasks) != 0 || held.PlanCustody == nil || held.PlanCustody.Key != plan.Key ||
		held.PlanCustody.Attempt != grant.Attempt || len(held.Attempts) != 1 {
		t.Fatalf("take selected a plan or changed its task identity: %+v", held.TaskWorkflow)
	}
	competing := outsideTaskTakeBody(other.issue.Key, otherTeam, held.PlanCustody.ReadinessRevision, "acme/source", "planner")
	wantStatus(t, "a silent holder keeps its plan task", rig.call(t, http.MethodPost, path+"/take", other.daemon, competing), http.StatusConflict)
	if after := read(); after.PlanCustody == nil || after.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("competing take changed the plan holder: %+v", after.PlanCustody)
	}
	var status string
	var holders int
	if err := rig.database.Pool.QueryRow(t.Context(), `select i.status,
		(select count(*) from issue_role_session_holders h where h.issue_key = i.key)
		from issues i where i.key = $1`, rig.issue.Key).Scan(&status, &holders); err != nil {
		t.Fatal(err)
	}
	if status != "backlog" || holders != 0 {
		t.Fatalf("taking the plan changed source status to %q or assigned %d role holders", status, holders)
	}
}

func TestTaskTakeAndConfirmRequireCurrentSourceApproval(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	wantStatus(t, "record the original source spec gate", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
	}), http.StatusOK)
	team := uuid.NewString()
	path := "/tasks/work/take"
	body := takeTaskBody(team, uuid.NewString(), rig.revision(t, "work"))
	wantStatus(t, "the pending source spec holds implementation", rig.call(t, http.MethodPost, path, rig.daemon, body), http.StatusConflict)
	if got := rig.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("pending approval created attempts: %+v", got.Attempts)
	}
	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	revision := rig.launchRevision(t, attempt)
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": revision}
	reviewDocument(t, rig.handler, rig.issue.Document, "alice", "changes_requested", "The approved implementation scope must be revised.")
	if current := rig.launchRevision(t, attempt); current <= revision {
		t.Fatalf("withdrawing the source approval kept the launch readiness at %d, had %d", current, revision)
	}
	wantStatus(t, "withdrawing source approval stops the first launch",
		rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.launchRevision(t, attempt)
	wantStatus(t, "a fresh readiness revision still waits on the withdrawn approval",
		rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, confirm), http.StatusConflict)
	if got := rig.snapshot(t); len(got.Attempts) != 1 || len(got.Attempts[0].Launches) != 0 {
		t.Fatalf("a refused confirmation changed the attempt or stored a launch: %+v", got.Attempts)
	}
}

func TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	taker, team := activeTaskTeam(t, source.routeTour)
	other, otherTeam := activeTaskTeam(t, source.routeTour)
	revision := source.revision(t, "work")
	takeBody := outsideTaskTakeBody(taker.issue.Key, team, revision, "acme/source", "implementer")
	path := "/tasks/work"
	deny := func(name string, caller tourCaller, changed map[string]any) {
		t.Helper()
		wantStatus(t, name, source.call(t, http.MethodPost, path+"/take", caller, withFields(takeBody, changed)), http.StatusForbidden)
	}
	deny("source daemon cannot use an unrelated team's authority", source.daemon, nil)
	deny("another team run does not authorize a take", taker.daemon, map[string]any{"team_run": otherTeam})
	missingCapability := withFields(takeBody, nil)
	delete(missingCapability, "capability")
	wantStatus(t, "a missing runtime capability does not authorize a take",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, missingCapability), http.StatusForbidden)
	deny("access to a different repository does not authorize a take", taker.daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/fork", "role": "implementer",
	}})
	deny("a different runtime role does not authorize a take", taker.daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/source", "role": "reviewer",
	}})
	deny("a credential without daemon scope does not authorize a take", taker.worker(t, "session-read-only"), nil)
	if got := source.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("refused takes wrote source attempts: %+v", got.Attempts)
	}

	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original backlogged task on the executing team's capacity",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	replayed := decodeBody[taskTakeResult](t, wantStatus(t, "recover the exact outside take after a lost answer",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusOK))
	if replayed != grant {
		t.Fatalf("retry changed the grant from %+v to %+v", grant, replayed)
	}
	confirmPath := "/runs/" + grant.Attempt + "/launches/1"
	worker := taker.worker(t, "session-foreign-worker")
	confirmation := map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": source.launchRevision(t, grant.Attempt),
	}
	wantStatus(t, "the source daemon cannot confirm work for the other team",
		source.call(t, http.MethodPut, confirmPath, source.daemon, confirmation), http.StatusForbidden)
	wantStatus(t, "the taking daemon cannot confirm a checkout in another repository",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, withFields(confirmation, map[string]any{"repository": "acme/fork"})),
		http.StatusConflict)
	wantStatus(t, "the taking daemon confirms the original attempt",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, confirmation), http.StatusOK)
	wantStatus(t, "the foreign worker can receive the exact task",
		source.call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusOK)
	contender := outsideTaskTakeBody(other.issue.Key, otherTeam, source.revision(t, "work"), "acme/source", "implementer")
	wantStatus(t, "the competing eligible team cannot take from a current holder",
		source.call(t, http.MethodPost, path+"/take", other.daemon, contender), http.StatusConflict)
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "the executing daemon closes its task",
		source.call(t, http.MethodPost, path+"/release/close", taker.daemon, map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	wantStatus(t, "the executing daemon presents the exact ended launch",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, map[string]any{
			"team_run": team, "release_id": release.ID, "ended": []map[string]any{{"attempt": grant.Attempt, "number": 1}},
		}), http.StatusOK)
	wantStatus(t, "the original team can replay its completed open",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, map[string]any{
			"team_run": team, "release_id": release.ID, "ended": []map[string]any{{"attempt": grant.Attempt, "number": 1}},
		}), http.StatusOK)
	selected := "/tasks/default%2Fwork/release/"
	untaken := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "the source daemon closes the task again while nobody holds it",
		source.call(t, http.MethodPost, selected+"close", source.daemon, map[string]any{}), http.StatusOK))
	wantStatus(t, "the historical team's run cannot open later untaken custody",
		source.call(t, http.MethodPost, selected+"open", taker.daemon, map[string]any{
			"team_run": team, "release_id": untaken.ID, "ended": []any{},
		}), http.StatusForbidden)
	wantStatus(t, "the source daemon opens the exact untaken release",
		source.call(t, http.MethodPost, selected+"open", source.daemon, map[string]any{
			"release_id": untaken.ID, "ended": []any{},
		}), http.StatusOK)
	contender["readiness_revision"] = source.revision(t, "work")
	next := decodeBody[taskTakeResult](t, wantStatus(t, "another eligible team takes a new attempt after release",
		source.call(t, http.MethodPost, path+"/take", other.daemon, contender), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != otherTeam {
		t.Fatalf("fresh take returned %+v after releasing %+v", next, grant)
	}
	wantStatus(t, "the old take request cannot revive released authority",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusConflict)
	wantStatus(t, "the old confirmation cannot revive released authority",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, confirmation), http.StatusConflict)
	wantStatus(t, "the released worker cannot receive work after the new take",
		source.call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusConflict)
	after := source.snapshot(t)
	if len(after.Tasks) != 1 || after.Tasks[0].Attempt != next.Attempt || len(after.Attempts) != 2 {
		t.Fatalf("stale writes changed custody: %+v", after)
	}
}

func activeTaskTeam(t *testing.T, tour *routeTour) (taskWorkflowRig, string) {
	t.Helper()
	issue := tour.issue(t)
	daemon := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As
	rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: daemon}
	return rig, activateTaskTeam(t, rig)
}

func activateTaskTeam(t *testing.T, rig taskWorkflowRig) string {
	t.Helper()
	daemon := rig.daemon
	wantStatus(t, "start the team's own issue", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	wantStatus(t, "publish the team's current architect", rig.call(t, http.MethodPut, "/role-holder-session-set", daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
	}), http.StatusOK)
	state := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the owning team's plan task",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if state.PlanCustody == nil || !state.PlanCustody.Ready {
		t.Fatalf("the active team's plan is missing or unready: %+v", state.PlanCustody)
	}
	team := uuid.NewString()
	wantStatus(t, "bind the team's run to its own plan task", rig.call(t, http.MethodPost, "/tasks/@plan/take", daemon,
		takeTaskBody(team, uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK)
	return team
}

func outsideTaskTakeBody(issue, team string, revision int64, repo, role string) map[string]any {
	return withFields(takeTaskBody(team, uuid.NewString(), revision), map[string]any{
		"team_issue": issue, "capability": map[string]string{"repository": repo, "role": role},
	})
}

func TestPlanSelectionRequiresTheHoldingTeamsCurrentArchitect(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	holder, team := activeTaskTeam(t, source.routeTour)
	contributor, contributes := activeTaskTeam(t, source.routeTour)
	workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the original source plan",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if workflow.Plan == nil || workflow.PlanCustody == nil {
		t.Fatalf("missing original plan and custody: %+v", workflow)
	}
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the holding team takes the plan task",
		source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon, outsideTaskTakeBody(
			holder.issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("plan grant %+v does not identify the holding team", grant)
	}
	held := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the plan grant with the original plan still selected",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if held.PlanCustody == nil || held.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selected plan lost custody: %+v", held.TaskWorkflow)
	}
	wantStatus(t, "taking an existing plan does not start a second planner",
		source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", holder.daemon, map[string]any{
			"team_run": team, "binding_id": uuid.NewString(), "readiness_revision": held.PlanCustody.ReadinessRevision,
		}), http.StatusConflict)
	wantStatus(t, "the contributor takes the source implementation task",
		source.call(t, http.MethodPost, "/tasks/work/take", contributor.daemon, outsideTaskTakeBody(
			contributor.issue.Key, contributes, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK)
	propose := func(caller tourCaller, attempt, task string, status int) {
		t.Helper()
		body := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "work", "role": "implementer"}, {"id": task, "role": "tester"},
		}}
		if attempt != "" {
			body["plan_attempt"] = attempt
		}
		wantStatus(t, "select plan with "+task, source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body), status)
	}
	propose(contributor.daemon, grant.Attempt, "contributor", http.StatusForbidden)
	propose(source.daemon, "", "source-daemon", http.StatusForbidden)
	previous := holder.worker(t, "session-architect")
	wantStatus(t, "replace the logical architect while keeping the team's plan grant",
		holder.call(t, http.MethodPut, "/role-holder-session-set", holder.daemon, map[string]any{
			"holders": []map[string]any{
				{"role": "architect", "session": previous.Token},
				{"role": "architect", "session": "session-architect-new"},
			},
		}), http.StatusOK)
	propose(previous, "", "replaced-architect", http.StatusForbidden)
	current := holder.worker(t, "session-architect-new")
	propose(current, "", "current-architect", http.StatusOK)
	answer := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source after its current architect selects a plan",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if answer.Plan == nil || len(answer.Plan.Tasks) != 2 || answer.Plan.Tasks[1].ID != "current-architect" ||
		answer.PlanCustody == nil || answer.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selection changed custody or selected the wrong plan: %+v", answer)
	}
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "a person closes the plan after the executing daemon is gone",
		source.call(t, http.MethodPost, "/tasks/@plan/release/close", tourPerson("alice"), map[string]any{
			"team_run": team, "attempt": grant.Attempt,
		}), http.StatusOK))
	wantStatus(t, "the plan had no planner launch still to end", source.call(t, http.MethodPost, "/tasks/@plan/release/open", tourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	propose(source.daemon, "", "released-local-fallback", http.StatusConflict)
	opened := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the released plan task",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if opened.PlanCustody == nil || !opened.PlanCustody.Ready {
		t.Fatalf("released plan was not available for a fresh authorized take: %+v", opened.TaskWorkflow)
	}
	next := decodeBody[taskTakeResult](t, wantStatus(t, "another team takes the released plan",
		source.call(t, http.MethodPost, "/tasks/@plan/take", contributor.daemon, outsideTaskTakeBody(
			contributor.issue.Key, contributes, opened.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != contributes {
		t.Fatalf("handover did not create a fresh plan attempt: old %+v, new %+v", grant, next)
	}
	propose(current, "", "old-holder", http.StatusForbidden)
	propose(holder.daemon, grant.Attempt, "old-grant", http.StatusConflict)
}

func TestSameProjectOutsideTakeRequiresTheExecutingIssue(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	project := legionProjectOf(source.issue.Key)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, project, "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	teamIssue := createProjectIssue(t, source.handler, project, "The team's admitted work", "Team scope")
	taker := taskWorkflowRig{routeTour: source.routeTour, issue: tourIssue{Key: teamIssue}, daemon: source.daemon}
	team := activateTaskTeam(t, taker)
	revision := source.revision(t, "work")
	wantStatus(t, "the project daemon cannot use a same-project backlog issue as its own active team",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, takeTaskBody(team, uuid.NewString(), revision)), http.StatusForbidden)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the daemon names its active same-project team issue",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon,
			outsideTaskTakeBody(teamIssue, team, revision, "acme/source", "implementer")), http.StatusOK))
	answer := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the task's original workflow",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if len(answer.Attempts) != 1 || answer.Attempts[0].ID != grant.Attempt || answer.Attempts[0].TeamIssue != teamIssue ||
		answer.Attempts[0].TeamRun != team || answer.Issue != source.issue.Key {
		t.Fatalf("take lost the source issue or execution identity: %+v", answer.TaskWorkflow)
	}
}

func TestOutsideTaskReportUsesOriginalAttemptAfterSourceParks(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original task",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, outsideTaskTakeBody(
			taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	worker := taker.worker(t, "session-foreign-reporter")
	binding := uuid.NewString()
	launch := "/runs/" + grant.Attempt + "/launches/1"
	wantStatus(t, "confirm the outside launch", source.call(t, http.MethodPut, launch, taker.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, grant.Attempt),
	}), http.StatusOK)
	request := func(proof string) *http.Request {
		t.Helper()
		r := source.requestFor(t, http.MethodGet, launch+"?task=work", taker.daemon, nil)
		r.Header.Set("X-Dispatch-Task-Session", worker.Token)
		r.Header.Set("X-Dispatch-Task-Team", team)
		r.Header.Set("X-Dispatch-Task-Binding", proof)
		return r
	}
	wantStatus(t, "the daemon cannot forward a changed binding", source.serve(request(uuid.NewString())), http.StatusForbidden)
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	wantStatus(t, "the original outside launch remains eligible while its source is parked", source.serve(request(binding)), http.StatusOK)
	takingWorkflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the taking team's native plan grant",
		taker.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if takingWorkflow.PlanCustody == nil || takingWorkflow.PlanCustody.TeamRun != team || takingWorkflow.PlanCustody.Attempt == "" {
		t.Fatalf("outside worker's original plan grant is missing: %+v", takingWorkflow.TaskWorkflow)
	}
	planAttempt := takingWorkflow.PlanCustody.Attempt
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "close only the taking team's plan", taker.call(t, http.MethodPost, "/tasks/@plan/release/close", taker.daemon,
		map[string]any{"team_run": team, "attempt": planAttempt}), http.StatusOK))
	wantStatus(t, "release the plan without cancelling the outside worker", taker.call(t, http.MethodPost, "/tasks/@plan/release/open", taker.daemon,
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	wantStatus(t, "the released plan grant cannot select a plan", taker.call(t, http.MethodPut, "/plans/"+uuid.NewString(), taker.daemon,
		map[string]any{"source": "default", "generation": 1, "plan_attempt": planAttempt,
			"tasks": []map[string]any{{"id": "replacement", "role": "reviewer"}}}), http.StatusConflict)
	wantStatus(t, "the old team cannot request a new start after releasing its plan", source.call(t, http.MethodPut, launch,
		taker.daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding,
			"readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusConflict)
	facts := report.Facts{Summary: "Finished original work", Commit: taskWorkflowHead, Body: "{}"}
	wantStatus(t, "a different worker cannot report for the launch", source.submit(t, grant.Attempt, binding,
		taker.worker(t, "session-unrelated-worker"), facts), http.StatusForbidden)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "the outside worker reports after its team released only the plan",
		source.submit(t, grant.Attempt, binding, worker, facts), http.StatusOK))
	after := source.snapshot(t)
	if receipt.Issue != source.issue.Key || receipt.Run != grant.Attempt || receipt.Session != worker.Token ||
		receipt.Status != report.Accepted || len(after.Attempts) != 1 || after.Attempts[0].Report == nil ||
		after.Attempts[0].Report.ID != receipt.ID || after.Attempts[0].Report.Commit != taskWorkflowHead {
		t.Fatalf("outside report lost its original source or author: receipt %+v, workflow %+v", receipt, after)
	}
}
