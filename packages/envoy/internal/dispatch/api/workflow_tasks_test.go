package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const taskWorkflowHead = "0123456789abcdef0123456789abcdef01234567"

type taskWorkflowSnapshot struct {
	Issue string `json:"issue"`
	Plan  struct {
		Tasks []struct {
			ID        string  `json:"id"`
			BlockID   string  `json:"block_id"`
			Workspace *string `json:"workspace"`
		} `json:"tasks"`
	} `json:"plan"`
	Tasks []struct {
		ID                string `json:"id"`
		ReadinessRevision int64  `json:"readiness_revision"`
		Attempt           string `json:"attempt"`
		TeamRun           string `json:"team_run"`
	} `json:"tasks"`
	Attempts []struct {
		ID       string `json:"id"`
		Launches []struct {
			Number  int64  `json:"number"`
			Session string `json:"session"`
		} `json:"launches"`
		Report *report.Receipt `json:"report"`
	} `json:"attempts"`
	Rounds []struct {
		Members []string `json:"members"`
	} `json:"failure_rounds"`
}

type taskTakeResult struct {
	Attempt string `json:"attempt"`
	TeamRun string `json:"team_run"`
}

type taskWorkflowRig struct {
	*routeTour
	issue  tourIssue
	daemon tourCaller
}

func newTaskWorkflowRig(t *testing.T) taskWorkflowRig {
	t.Helper()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	return taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
}

func (rig taskWorkflowRig) requestFor(t *testing.T, method, path string, caller tourCaller, body any) *http.Request {
	t.Helper()
	return rig.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: "/api/v2/issues/" + rig.issue.Key + path}}, tourRequest{As: caller, Body: body}, "")
}

func (rig taskWorkflowRig) call(t *testing.T, method, path string, caller tourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.requestFor(t, method, path, caller, body))
}

func (rig taskWorkflowRig) setPlan(t *testing.T, tasks ...map[string]any) {
	t.Helper()
	wantStatus(t, "register task-form plan", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": tasks,
	}), http.StatusOK)
}

func (rig taskWorkflowRig) snapshot(t *testing.T) taskWorkflowSnapshot {
	t.Helper()
	return decodeBody[taskWorkflowSnapshot](t, wantStatus(t, "read the intended issue's workflow", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func (rig taskWorkflowRig) revision(t *testing.T, task string) int64 {
	t.Helper()
	for _, record := range rig.snapshot(t).Tasks {
		if record.ID == task && record.ReadinessRevision > 0 {
			return record.ReadinessRevision
		}
	}
	t.Fatalf("workflow snapshot has no readiness revision for %q", task)
	return 0
}

func takeTaskBody(team, request string, revision int64) map[string]any {
	return map[string]any{"team_run": team, "request_id": request, "readiness_revision": revision}
}

func (rig taskWorkflowRig) take(t *testing.T, task, team string) string {
	t.Helper()
	response := wantStatus(t, "take "+task, rig.call(t, http.MethodPost, "/tasks/"+task+"/take", rig.daemon, takeTaskBody(team, uuid.NewString(), rig.revision(t, task))), http.StatusOK)
	result := decodeBody[taskTakeResult](t, response)
	if result.Attempt == "" || result.TeamRun != team {
		t.Fatalf("take %s returned %+v, want an attempt for team %s", task, result, team)
	}
	return result.Attempt
}

func (rig taskWorkflowRig) worker(t *testing.T, name string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Projects, answer.Session = []string{legionProjectOf(rig.issue.Key)}, name
	rig.brokerSays(name, answer)
	return tourCaller{Token: name, Broker: caller}
}

func (rig taskWorkflowRig) confirm(t *testing.T, attempt, team string, worker tourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm launch "+attempt, rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding,
	}), http.StatusOK)
	return binding
}

func (rig taskWorkflowRig) submit(t *testing.T, attempt, binding string, caller tourCaller, facts report.Facts) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPut, "/runs/"+attempt+"/report", caller, report.Submission{Launch: 1, BindingID: binding, Facts: facts})
}

func TestTaskTakeGrantsOnlyOneTeam(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	task := "work"
	rig.setPlan(t, map[string]any{"id": task, "role": "implementer"})
	revision := rig.revision(t, task)
	path := "/tasks/" + task + "/take"
	teams := []string{uuid.NewString(), uuid.NewString()}
	requests := []map[string]any{takeTaskBody(teams[0], uuid.NewString(), revision), takeTaskBody(teams[1], uuid.NewString(), revision)}
	first := rig.requestFor(t, http.MethodPost, path, rig.daemon, requests[0])
	second := rig.requestFor(t, http.MethodPost, path, rig.daemon, requests[1])
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, request := range []*http.Request{first, second} {
		go func() {
			<-start
			responses <- rig.serve(request)
		}()
	}
	close(start)
	var grant taskTakeResult
	for range teams {
		response := <-responses
		switch response.Code {
		case http.StatusOK:
			if grant.Attempt != "" {
				t.Fatalf("the second squad also got a take: %s", response.Body.String())
			}
			grant = decodeBody[taskTakeResult](t, response)
		case http.StatusConflict:
		default:
			t.Fatalf("racing take got %d: %s", response.Code, response.Body.String())
		}
	}
	if grant.Attempt == "" || (grant.TeamRun != teams[0] && grant.TeamRun != teams[1]) {
		t.Fatalf("racing takes produced no bound grant: %+v", grant)
	}
	tasks := rig.snapshot(t).Tasks
	if len(tasks) != 1 || tasks[0].Attempt != grant.Attempt || tasks[0].TeamRun != grant.TeamRun || tasks[0].ReadinessRevision <= revision {
		t.Fatalf("snapshot tasks = %+v, want one holder %+v at a newer revision", tasks, grant)
	}
	for _, request := range requests {
		if request["team_run"] == grant.TeamRun {
			repeat := decodeBody[taskTakeResult](t, wantStatus(t, "recover exact take", rig.call(t, http.MethodPost, path, rig.daemon, request), http.StatusOK))
			if repeat != grant {
				t.Fatalf("take retry returned %+v, want %+v", repeat, grant)
			}
			wantStatus(t, "refuse changed retry", rig.call(t, http.MethodPost, path, rig.daemon, withFields(request, map[string]any{"readiness_revision": tasks[0].ReadinessRevision})), http.StatusConflict)
		}
	}
}

func TestTaskFailureRoundCapturesOnlyConfirmedChecks(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	checker := func(id string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}
	}
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, checker("failed"), checker("owed"), checker("held"))
	team := uuid.NewString()
	work := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	workBinding := rig.confirm(t, work, team, worker)
	wantStatus(t, "record finished work", rig.submit(t, work, workBinding, worker, report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	failed, owed, held := rig.take(t, "failed", team), rig.take(t, "owed", team), rig.take(t, "held", team)
	failureBinding, owedBinding := rig.confirm(t, failed, team, worker), rig.confirm(t, owed, team, worker)
	wantStatus(t, "report a failure with no daemon serving", rig.submit(t, failed, failureBinding, worker, report.Facts{Summary: "Needs a fix", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	opened := rig.snapshot(t)
	if len(opened.Rounds) != 1 || len(opened.Rounds[0].Members) != 2 ||
		!strings.Contains(strings.Join(opened.Rounds[0].Members, ","), failed) || !strings.Contains(strings.Join(opened.Rounds[0].Members, ","), owed) {
		t.Fatalf("open rounds = %+v, want only the two confirmed launches %s and %s; not %s", opened.Rounds, failed, owed, held)
	}
	wantStatus(t, "an unconfirmed check cannot begin on held work", rig.call(t, http.MethodPut, "/runs/"+held+"/launches/1", rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
	}), http.StatusConflict)
	facts := report.Facts{Summary: "The second review also fails", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"}
	for range 2 {
		wantStatus(t, "record the owed review", rig.submit(t, owed, owedBinding, worker, facts), http.StatusOK)
	}
	var workAttempts int
	for _, row := range rig.snapshot(t).Tasks {
		if row.ID == "work" && (row.Attempt == "" || row.Attempt == work || row.TeamRun != team) {
			t.Fatalf("work did not reopen for its team: %+v", row)
		}
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1 and task_id = 'work'`, rig.issue.Key).Scan(&workAttempts); err != nil || workAttempts != 2 {
		t.Fatalf("stored work attempts = %d, err=%v; want original and one reopening", workAttempts, err)
	}
}

func TestClosedTaskRetainsItsBoundReportAsHistory(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := rig.confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/report"
	facts := report.Facts{Summary: "Finished before stop", Commit: taskWorkflowHead, Body: "{}"}
	body := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	stalled := rig.requestFor(t, http.MethodPut, path, worker, body)
	wantStatus(t, "close the whole task before delivering the prepared report", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon, map[string]string{"team_run": team}), http.StatusOK)
	before := rig.snapshot(t)
	received := decodeBody[report.Receipt](t, wantStatus(t, "retain the late report", rig.serve(stalled), http.StatusOK))
	if received.ID == "" || received.Status != "historical" || received.Run != attempt || received.Summary != facts.Summary {
		t.Fatalf("late receipt = %+v, want the bound historical report", received)
	}
	again := decodeBody[report.Receipt](t, wantStatus(t, "repeat exact historical report", rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if again.ID != received.ID || again.Status != received.Status {
		t.Fatalf("historical retry = %+v, want %+v", again, received)
	}
	facts.Summary = "Changed retry"
	wantStatus(t, "refuse changed history", rig.submit(t, attempt, binding, worker, facts), http.StatusConflict)
	wantStatus(t, "refuse wrong binding", rig.submit(t, attempt, uuid.NewString(), worker, body.Facts), http.StatusConflict)
	other := rig.worker(t, "session-fedcba9876543210")
	wantStatus(t, "refuse another proven session", rig.submit(t, attempt, binding, other, body.Facts), http.StatusForbidden)
	if after := rig.snapshot(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("history changed current workflow: before=%+v after=%+v", before, after)
	}
}

func TestIssueWorkflowSnapshotQueryCountDoesNotGrowWithTheProject(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	legacy := uuid.NewString()
	rig.writePlan(t, rig.issue, uuid.NewString(), defaultPlanBody(daemonSessionOf(legionProjectOf(rig.issue.Key)), 1))
	rig.writeStep(t, rig.issue, legacy, implementerStart(daemonSessionOf(legionProjectOf(rig.issue.Key))))
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	wantStatus(t, "bind a legacy launch", rig.call(t, http.MethodPut, "/runs/"+legacy+"/launches/1", rig.daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	accepted := decodeBody[report.Receipt](t, wantStatus(t, "write target evidence", rig.submit(t, legacy, binding, worker,
		report.Facts{Summary: "Target evidence", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	if accepted.ID == "" {
		t.Fatal("target report write produced no receipt")
	}

	sent := &storetest.SentStatements{}
	_, github := newGitHubTrap(t)
	handler, counted, _ := newTestServer(t, testServerOptions{store: storetest.SentStore(t, rig.database, sent),
		app: &auth.AppConfig{ClientID: "Iv1.task-workflow", PEM: fixtureAppPEM(t)}, githubAPIBase: github})
	target := "/api/v2/issues/" + rig.issue.Key + "/workflow"
	read := func(extraIssue string) (taskWorkflowSnapshot, int) {
		t.Helper()
		start := len(sent.Statements())
		if extraIssue != "" {
			var title string
			if err := counted.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, extraIssue).Scan(&title); err != nil || title == "" {
				t.Fatalf("execute the extra issue read at the same PostgreSQL boundary: %q %v", title, err)
			}
		}
		response := wantStatus(t, "GET exact workflow target", dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
		if blind := sent.Blind(); len(blind) > 0 {
			t.Fatalf("PostgreSQL statement recorder was blind: %v", blind)
		}
		statements := sent.Statements()[start:]
		count := 0
		for _, statement := range statements {
			if statement.SQL != storetest.PoolPing {
				count++
			}
		}
		if count == 0 {
			t.Fatal("no PostgreSQL statements observed")
		}
		return decodeBody[taskWorkflowSnapshot](t, response), count
	}
	_ = wantStatus(t, "warm the snapshot reader", dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
	before, count := read("")
	if before.Issue != rig.issue.Key || len(before.Plan.Tasks) == 0 || len(before.Attempts) != 1 || before.Attempts[0].ID != legacy ||
		len(before.Attempts[0].Launches) != 1 || before.Attempts[0].Launches[0].Session != worker.Token ||
		before.Attempts[0].Report == nil || before.Attempts[0].Report.ID != accepted.ID || before.Attempts[0].Report.Commit != taskWorkflowHead {
		t.Fatalf("GET %s returned %+v; want its actual plan, launch and receipt %s", target, before, accepted.ID)
	}
	project := legionProjectOf(rig.issue.Key)
	added, err := rig.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Unrelated issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0')
		from generate_series(1001, 1200) n`, project)
	if err != nil || added.RowsAffected() != 200 {
		t.Fatalf("add 200 unrelated issues: %d rows, err=%v", added.RowsAffected(), err)
	}
	withExtra, extraCount := read(project + "-1001")
	if !reflect.DeepEqual(withExtra, before) || extraCount != count+1 {
		t.Fatalf("extra unrelated issue read: count=%d, normal before growth=%d, same evidence=%t", extraCount, count, reflect.DeepEqual(withExtra, before))
	}
	after, afterCount := read("")
	if afterCount != count || !reflect.DeepEqual(after, before) {
		t.Fatalf("target read changed: queries %d -> %d, exact evidence unchanged=%t", count, afterCount, reflect.DeepEqual(after, before))
	}
	t.Logf("target %s: %d PostgreSQL statements before and after 200 unrelated issues; injected control %d; receipt %s", rig.issue.Key, count, extraCount, accepted.ID)
}

func TestTaskPlanKeepsWorkspaceAbsentDistinctFromIssue(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	workspaces := []string{"", "issue", "worktree", "pod"}
	var tasks []map[string]any
	for index, workspace := range workspaces {
		task := map[string]any{"id": fmt.Sprintf("task-%d", index), "role": "implementer"}
		if workspace != "" {
			task["workspace"] = workspace
		}
		tasks = append(tasks, task)
	}
	rig.setPlan(t, tasks...)
	plan := rig.snapshot(t).Plan
	if len(plan.Tasks) != len(workspaces) {
		t.Fatalf("read %d plan tasks, want %d", len(plan.Tasks), len(workspaces))
	}
	for index, workspace := range workspaces {
		got := plan.Tasks[index].Workspace
		if (workspace == "" && got != nil) || (workspace != "" && (got == nil || *got != workspace)) {
			t.Fatalf("task %s workspace = %v, want %q (empty means absent)", plan.Tasks[index].ID, got, workspace)
		}
	}
	legacy := rig.routeTour.issue(t)
	stored := rig.writePlan(t, legacy, uuid.NewString(), defaultPlanBody(daemonSessionOf(legionProjectOf(legacy.Key)), 1))
	if stored.Issue != legacy.Key || len(stored.Tasks) != 1 || len(stored.Tasks[0].Steps) == 0 {
		t.Fatalf("legacy plan write lost its steps: %+v", stored)
	}
}

func TestSerialLessStepTesterStillUsesItsVerdict(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	run := uuid.NewString()
	rig.writeStep(t, rig.issue, run, withFields(implementerStart(daemonSessionOf(legionProjectOf(rig.issue.Key))), map[string]any{"role": "tester", "type": "testing"}))
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	wantStatus(t, "bind legacy tester", rig.call(t, http.MethodPut, "/runs/"+run+"/launches/1", rig.daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	facts := report.Facts{Summary: "Test passed", Commit: taskWorkflowHead, Body: "{}"}
	wantStatus(t, "legacy tester requires a verdict", rig.submit(t, run, binding, worker, facts), http.StatusBadRequest)
	facts.Verdict = "pass"
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "legacy tester may report its verdict", rig.submit(t, run, binding, worker, facts), http.StatusOK))
	if receipt.Verdict != "pass" || receipt.Status != "accepted" || receipt.HandoffID == "" {
		t.Fatalf("legacy tester receipt = %+v, want an accepted pass", receipt)
	}
	wantNoStoredSerial(t, rig.database, receipt.HandoffID)
	if stored := stepOf(t, rig.handler, rig.issue.Key, run); stored.Result != "" || stored.EndedAt != nil {
		t.Fatalf("Dispatch changed the legacy step: %+v", stored)
	}
}
