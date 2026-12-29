package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const taskWorkflowHead = "0123456789abcdef0123456789abcdef01234567"

type taskWorkflowSnapshot struct {
	Issue    string `json:"issue"`
	Revision int64  `json:"revision"`
	Plan     struct {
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
		Ready             bool   `json:"ready"`
		LaunchReady       *bool  `json:"launch_ready"`
	} `json:"tasks"`
	Attempts []struct {
		ID         string `json:"id"`
		RoleType   string `json:"role_type"`
		Definition struct {
			Type string `json:"type"`
		} `json:"definition"`
		Launches []struct {
			Number            int64  `json:"number"`
			Session           string `json:"session"`
			ReadinessRevision int64  `json:"readiness_revision"`
			RoleType          string `json:"role_type"`
			ReportWriteRoute  string `json:"report_write_route"`
		} `json:"launches"`
		Report      *report.Receipt `json:"report"`
		Decision    string          `json:"decision"`
		CheckSerial int64           `json:"check_serial"`
	} `json:"attempts"`
	Rounds []struct {
		Members []string `json:"members"`
	} `json:"failure_rounds"`
}

type taskTakeResult = report.TaskGrant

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

func (rig taskWorkflowRig) serveTaskPullIdentity(repo string, number int) {
	repositoryID, pullID := testPullIDs(repo, number)
	rig.serveRepositoryRead(repo)
	rig.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": number, "base": map[string]any{
			"repo": map[string]any{"id": repositoryID, "full_name": repo},
		}})
	})
}

// serveRepositoryRead answers GitHub's repository read of repo with the fixtures' repository id
// (testPullIDs), so a later write of repo as a project's default repository records that id for
// the project the way production does (recordProjectRepository, attributionHeld).
func (rig taskWorkflowRig) serveRepositoryRead(repo string) {
	repositoryID, _ := testPullIDs(repo, 0)
	rig.github.answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"pull_requests": "read", "metadata": "read"}})
	})
	rig.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation), func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	rig.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
	})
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

func (rig taskWorkflowRig) launchRevision(t *testing.T, attempt string) int64 {
	t.Helper()
	for _, task := range rig.snapshot(t).Tasks {
		if task.Attempt == attempt {
			return task.ReadinessRevision
		}
	}
	t.Fatalf("no current task for %s", attempt)
	return 0
}

func (rig taskWorkflowRig) requireLaunchReady(t *testing.T, attempt string, ready bool) {
	t.Helper()
	for _, task := range rig.snapshot(t).Tasks {
		if task.Attempt == attempt {
			if task.LaunchReady == nil || *task.LaunchReady != ready {
				t.Fatalf("held attempt %s launch_ready = %v, want an explicit %t", attempt, task.LaunchReady, ready)
			}
			return
		}
	}
	t.Fatalf("no held attempt %s", attempt)
}

func (rig taskWorkflowRig) confirm(t *testing.T, attempt, team string, worker tourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm launch "+attempt, rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding,
		"readiness_revision": rig.launchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (rig taskWorkflowRig) reportRequest(t *testing.T, attempt string, caller tourCaller, body any, key string) *http.Request {
	t.Helper()
	request := rig.requestFor(t, http.MethodPut, "/runs/"+attempt+"/reports", caller, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func (rig taskWorkflowRig) submit(t *testing.T, attempt, binding string, caller tourCaller, facts report.Facts) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.reportRequest(t, attempt, caller, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, uuid.NewString()))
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
		"readiness_revision": rig.launchRevision(t, held),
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
	wantStatus(t, "do not replay a task confirmation as a projected step binding", rig.call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
			"session": worker.Token, "start": 1, "binding_id": binding,
		}), http.StatusNotFound)
	facts := report.Facts{Summary: "Finished before stop", Commit: taskWorkflowHead, Body: "{}"}
	body := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	key := uuid.NewString()
	stalled := rig.reportRequest(t, attempt, worker, body, key)
	wantStatus(t, "close the whole task before delivering the prepared report", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
	before := rig.snapshot(t)
	feed := "/api/v1/issues/" + rig.issue.Key + "/events"
	prior := readFeed(t, rig.handler, feed)
	var last int64
	for _, event := range prior {
		last = max(last, event.ID)
	}
	if last == 0 {
		t.Fatal("the populated issue feed held no events before the historical report")
	}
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
	var refreshed, accepted int
	for _, event := range readFeed(t, rig.handler, feed) {
		if event.ID <= last {
			continue
		}
		switch event.Type {
		case report.TaskChangedEvent:
			refreshed++
		case report.Event:
			accepted++
		}
	}
	if refreshed != 1 || accepted != 0 {
		t.Fatalf("history and exact replay wrote %d task wakes and %d accepted reports; want one and zero", refreshed, accepted)
	}
	after := rig.snapshot(t)
	if after.Revision <= before.Revision {
		t.Fatalf("the task history event did not advance the snapshot revision: %d to %d", before.Revision, after.Revision)
	}
	after.Revision = before.Revision
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("history changed current workflow: before=%+v after=%+v", before, after)
	}
}

func TestIssueWorkflowSnapshotQueryCountDoesNotGrowWithTheProject(t *testing.T) {
	t.Run("step form", func(t *testing.T) { measureWorkflowSnapshot(t, false) })
	t.Run("task form", func(t *testing.T) { measureWorkflowSnapshot(t, true) })
}

func measureWorkflowSnapshot(t *testing.T, taskForm bool) {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	worker := rig.worker(t, "session-0123456789abcdef")
	var run, binding string
	if taskForm {
		rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
		team := uuid.NewString()
		revision := rig.revision(t, "work")
		start := time.Now()
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the target task", rig.call(t, http.MethodPost,
			"/tasks/work/take", rig.daemon, takeTaskBody(team, uuid.NewString(), revision)), http.StatusOK))
		takeTime := time.Since(start)
		run, binding = grant.Attempt, uuid.NewString()
		revision = rig.launchRevision(t, run)
		start = time.Now()
		wantStatus(t, "confirm the target launch", rig.call(t, http.MethodPut, "/runs/"+run+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
		}), http.StatusOK)
		t.Logf("synthetic target take %s, confirmation %s, HTTP handler elapsed", takeTime, time.Since(start))
	} else {
		run, binding = uuid.NewString(), uuid.NewString()
		rig.writePlan(t, rig.issue, uuid.NewString(), defaultPlanBody(daemonSessionOf(legionProjectOf(rig.issue.Key)), 1))
		rig.writeStep(t, rig.issue, run, implementerStart(daemonSessionOf(legionProjectOf(rig.issue.Key))))
		wantStatus(t, "bind a projected step launch", rig.call(t, http.MethodPut, "/runs/"+run+"/launches/1"+durableReportBind, rig.daemon,
			report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	}
	accepted := decodeBody[report.Receipt](t, wantStatus(t, "write target evidence", rig.submit(t, run, binding, worker,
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
	if before.Issue != rig.issue.Key || len(before.Plan.Tasks) == 0 || len(before.Attempts) != 1 || before.Attempts[0].ID != run ||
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
	if taskForm {
		other, err := rig.database.Pool.Exec(t.Context(), `
			with slots as (
				insert into workflow_task_slots (issue_key, task_key, task_id)
				select key, 'default/synthetic', 'synthetic' from issues where project_key = $1 and number between 1001 and 1200
				returning issue_key, task_key, task_id
			)
			insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			select issue_key, task_key, task_id, gen_random_uuid(), $1, gen_random_uuid()::text, 0, '{"id":"synthetic","role":"implementer"}' from slots
		`, project)
		if err != nil || other.RowsAffected() != 200 {
			t.Fatalf("add unrelated task attempts: %d rows, err=%v", other.RowsAffected(), err)
		}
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
	wantStatus(t, "bind legacy tester", rig.call(t, http.MethodPut, "/runs/"+run+"/launches/1"+durableReportBind, rig.daemon,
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

func TestTaskTesterUsesCheckStatesOnTheTestedHead(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "probe", "role": "tester"})
	team := uuid.NewString()
	attempt := rig.take(t, "probe", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	const repo = "acme/widgets"
	binding := uuid.NewString()
	wantStatus(t, "confirm exact tester subject", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "repository": repo, "revision": taskWorkflowHead,
		"readiness_revision": rig.launchRevision(t, attempt),
	}), http.StatusOK)
	otherHead := strings.Repeat("a", 40)
	for index, item := range []struct{ head, state, reason string }{
		{taskWorkflowHead, "no", "fail"}, {otherHead, "yes", ""},
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), `
			with held as (
				insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id,
					check_version, state, reason, roles, event_seq)
				values ($1, $2, $3, 'proof', $4, 1, $5, $6, '{tester}', $7)
			)
			insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks,
				event_seq, verification_serial)
			values ($1, $2, $3, $4, '{proof}', $7, $7)
		`, rig.issue.Key, repo, item.head, rig.issue.Document, item.state, item.reason, index+1); err != nil {
			t.Fatalf("store the observed check state at %s: %v", item.head, err)
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into check_state_serials (issue_key, serial, verification_serial) values ($1, 2, 2)
		on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial
	`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "retain the tester's facts even when its typed pass conflicts with Dispatch",
		rig.submit(t, attempt, binding, worker, report.Facts{Summary: "Tester supplied the evidence", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}),
		http.StatusOK)
	for _, got := range rig.snapshot(t).Attempts {
		if got.ID == attempt {
			if got.Report == nil || got.Report.Commit != taskWorkflowHead || got.Decision != "fail" || got.CheckSerial != 2 {
				t.Fatalf("test attempt = %+v, want the failure at its tested head through serial 2, not its typed pass or the other head", got)
			}
			return
		}
	}
	t.Fatalf("test attempt %s was lost", attempt)
}

func TestTaskReleaseRequiresExactPostCloseLaunchProof(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := rig.confirm(t, attempt, team, worker)
	launch := "/runs/" + attempt + "/launches/1?task=work"
	wantStatus(t, "the current launch is eligible before release", rig.call(t, http.MethodGet, launch, worker, nil), http.StatusOK)
	closePath := "/tasks/work/release/close"
	openPath := "/tasks/work/release/open"
	closeBody := map[string]any{"team_run": team, "attempt": attempt}
	keeperID := uuid.NewString()
	type release struct {
		ID       string                    `json:"release_id"`
		Launches []workflowstore.LaunchEnd `json:"launches"`
	}
	closed := decodeBody[release](t, wantStatus(t, "close custody with the durable operation's release ID",
		rig.call(t, http.MethodPost, closePath, rig.daemon, withFields(closeBody, map[string]any{"release_id": keeperID})), http.StatusOK))
	repeated := decodeBody[release](t, wantStatus(t, "repeat close", rig.call(t, http.MethodPost, closePath, rig.daemon, closeBody), http.StatusOK))
	wantCensus := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}
	if closed.ID != keeperID || repeated.ID != keeperID || !slices.Equal(closed.Launches, wantCensus) ||
		!slices.Equal(repeated.Launches, wantCensus) {
		t.Fatalf("close returned %+v then %+v, want one release", closed, repeated)
	}
	competing := decodeBody[release](t, wantStatus(t, "a different command cannot replace the standing close",
		rig.call(t, http.MethodPost, closePath, rig.daemon, withFields(closeBody, map[string]any{"release_id": uuid.NewString()})), http.StatusOK))
	if competing.ID != closed.ID || !slices.Equal(competing.Launches, closed.Launches) {
		t.Fatalf("a competing command replaced the standing close: before %+v, after %+v", closed, competing)
	}
	wantStatus(t, "the old launch cannot receive work after close", rig.call(t, http.MethodGet, launch, worker, nil), http.StatusConflict)
	echo := map[string]any{"team_run": team, "release_id": closed.ID, "ended": closed.Launches}
	wantStatus(t, "the close response alone contains no process-end proof", rig.call(t, http.MethodPost, openPath, rig.daemon, echo), http.StatusConflict)
	wantStatus(t, "a person must attest the executing daemon and processes have stopped", rig.call(t, http.MethodPost, openPath, tourPerson("alice"), echo), http.StatusConflict)
	wantStatus(t, "a worker cannot attest a team stop", rig.call(t, http.MethodPost, openPath, worker,
		withFields(echo, map[string]any{"verified_team_stop": true})), http.StatusForbidden)
	proof := map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}
	wantStatus(t, "the proof omits the task's confirmed launch", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusConflict)
	proof["ended"] = []map[string]any{{"attempt": attempt, "number": 1, "binding_id": uuid.NewString()}}
	wantStatus(t, "a different binding does not prove this launch", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusConflict)
	proof["ended"] = []map[string]any{{"attempt": attempt, "number": 1, "binding_id": binding}}
	stale := withFields(proof, map[string]any{"release_id": uuid.NewString()})
	wantStatus(t, "the proof names a different close", rig.call(t, http.MethodPost, openPath, rig.daemon, stale), http.StatusConflict)
	wantStatus(t, "the exact post-close proof opens the task", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusOK)
	wantStatus(t, "an exact Open retry returns the completed release", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusOK)
	next := rig.take(t, "work", team)
	if next == attempt {
		t.Fatalf("the same team obtained the retired attempt %s", attempt)
	}
	wantStatus(t, "the old launch stays ineligible after the same team takes again", rig.call(t, http.MethodGet, launch, worker, nil), http.StatusConflict)
	rig.confirm(t, next, team, worker)
	legacy := decodeBody[release](t, wantStatus(t, "close the second grant", rig.call(t, http.MethodPost, closePath, rig.daemon,
		map[string]any{"team_run": team, "attempt": next}), http.StatusOK))
	if len(legacy.Launches) != 1 {
		t.Fatalf("manual release census = %+v, want one confirmed launch", legacy)
	}
	wantStatus(t, "the person can attest the exact stopped team without a worker binding", rig.call(t, http.MethodPost, openPath, tourPerson("alice"),
		map[string]any{"team_run": team, "release_id": legacy.ID, "ended": legacy.Launches, "verified_team_stop": true}), http.StatusOK)
	untaken := "/tasks/" + url.PathEscape(taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work").Key) + "/release/"
	muted := decodeBody[release](t, wantStatus(t, "close the now untaken selected task", rig.call(t, http.MethodPost, untaken+"close", rig.daemon, map[string]any{}), http.StatusOK))
	wantStatus(t, "the former held team cannot open the later untaken close", rig.call(t, http.MethodPost, untaken+"open", rig.daemon,
		map[string]any{"team_run": team, "release_id": muted.ID, "ended": []any{}}), http.StatusConflict)
	wantStatus(t, "the source can open the untaken close", rig.call(t, http.MethodPost, untaken+"open", rig.daemon,
		map[string]any{"release_id": muted.ID, "ended": []any{}}), http.StatusOK)
}

func TestExactProjectCloseComparesHistoricalLaunchesAndReplaysTheOriginalReceipt(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	prior := rig.take(t, "work", team)
	priorBinding := rig.confirm(t, prior, team, rig.worker(t, "session-before-project-release"))
	ordinary := decodeBody[report.TaskRelease](t, wantStatus(t, "close the prior attempt", rig.call(t, http.MethodPost,
		"/tasks/work/release/close", rig.daemon, report.TaskCloseInput{TeamRun: team, Attempt: prior}), http.StatusOK))
	wantStatus(t, "open the prior attempt", rig.call(t, http.MethodPost, "/tasks/work/release/open", rig.daemon, report.TaskOpenInput{
		TeamRun: team, ReleaseID: ordinary.ReleaseID, Ended: []report.LaunchEnd{{Attempt: prior, Number: 1, BindingID: priorBinding}},
	}), http.StatusOK)
	current := rig.take(t, "work", team)
	currentBinding := rig.confirm(t, current, team, rig.worker(t, "session-at-project-release"))
	retire := func(attempt string, want bool) {
		t.Helper()
		tag, err := rig.database.Pool.Exec(t.Context(), `update workflow_run_launches set retired = $3
			where issue_key = $1 and run_id = $2 and launch = 1 and retired <> $3`, rig.issue.Key, attempt, want)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set retirement to %t for the exact fixture launch: %v, %v", want, tag, err)
		}
	}
	retire(prior, false)
	input := report.TaskExactCloseInput{TeamRun: team, Attempt: current, ReleaseID: uuid.NewString(),
		ExpectedLaunches: []report.TaskExactReleaseLaunch{{Attempt: current, Number: 1, BindingID: currentBinding}}}
	const route = "/tasks/work/release/close-exact"
	refuse := func() {
		t.Helper()
		refused := wantStatus(t, "refuse an inexact project Close", rig.call(t, http.MethodPost, route, rig.daemon, input), http.StatusConflict)
		if body := refused.Body.String(); strings.Contains(body, priorBinding) || strings.Contains(body, currentBinding) {
			t.Fatalf("exact Close refusal disclosed a private binding: %s", body)
		}
		var open bool
		err := rig.database.Pool.QueryRow(t.Context(), `select closed_at is null from workflow_task_slots
			where issue_key = $1 and attempt = $2`, rig.issue.Key, current).Scan(&open)
		if err != nil || !open {
			t.Fatalf("inexact Close already froze custody: open %t, error %v", open, err)
		}
	}
	refuse()
	input.ExpectedLaunches = append(input.ExpectedLaunches, report.TaskExactReleaseLaunch{Attempt: prior, Number: 1, BindingID: uuid.NewString()})
	refuse()
	input.ExpectedLaunches[1].BindingID = priorBinding
	close := func() report.TaskRelease {
		t.Helper()
		return decodeBody[report.TaskRelease](t, wantStatus(t, "close the exact historical census",
			rig.call(t, http.MethodPost, route, rig.daemon, input), http.StatusOK))
	}
	first := close()
	if first.ReleaseID != input.ReleaseID || first.ClosedAt == nil || len(first.Launches) != 2 ||
		!slices.Contains(first.Launches, report.LaunchEnd{Attempt: prior, Number: 1, BindingID: priorBinding}) ||
		!slices.Contains(first.Launches, report.LaunchEnd{Attempt: current, Number: 1, BindingID: currentBinding}) {
		t.Fatalf("the exact Close did not capture both original bindings: %+v", first)
	}
	retire(prior, true)
	retire(current, true)
	again := close()
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("Close replay rebuilt its launch census after retirement: first %+v, replay %+v", first, again)
	}
}

func TestProjectOpenRetirementReturnsTypedConflictForTheOldCensus(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	binding := rig.confirm(t, attempt, team, rig.worker(t, "session-retired-between-project-open"))
	input := report.TaskExactCloseInput{TeamRun: team, Attempt: attempt, ReleaseID: uuid.NewString(),
		ExpectedLaunches: []report.TaskExactReleaseLaunch{{Attempt: attempt, Number: 1, BindingID: binding}}}
	closed := decodeBody[report.TaskRelease](t, wantStatus(t, "close the original active launch", rig.call(t, http.MethodPost,
		"/tasks/work/release/close-exact", rig.daemon, input), http.StatusOK))
	if closed.ClosedAt == nil || len(closed.Launches) != 1 {
		t.Fatalf("expected one originally active launch: %+v", closed)
	}
	before := readDependencyWorkflow(t, rig)
	slot := taskSlotIn(t, *before.TaskWorkflow, "work")
	if slot.Attempt != attempt || slot.ReleaseID != closed.ReleaseID || slot.ClosedAt == nil {
		t.Fatalf("Open's initial read sees another grant: %+v", slot)
	}
	wantStatus(t, "retire the original launch after reading the closed grant", rig.call(t, http.MethodDelete,
		"/runs/"+attempt+"/launches/1", rig.daemon, nil), http.StatusOK)
	proof := report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: closed.Launches}
	const route = "/tasks/work/release/open"
	refused := wantStatus(t, "refuse the now larger Open census", rig.call(t, http.MethodPost, route, rig.daemon, proof), http.StatusConflict)
	answer := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, refused)
	if answer.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(answer.Error, "the end proof must name each launch that requires an end") {
		t.Fatalf("Open race returned a different typed refusal: %+v", answer)
	}
	stillHeld := taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work")
	if stillHeld.Attempt != attempt || stillHeld.ReleaseID != closed.ReleaseID ||
		stillHeld.ClosedAt == nil || !stillHeld.ClosedAt.Equal(*closed.ClosedAt) {
		t.Fatalf("the stale proof moved the closed grant: %+v", stillHeld)
	}
	proof.Ended = []report.LaunchEnd{}
	wantStatus(t, "open the same grant with the still-active subset", rig.call(t, http.MethodPost, route, rig.daemon, proof), http.StatusOK)
}

func manualOutsideTask(t *testing.T) (taskWorkflowRig, taskWorkflowRig, string, func() string) {
	t.Helper()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	taker, team := activeTaskTeam(t, source.routeTour)
	take := func() string {
		t.Helper()
		body := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the task from its backlog source",
			source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, body), http.StatusOK))
		return grant.Attempt
	}
	return source, taker, team, take
}

func TestManualTaskOpenRequiresExactEndForAnUnregisteredLaunch(t *testing.T) {
	rig, taker, team, take := manualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "prepare the original launch before a worker registers",
		rig.call(t, http.MethodPut, launch, taker.daemon, map[string]any{
			"team_run": team, "binding_id": binding, "readiness_revision": rig.launchRevision(t, attempt),
		}), http.StatusOK)
	person := tourPerson("alice")
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the prepared attempt",
		rig.call(t, http.MethodPost, "/tasks/work/release/close", person,
			map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}) {
		t.Fatalf("manual Close did not hold the prepared launch: %+v", closed)
	}
	open := map[string]any{
		"team_run": team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true,
	}
	wantStatus(t, "manual Open cannot release the still-prepared launch", rig.call(t, http.MethodPost,
		"/tasks/work/release/open", person, open), http.StatusConflict)
	held := taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work")
	if held.Attempt != attempt || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
		t.Fatalf("the refused Open changed the closed grant: %+v", held)
	}
	ended := closed.ClosedAt.Add(time.Second)
	wantStatus(t, "the executing daemon records the exact prepared launch end",
		rig.call(t, http.MethodPut, launch+"/execution", taker.daemon,
			stoppedOutsideExecution(team, binding, "", ended)), http.StatusOK)
	wantStatus(t, "the person can reopen the ended grant using the original census",
		rig.call(t, http.MethodPost, "/tasks/work/release/open", person, open), http.StatusOK)
	next := take()
	if next == attempt {
		t.Fatalf("the same team got the ended attempt %s instead of a fresh one", attempt)
	}
	worker := taker.worker(t, "session-fresh-after-manual-open")
	wantStatus(t, "confirm the fresh attempt under the executing team",
		rig.call(t, http.MethodPut, "/runs/"+next+"/launches/1", taker.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": rig.launchRevision(t, next),
		}), http.StatusOK)
	wantStatus(t, "the new worker can get its own launch", rig.call(t, http.MethodGet,
		"/runs/"+next+"/launches/1?task=work", worker, nil), http.StatusOK)
}

func TestOutsideRetirementResultDoesNotProveScopeEnd(t *testing.T) {
	for _, result := range []string{report.CheckoutMismatch, "retained_result"} {
		t.Run(result, func(t *testing.T) {
			rig, taker, team, take := manualOutsideTask(t)
			attempt := take()
			binding := uuid.NewString()
			launch := "/runs/" + attempt + "/launches/1"
			wantStatus(t, "prepare without a registered worker", rig.call(t, http.MethodPut, launch, taker.daemon,
				map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.launchRevision(t, attempt)}), http.StatusOK)
			wantStatus(t, "retire without recording scope end", rig.call(t, http.MethodDelete, launch, taker.daemon, nil), http.StatusOK)
			seedExec(t, rig.database, "restore a retirement result with no scope observation",
				`update workflow_run_launches set end_result=$3
				 where issue_key=$1 and run_id=$2::uuid and launch=1 and retired and ended_at is null`,
				rig.issue.Key, attempt, result)
			const release = "/tasks/work/release/"
			person := tourPerson("alice")
			closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "the person closes the retired grant",
				rig.call(t, http.MethodPost, release+"close", person, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK))
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []any{}}
			wantStatus(t, "result text cannot establish an exact stop",
				rig.call(t, http.MethodPost, release+"open", taker.daemon, open), http.StatusConflict)
			open["verified_team_stop"] = true
			wantStatus(t, "person attestation without the exact retired binding cannot reopen",
				rig.call(t, http.MethodPost, release+"open", person, open), http.StatusConflict)
			want := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}
			if !slices.Equal(closed.StopProofLaunches, want) {
				t.Fatalf("Close did not return the exact retired launch to verify: %+v", closed.StopProofLaunches)
			}
			open["ended"] = closed.StopProofLaunches
			wantStatus(t, "verified stop of that binding opens the grant without the daemon",
				rig.call(t, http.MethodPost, release+"open", person, open), http.StatusOK)
		})
	}
}

func TestPersonReopensExactPreparedOutsideLaunchWithoutItsDaemon(t *testing.T) {
	rig, taker, team, take := manualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepared := map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.launchRevision(t, attempt)}
	wantStatus(t, "prepare before any worker registers", rig.call(t, http.MethodPut, launch, taker.daemon, prepared), http.StatusOK)
	person := tourPerson("alice")
	for _, reader := range []struct {
		name   string
		caller tourCaller
		want   string
	}{{"executing daemon", taker.daemon, binding}, {"source daemon", rig.daemon, ""}, {"person", person, ""}} {
		show := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the prepared launch",
			rig.call(t, http.MethodGet, "/workflow", reader.caller, nil), http.StatusOK))
		shown := slices.IndexFunc(show.TaskWorkflow.Attempts, func(a workflowstore.TaskAttempt) bool { return a.ID == attempt })
		if shown < 0 || len(show.TaskWorkflow.Attempts[shown].Launches) != 1 ||
			show.TaskWorkflow.Attempts[shown].Launches[0].BindingID != reader.want {
			t.Fatalf("workflow read has incorrect launch binding scope for the %s", reader.name)
		}
	}
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "the person closes the prepared launch",
		rig.call(t, http.MethodPost, "/tasks/work/release/close", person, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || len(closed.Launches) != 1 || closed.Launches[0].Attempt != attempt {
		t.Fatalf("Close did not identify the exact launch: %+v", closed)
	}
	if !slices.Equal(closed.StopProofLaunches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}) {
		t.Fatalf("the authorized Close omitted the binding to verify: %+v", closed.StopProofLaunches)
	}
	openPath := "/tasks/work/release/open"
	ends := []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: uuid.NewString()}}
	open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": ends, "verified_team_stop": true}
	wantStatus(t, "independent stop must provide the exact binding", rig.call(t, http.MethodPost, openPath, person, open), http.StatusConflict)
	ends[0] = closed.StopProofLaunches[0]
	wantStatus(t, "a daemon cannot impersonate the person who verified the stop",
		rig.call(t, http.MethodPost, openPath, taker.daemon, open), http.StatusConflict)
	withoutAttestation := withFields(open, map[string]any{"verified_team_stop": false})
	wantStatus(t, "an exact binding alone is not stop evidence", rig.call(t, http.MethodPost, openPath, person, withoutAttestation), http.StatusConflict)
	held := taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work")
	if held.Attempt != attempt || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
		t.Fatalf("refusing inexact proof changed the stopped grant: %+v", held)
	}
	// The authorized person obtained the scope's exact identity independently.
	// The old daemon sends no execution end or other write after this point.
	wantStatus(t, "the authorized person reopens the stopped launch with exact proof",
		rig.call(t, http.MethodPost, openPath, person, open), http.StatusOK)
	snapshot := readDependencyWorkflow(t, rig)
	predecessor := slices.IndexFunc(snapshot.TaskWorkflow.Attempts, func(a workflowstore.TaskAttempt) bool { return a.ID == attempt })
	if predecessor < 0 || len(snapshot.TaskWorkflow.Attempts[predecessor].Launches) != 1 {
		t.Fatal("Open lost the prepared launch")
	}
	stopped := snapshot.TaskWorkflow.Attempts[predecessor].Launches[0]
	if stopped.EndedAt == nil || stopped.EndedAt.Before(*closed.ClosedAt) || !stopped.Retired {
		t.Fatalf("the person did not durably end and retire the exact launch: %+v", stopped)
	}
	wantStatus(t, "replay the verified release",
		rig.call(t, http.MethodPost, openPath, person, open), http.StatusOK)
	takeRequest := outsideTaskTakeBody(taker.issue.Key, team, rig.revision(t, "work"), "acme/source", "implementer")
	newGrant := func() string {
		return decodeBody[taskTakeResult](t, wantStatus(t, "take the newly open task",
			rig.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, takeRequest), http.StatusOK)).Attempt
	}
	next := newGrant()
	if next == attempt || newGrant() != next {
		t.Fatalf("release did not permit exactly one fresh grant: previous %s, next %s", attempt, next)
	}
	wantStatus(t, "late confirmation cannot restart the stopped launch",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepared), http.StatusConflict)
	snapshot = readDependencyWorkflow(t, rig)
	if got := taskSlotIn(t, *snapshot.TaskWorkflow, "work").Attempt; got != next {
		t.Fatalf("late confirmation changed the holder to %s, want %s", got, next)
	}
}

func TestRegisteredTaskLaunchCannotBePreparedAgainWithoutItsSession(t *testing.T) {
	rig, taker, team, take := manualOutsideTask(t)
	attempt := take()
	worker := taker.worker(t, "session-registered-before-stale-prepare")
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepare := map[string]any{
		"team_run": team, "binding_id": binding, "readiness_revision": rig.launchRevision(t, attempt),
	}
	prepare["session"] = worker.Token
	wantStatus(t, "confirm the registered worker of the executing team",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusOK)
	delete(prepare, "session")
	wantStatus(t, "a sessionless prepare cannot start a registered launch again",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusConflict)
	prepare["session"] = worker.Token
	wantStatus(t, "the bound worker's exact confirmation can still be retried",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusOK)
}

func TestEndedUnregisteredTaskLaunchCannotBePreparedAgain(t *testing.T) {
	rig, taker, team, take := manualOutsideTask(t)
	attempt := take()
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	prepare := map[string]any{
		"team_run": team, "binding_id": binding, "readiness_revision": rig.launchRevision(t, attempt),
	}
	wantStatus(t, "prepare the task before a worker registers",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusOK)
	ended := time.Now().UTC().Truncate(time.Microsecond)
	wantStatus(t, "the exact launch ends while the task still has custody",
		rig.call(t, http.MethodPut, launch+"/execution", taker.daemon,
			stoppedOutsideExecution(team, binding, "", ended)), http.StatusOK)
	wantStatus(t, "recorded end prevents a delayed prepare from regaining spawn authority",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusConflict)
	prepare["session"] = taker.worker(t, "session-arrived-after-exact-end").Token
	wantStatus(t, "a late registration cannot attach to an ended launch",
		rig.call(t, http.MethodPut, launch, taker.daemon, prepare), http.StatusConflict)
}

func TestTaskReleaseRequiresPersonProofAfterOrdinaryLaunchRetirement(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	rig.confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "retire the launch through ordinary process exit", rig.call(t, http.MethodDelete, path, rig.daemon, nil), http.StatusOK)
	person := tourPerson("alice")
	closed := decodeBody[struct {
		ID       string           `json:"release_id"`
		Launches []map[string]any `json:"launches"`
	}](t, wantStatus(t, "close the held task", rig.call(t, http.MethodPost, "/tasks/work/release/close", person,
		map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	if closed.ID == "" || closed.Launches == nil || len(closed.Launches) != 0 {
		t.Fatalf("expected an empty confirmed-launch census following ordinary retirement, got %+v", closed)
	}
	wantStatus(t, "ordinary retirement cannot prove the ended launch named by a legacy Open",
		rig.call(t, http.MethodPost, "/tasks/work/release/open", rig.daemon, map[string]any{
			"team_run": team, "release_id": closed.ID, "ended": []map[string]any{{"attempt": attempt, "number": 1}},
		}), http.StatusConflict)
	body := map[string]any{"team_run": team, "release_id": closed.ID, "ended": closed.Launches}
	wantStatus(t, "retirement alone says nothing about detached task processes", rig.call(t, http.MethodPost,
		"/tasks/work/release/open", person, body), http.StatusConflict)
	body["verified_team_stop"] = true
	wantStatus(t, "a person can attest the stopped team after ordinary retirement", rig.call(t, http.MethodPost,
		"/tasks/work/release/open", person, body), http.StatusOK)
}

func TestUntakenTaskStaysMutedUntilTheExactOpen(t *testing.T) {
	rig := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	before := taskSlotIn(t, rig.workflow(t), "work")
	if !before.Ready || before.Attempt != "" {
		t.Fatalf("expected the selected work ready without an attempt: %+v", before)
	}
	path := "/tasks/" + url.PathEscape(before.Key)
	closePath, openPath := path+"/release/close", path+"/release/open"
	closeBody := map[string]any{}
	worker := rig.worker(t, "session-untaken-worker")
	wantStatus(t, "an unbound worker cannot close the selected task", rig.call(t, http.MethodPost, closePath, worker, closeBody), http.StatusForbidden)
	foreign, _ := activeTaskTeam(t, rig.routeTour)
	wantStatus(t, "a different project's daemon cannot close an untaken source task",
		rig.call(t, http.MethodPost, closePath, foreign.daemon, closeBody), http.StatusForbidden)
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "the source daemon closes the untaken task",
		rig.call(t, http.MethodPost, closePath, rig.daemon, closeBody), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID == "" || len(closed.Launches) != 0 {
		t.Fatalf("untaken close = %+v, want a standing release with no launch proof", closed)
	}
	other := uuid.NewString()
	wantStatus(t, "a caller cannot choose an ID reusable across untaken closures",
		rig.call(t, http.MethodPost, closePath, rig.daemon, map[string]string{"release_id": other}), http.StatusBadRequest)
	competing := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "a repeated untaken close returns the standing receipt",
		rig.call(t, http.MethodPost, closePath, rig.daemon, closeBody), http.StatusOK))
	if competing.ReleaseID != closed.ReleaseID || competing.ClosedAt == nil || !closed.ClosedAt.Equal(*competing.ClosedAt) {
		t.Fatalf("the competing request replaced the standing close: before %+v, after %+v", closed, competing)
	}
	slot := taskSlotIn(t, rig.workflow(t), "work")
	wantStatus(t, "no team can take a closed untaken task",
		rig.call(t, http.MethodPost, path+"/take", rig.daemon,
			takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	proof := map[string]any{"release_id": other, "ended": []any{}}
	wantStatus(t, "the wrong release cannot open the task", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusConflict)
	proof["release_id"] = closed.ReleaseID
	wantStatus(t, "an unbound worker cannot open the exact release", rig.call(t, http.MethodPost, openPath, worker, proof), http.StatusForbidden)
	wantStatus(t, "a different project's daemon cannot open an untaken source task",
		rig.call(t, http.MethodPost, openPath, foreign.daemon, proof), http.StatusForbidden)
	wantStatus(t, "an untaken release does not accept a held-team stop attestation",
		rig.call(t, http.MethodPost, openPath, tourPerson("alice"), withFields(proof, map[string]any{"verified_team_stop": true})), http.StatusBadRequest)
	wantStatus(t, "the exact explicitly authorized open restores readiness", rig.call(t, http.MethodPost, openPath, rig.daemon, proof), http.StatusOK)
	if slot := taskSlotIn(t, rig.workflow(t), "work"); slot.ClosedAt != nil || !slot.Ready || slot.Attempt != "" {
		t.Fatalf("explicit open did not restore untaken readiness: %+v", slot)
	}
	rig.take(t, "work", rig.team)
	wantStatus(t, "a stale untaken close cannot close a taken task",
		rig.call(t, http.MethodPost, closePath, rig.daemon, closeBody), http.StatusConflict)
}

func TestTaskRetakeRefusesStaleActionsButKeepsLateEvidence(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	oldTake := takeTaskBody(team, uuid.NewString(), rig.revision(t, "work"))
	attempt := decodeBody[report.TaskGrant](t, wantStatus(t, "take as first team",
		rig.call(t, http.MethodPost, "/tasks/work/take", rig.daemon, oldTake), http.StatusOK)).Attempt
	worker := rig.worker(t, "session-first-worker")
	binding := rig.confirm(t, attempt, team, worker)
	closed := decodeBody[report.TaskRelease](t, wantStatus(t, "close the original task", rig.call(t, http.MethodPost,
		"/tasks/work/release/close", rig.daemon, report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK))
	open := report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}
	wantStatus(t, "release the first team's task", rig.call(t, http.MethodPost, "/tasks/work/release/open", rig.daemon, open), http.StatusOK)
	next := rig.take(t, "work", uuid.NewString())
	revision := rig.launchRevision(t, next)
	requireRefused(t, rig.call(t, http.MethodPost, "/tasks/work/take", rig.daemon, oldTake), http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireRefused(t, rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: binding, ReadinessRevision: revision,
	}), http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireRefused(t, rig.call(t, http.MethodPost, "/tasks/work/release/open", rig.daemon, open), http.StatusConflict, "RUN_REPORT_CONFLICT")
	wantStatus(t, "the old team may still record execution of its own retired launch",
		rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.daemon, report.LaunchExecution{
			TeamRun: team, BindingID: binding, ExecutionModel: new("observed-model"),
		}), http.StatusOK)
	old := decodeBody[report.Receipt](t, wantStatus(t, "retain a bound late report from the old worker",
		rig.submit(t, attempt, binding, worker, report.Facts{Summary: "Old work", Body: "{}", Commit: taskWorkflowHead}), http.StatusOK))
	if old.Status != "historical" || old.Run != attempt || rig.launchRevision(t, next) != revision {
		t.Fatalf("an old action changed the new team's custody or did not keep its own evidence: %+v", old)
	}
}

func TestTaskCustodyWakeNamesTheSlugEvenWhenAddressedByKey(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "block_id": "b-work-identity", "role": "implementer"})
	wantStatus(t, "take by its stable task key", rig.call(t, http.MethodPost, "/tasks/b-work-identity/take", rig.daemon,
		takeTaskBody(uuid.NewString(), uuid.NewString(), rig.revision(t, "work"))), http.StatusOK)
	feed := "/api/v1/issues/" + rig.issue.Key + "/events"
	events := decodeBody[[]model.Event](t, wantStatus(t, "read the task wake",
		dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, "alice"), http.StatusOK))
	for _, event := range events {
		if event.Type == "workflow.task.changed" {
			payload, ok := event.Payload.(map[string]any)
			if !ok || payload["task"] != "work" {
				t.Fatalf("the take woke readers with the path key instead of the task slug: %+v", event.Payload)
			}
			return
		}
	}
	t.Fatal("the take wrote no task wake")
}

func TestTaskLaunchDistinguishesMissingIssueFromMissingLaunch(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	worker := rig.worker(t, "session-check-launch")
	suffix := "/runs/" + uuid.NewString() + "/launches/1?task=work"
	requireRefused(t, rig.call(t, http.MethodGet, suffix, worker, nil), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	absent := rig
	absent.issue.Key = legionProjectOf(rig.issue.Key) + "-999999"
	requireRefused(t, absent.call(t, http.MethodGet, suffix, worker, nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
}

func TestTaskWorkflowWireKeepsSelectedAndSavedDependencyFieldsDistinct(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "explicit", "role": "implementer", "needs": []string{}})
	team := uuid.NewString()
	rig.take(t, "work", team)
	rig.take(t, "explicit", team)
	answer := wantStatus(t, "read the public snapshot", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)
	snapshot := decodeBody[report.IssueWorkflowSnapshot](t, answer)
	if snapshot.TaskWorkflow == nil || snapshot.Plan == nil || len(snapshot.Plan.Tasks) != 2 || len(snapshot.Attempts) != 2 ||
		snapshot.Plan.Tasks[0].ID != "work" || snapshot.Plan.Tasks[0].Needs != nil ||
		snapshot.Plan.Tasks[1].ID != "explicit" || snapshot.Plan.Tasks[1].Needs == nil || len(*snapshot.Plan.Tasks[1].Needs) != 0 {
		t.Fatalf("public workflow did not retain omitted and explicitly empty needs: %+v", snapshot)
	}
	fields := decodeBody[struct {
		Plan struct {
			Tasks []map[string]json.RawMessage `json:"tasks"`
		} `json:"plan"`
		Attempts []struct {
			Definition map[string]json.RawMessage `json:"definition"`
		} `json:"attempts"`
	}](t, answer)
	if string(fields.Plan.Tasks[0]["needs"]) != "null" || string(fields.Plan.Tasks[0]["attesters"]) != "null" {
		t.Fatalf("selected plan did not name unknown legacy lists as null: %+v", fields.Plan.Tasks[0])
	}
	for _, attempt := range fields.Attempts {
		definition := attempt.Definition
		switch string(definition["id"]) {
		case `"work"`:
			if definition["needs"] != nil || definition["attesters"] != nil {
				t.Fatalf("the saved definition added an unstated list: %+v", definition)
			}
		case `"explicit"`:
			if string(definition["needs"]) != "[]" || definition["attesters"] != nil {
				t.Fatalf("the saved definition lost its stated empty list: %+v", definition)
			}
		default:
			t.Fatalf("unexpected attempt definition: %+v", definition)
		}
	}
}

func TestTaskRenameKeepsTheOriginalGrantConfirmableByStableIdentity(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const key = "b-owned-task"
	rig.setPlan(t, map[string]any{"id": "old-name", "block_id": key, "role": "implementer"})
	team := uuid.NewString()
	attempt := decodeBody[report.TaskGrant](t, wantStatus(t, "take by its block identity", rig.call(t, http.MethodPost, "/tasks/"+key+"/take",
		rig.daemon, report.TaskTake{TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: rig.revision(t, "old-name")}), http.StatusOK)).Attempt
	wantStatus(t, "select a new slug for the same task identity", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "new-name", "block_id": key, "role": "implementer"}}}), http.StatusOK)
	worker := rig.worker(t, "session-retained-worker")
	binding := rig.confirm(t, attempt, team, worker)
	wantStatus(t, "the original attempt still accepts its exact work", rig.submit(t, attempt, binding, worker,
		report.Facts{Summary: "The original attempt completed", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
}

func TestTaskMergeRequiresIndependentPassForEveryContributor(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const (
		repo       = mergewindowtest.Repo
		joinedPull = 70
		aPull      = 71
		bPull      = 72
	)
	for _, pull := range []int{joinedPull, aPull, bPull} {
		rig.serveTaskPullIdentity(repo, pull)
	}
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	a := h.Origin.Commit(t, work, base, "Contribute a", map[string]string{"a.txt": "a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", a)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	for _, contribution := range []string{a, b} {
		h.Origin.Git(t, work, "merge-base", "--is-ancestor", contribution, head)
	}
	openPull := func(number int, branch, commit string) {
		t.Helper()
		ref := "refs/heads/" + branch
		h.Origin.Git(t, work, "push", "--quiet", "origin", commit+":"+ref)
		if observed := h.Origin.Git(t, h.Origin.Repository(), "rev-parse", ref); observed != commit {
			t.Fatalf("observed %s at %s, want %s", ref, observed, commit)
		}
		h.Open(number, rig.issue.Key, commit, branch, "main")
		verifyFixturePullRepository(t, rig.database, repo, number)
		h.Exec(`update pull_request_heads
			set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
			where repo = $1 and number = $2`, repo, number, base)
	}
	openPull(aPull, "contribution-a", a)
	openPull(bPull, "contribution-b", b)
	openPull(joinedPull, "joined", head)
	transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
	deps := rig.served.deps
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.contentsToken = token
	check := func(id, target string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "attests": []string{target}}
	}
	aAgain := check("a-again", "a")
	aAgain["needs"] = []string{"joined"}
	rig.setPlan(t, map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		aAgain, check("b-reviewed", "b"), check("joined-reviewed", "joined"), check("a-aliased", "a"), check("a-reviewed", "a"))
	team := uuid.NewString()
	run := func(task, agent, session, commit, verdict string, pullNumber int) {
		t.Helper()
		attempt := rig.take(t, task, team)
		worker := rig.worker(t, session)
		binding := uuid.NewString()
		launch := "/runs/" + attempt + "/launches/1" + durableReportBind
		input := report.Binding{
			TeamRun: team, Session: session, AgentKey: agent, BindingID: binding,
			Repository: repo, Revision: commit, PullRequest: pullNumber, ReadinessRevision: rig.launchRevision(t, attempt),
		}
		if task == "a-again" {
			misplaced := input
			misplaced.Revision, misplaced.PullRequest = head, joinedPull
			requireRefused(t, rig.call(t, http.MethodPut, launch, rig.daemon, misplaced), http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
		confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm "+task, rig.call(t, http.MethodPut, launch, rig.daemon, input), http.StatusOK))
		if place := confirmed.Placement; place == nil || place.Repository != repo || place.Revision != commit || place.PullRequest != pullNumber ||
			confirmed.ReportWriteRoute != report.DurableWriteRoute || confirmed.ReviewBase != base {
			t.Fatalf("confirm %s at %s#%d head %s base %s: %+v, placement=%+v", task, repo, pullNumber, commit, base, confirmed, place)
		}
		body := "{}"
		if task == "joined" {
			body = ""
		}
		wantStatus(t, "report "+task, rig.submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished " + task, Commit: commit, Verdict: verdict, Body: body}), http.StatusOK)
	}
	run("a", "owner", "session-a", a, "", aPull)
	run("b", "author-b", "session-b", b, "", bPull)
	run("joined", "author-j", "session-j", head, "pass", joinedPull)
	run("a-again", "owner", "session-a-reconnected", a, "pass", aPull)
	run("b-reviewed", "reviewer-b", "session-review-b", b, "pass", bPull)
	run("joined-reviewed", "reviewer-j", "session-review-j", head, "pass", joinedPull)
	gate := NewGateReader(deps, h.Evaluator.Worker)
	failing, err := gate.ResultsAt(t.Context(), rig.issue.Key, head, repo, base, joinedPull)
	if err != nil || !failing.Read || !slices.Equal(failing.Failing, []string{"task_check:a-aliased", "task_check:a-reviewed", "independent_pass:a"}) {
		t.Fatalf("merge before an independent pass of A: %+v, err=%v", failing, err)
	}
	run("a-aliased", "architect", "session-a-new-runtime", a, "pass", aPull)
	aliased, err := gate.ResultsAt(t.Context(), rig.issue.Key, head, repo, base, joinedPull)
	if err != nil || !aliased.Read || !slices.Equal(aliased.Failing, []string{"task_check:a-reviewed", "independent_pass:a"}) {
		t.Fatalf("the same architect under both historical keys made its own contribution independent: %+v, err=%v", aliased, err)
	}
	run("a-reviewed", "reviewer-a", "session-review-a", a, "pass", aPull)
	passing, err := gate.ResultsAt(t.Context(), rig.issue.Key, head, repo, base, joinedPull)
	if err != nil || !passing.Read || passing.EvidenceHead != head || len(passing.Failing) != 0 {
		t.Fatalf("merge with an independent pass for each contribution: %+v, err=%v", passing, err)
	}
}

func TestTaskConfirmationRefusesReadinessLostAfterTake(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}},
		map[string]any{"id": "rejection", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := rig.confirm(t, work, team, worker)
	wantStatus(t, "a producer makes the review ready", rig.submit(t, work, binding, worker,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	review := rig.take(t, "review", team)
	rejection := rig.take(t, "rejection", team)
	rejector := rig.worker(t, "session-reject-retained-work")
	rejectionBinding := uuid.NewString()
	rejectionLaunch := "/runs/" + rejection + "/launches/1" + durableReportBind
	rejectionProof := map[string]any{"team_run": team, "session": rejector.Token, "binding_id": rejectionBinding,
		"readiness_revision": rig.launchRevision(t, rejection)}
	type release struct {
		ID string `json:"release_id"`
	}
	closed := decodeBody[release](t, wantStatus(t, "close the producer without releasing the review's custody", rig.call(t, http.MethodPost,
		"/tasks/work/release/close", rig.daemon, map[string]string{"team_run": team, "attempt": work}), http.StatusOK))
	rig.requireLaunchReady(t, review, true)
	wantStatus(t, "release the selected producer after proving its exact launch ended", rig.call(t, http.MethodPost,
		"/tasks/work/release/open", rig.daemon, map[string]any{
			"team_run": team, "release_id": closed.ID, "ended": []map[string]any{{"attempt": work, "number": 1, "binding_id": binding}},
		}), http.StatusOK)
	rig.requireLaunchReady(t, review, true)
	revision := rig.launchRevision(t, review)
	wantStatus(t, "a confirmation saved before the producer release is stale",
		rig.call(t, http.MethodPut, rejectionLaunch, rig.daemon, rejectionProof), http.StatusConflict)
	rejectionProof["readiness_revision"] = rig.launchRevision(t, rejection)
	wantStatus(t, "the current confirmation can check the retained producer result",
		rig.call(t, http.MethodPut, rejectionLaunch, rig.daemon, rejectionProof), http.StatusOK)
	rejected := decodeBody[report.Receipt](t, wantStatus(t, "reject the original unmerged result after its custody was released",
		rig.submit(t, rejection, rejectionBinding, rejector,
			report.Facts{Summary: "Rework the original result", Commit: taskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK))
	if rejected.Status != report.Accepted || rejected.Verdict != "fail" || !rejected.ForLaunch(rig.issue.Key, rejection, 1, rejector.Token) {
		t.Fatalf("expected the verified rejection on its exact launch, got %+v", rejected)
	}
	rig.requireLaunchReady(t, review, false)
	newRevision := rig.launchRevision(t, review)
	if newRevision <= revision {
		t.Fatalf("review readiness revision = %d, want greater than %d", newRevision, revision)
	}
	for _, revision := range []int64{revision, newRevision} {
		wantStatus(t, "refuse launch after the original producer's evidence was rejected", rig.call(t, http.MethodPut,
			"/runs/"+review+"/launches/1", rig.daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": revision,
			}), http.StatusConflict)
	}
}

func TestTaskTakeOnAnotherIssueCommitsWhileOneIssueWaits(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	project := legionProjectOf(rig.issue.Key)
	other := decodeBody[model.Issue](t, wantStatus(t, "create the second issue in the same project",
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Another task workflow", "force": true}, "alice"), http.StatusCreated))
	b := taskWorkflowRig{routeTour: rig.routeTour, daemon: rig.daemon, issue: tourIssue{Key: other.Key}}
	for _, row := range []taskWorkflowRig{rig, b} {
		row.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	}
	team := uuid.NewString()
	aRevision, bRevision := rig.revision(t, "work"), b.revision(t, "work")
	aRequest := rig.requestFor(t, http.MethodPost, "/tasks/work/take", rig.daemon, takeTaskBody(team, uuid.NewString(), aRevision))
	aSecond := rig.requestFor(t, http.MethodPost, "/tasks/work/take", rig.daemon, takeTaskBody(team, uuid.NewString(), aRevision))
	bRequest := b.requestFor(t, http.MethodPost, "/tasks/work/take", b.daemon, takeTaskBody(team, uuid.NewString(), bRevision))
	held, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(t.Context())
	var pid int
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from workflow_task_slots where issue_key = $1 for update`,
		rig.issue.Key).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := lockProjectIssueDependencies(t.Context(), held, project); err != nil {
		t.Fatal(err)
	}
	waiters := func(backend int) int {
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))
		`, backend).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	aAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { aAnswer <- rig.serve(aRequest) }()
	aPID := testwait.UntilBeforeAnswer(t, "the first take to hold the issue lock and wait for its own task row", "the first take", aAnswer, func() (int, bool) {
		var writer int
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(min(pid), 0)
			from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, pid).Scan(&writer); err != nil {
			t.Fatal(err)
		}
		return writer, writer != 0
	})
	aSecondAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { aSecondAnswer <- rig.serve(aSecond) }()
	testwait.UntilBeforeAnswer(t, "the second take to wait behind the first issue writer", "the second take", aSecondAnswer, func() (int, bool) {
		waiting := waiters(aPID)
		return waiting, waiting > 0
	})
	bAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { bAnswer <- b.serve(bRequest) }()
	select {
	case response := <-bAnswer:
		wantStatus(t, "the second issue's take while the first is locked", response, http.StatusOK)
	case <-time.After(3 * time.Second):
		t.Fatal("the second issue could not take while the first issue and project dependency lock were held")
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the first take commits after its issue can proceed", testwait.Receive(t, "first take", aAnswer), http.StatusOK)
	wantStatus(t, "the second take of the first issue sees that commit", testwait.Receive(t, "second take", aSecondAnswer), http.StatusConflict)
	if b.snapshot(t).Tasks[0].TeamRun != team || rig.snapshot(t).Tasks[0].TeamRun != team {
		t.Fatal("the successful independent takes are not visible in both issue snapshots")
	}
}

func TestTaskLaunchPinsDefaultBranchHead(t *testing.T) {
	for _, workspace := range []string{"worktree", "pod"} {
		t.Run(workspace, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			repo := rig.architectureRepo(t)
			rig.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
			})
			owner := store.IssueOwner(rig.issue.Key)
			held, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), held, owner); err != nil {
				t.Fatal(err)
			}
			if got, err := store.TryLockOwners(t.Context(), rig.database.Pool, owner); err != nil || len(got) != 0 {
				t.Fatalf("checkout lock probe with issue locked = %v, %v, want a refused lock", got, err)
			}
			if err := held.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var headReads atomic.Int32
			setHead := func(head string) {
				rig.github.answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, r *http.Request) {
					if got, err := store.TryLockOwners(r.Context(), rig.database.Pool, owner); err != nil || !slices.Equal(got, []store.Owner{owner}) {
						t.Errorf("checkout lock probe inside GitHub read = %v, %v, want the issue lock available", got, err)
						http.Error(w, "issue already locked", http.StatusInternalServerError)
						return
					}
					headReads.Add(1)
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, head)
				})
			}
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			const task = "work"
			rig.setPlan(t, map[string]any{"id": task, "role": "implementer", "workspace": workspace})
			setHead(taskWorkflowHead)
			before := headReads.Load()
			team := uuid.NewString()
			attempt := rig.take(t, task, team)
			revision := rig.launchRevision(t, attempt)
			path := "/runs/" + attempt + "/launches/1"
			body := report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: revision}
			want := report.Placement{Workspace: workspace, PlaceKey: rig.issue.Key + "/default/" + task, Repository: repo, Revision: taskWorkflowHead}
			requirePlacement := func(answer *httptest.ResponseRecorder) {
				t.Helper()
				confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the task checkout", answer, http.StatusOK))
				if confirmation.Placement == nil || *confirmation.Placement != want {
					t.Fatalf("placement = %+v, want %+v", confirmation.Placement, want)
				}
			}
			requirePlacement(rig.call(t, http.MethodPut, path, rig.daemon, body))
			const next = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			setHead(next)
			requirePlacement(rig.call(t, http.MethodPut, path, rig.daemon, body))
			if reads := headReads.Load() - before; reads != 1 {
				t.Fatalf("read the moving default head %d times, want exactly one read", reads)
			}
			retire := rig.requestFor(t, http.MethodDelete, path+"?result=checkout_mismatch", rig.daemon, nil)
			retire.Header.Set("X-Dispatch-Task-Binding", body.BindingID)
			wantStatus(t, "end the exact checkout that failed", rig.serve(retire), http.StatusOK)
			body.BindingID = uuid.NewString()
			body.ReadinessRevision = rig.launchRevision(t, attempt)
			want.Revision = next
			requirePlacement(rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/2", rig.daemon, body))
			if reads := headReads.Load() - before; reads != 2 {
				t.Fatalf("read the default head %d times across two launch numbers, want 2", reads)
			}
			for _, record := range rig.snapshot(t).Attempts {
				if record.ID == attempt {
					if len(record.Launches) != 2 || record.Launches[0].ReadinessRevision != revision ||
						record.Launches[1].ReadinessRevision != body.ReadinessRevision {
						t.Fatalf("recorded launches = %+v, want the readiness revision %d compared at confirmation", record.Launches, revision)
					}
					return
				}
			}
			t.Fatalf("no recorded launch for attempt %s", attempt)
		})
	}
}

func TestTaskLaunchRecordsTheResolvedRoleTypeOnce(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	repo := rig.architectureRepo(t)
	rig.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
	})
	rig.github.answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, taskWorkflowHead)
	})
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	const task = "check"
	rig.setPlan(t, map[string]any{"id": task, "role": "checker", "workspace": "worktree"})
	team := uuid.NewString()
	attempt := rig.take(t, task, team)
	path := "/runs/" + attempt + "/launches/1"
	binding := uuid.NewString()
	body := map[string]any{"binding_id": binding, "team_run": team, "readiness_revision": rig.launchRevision(t, attempt)}
	requireType := func(want string) {
		t.Helper()
		for _, recorded := range rig.snapshot(t).Attempts {
			if recorded.ID == attempt {
				if recorded.RoleType != want || recorded.Definition.Type != "" {
					t.Fatalf("attempt %s has role type %q and declared type %q, want observation %q only", attempt, recorded.RoleType, recorded.Definition.Type, want)
				}
				return
			}
		}
		t.Fatalf("no recorded attempt %s", attempt)
	}
	requireType("")
	wantStatus(t, "confirm placement with an older client's request", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK)
	requireType("")

	body["role_type"], body["binding_id"] = "testing", uuid.NewString()
	wantStatus(t, "refuse another binding", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
	requireType("")
	body["binding_id"] = binding
	wantStatus(t, "record the type on the exact binding", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK)
	requireType("testing")
	wantStatus(t, "replay the same type", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK)

	delete(body, "role_type")
	wantStatus(t, "replay with an older client's request", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK)
	requireType("testing")
	body["role_type"] = "implementation"
	wantStatus(t, "refuse a different type on the same binding", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
	requireType("testing")

	retire := rig.requestFor(t, http.MethodDelete, path+"?result=checkout_mismatch", rig.daemon, nil)
	retire.Header.Set("X-Dispatch-Task-Binding", binding)
	wantStatus(t, "retire only the original launch", rig.serve(retire), http.StatusOK)
	body["binding_id"] = uuid.NewString()
	body["readiness_revision"] = rig.launchRevision(t, attempt)
	retry := "/runs/" + attempt + "/launches/2"
	wantStatus(t, "record a different repository role type on the new launch", rig.call(t, http.MethodPut, retry, rig.daemon, body), http.StatusOK)
	requireType("implementation")
	for _, recorded := range rig.snapshot(t).Attempts {
		if recorded.ID == attempt {
			if len(recorded.Launches) != 2 || recorded.Launches[0].Number != 1 || recorded.Launches[0].RoleType != "testing" ||
				recorded.Launches[1].Number != 2 || recorded.Launches[1].RoleType != "implementation" {
				t.Fatalf("attempt %s lost the type of one of its launches: %+v", attempt, recorded.Launches)
			}
			return
		}
	}
	t.Fatalf("no recorded attempt %s after retry", attempt)
}

func TestTaskLaunchRejectsStaleOrAbsentAssignedPull(t *testing.T) {
	const (
		repo = "acme/widgets"
		pull = 70
		next = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	for _, kind := range []string{"assigned", "opening"} {
		t.Run(kind, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			if kind == "assigned" {
				rig.serveRepositoryRead(repo)
			}
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			writeAssignedHead := func(head string) {
				t.Helper()
				now := time.Now().UTC()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: head, HeadRef: "work/check", BaseRef: "main",
					State: "open", IssueKey: &rig.issue.Key, AttributionComplete: true, AttributionSource: "title",
					VerifiedHeadRepository: repo, EventAt: &now, CheckedAt: &now,
				})); err != nil {
					t.Fatal(err)
				}
			}
			task := map[string]any{"id": "review", "role": "reviewer"}
			if kind == "assigned" {
				task["repository"], task["pull_request"] = repo, pull
				writeAssignedHead(taskWorkflowHead)
			} else {
				created := keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": legionProjectOf(rig.issue.Key), "title": "Review the opening pull request",
					"external": "https://github.com/acme/widgets/pull/70", "force": true,
				}, "alice", "open-task-launch-check")
				rig.issue.Key = decodeBody[model.Issue](t, wantStatus(t, "create from the opening pull request", created, http.StatusCreated)).Key
			}
			rig.setPlan(t, task)
			if kind == "assigned" {
				seedExec(t, rig.database, "remove only the selected pull's stored checkout evidence",
					`delete from pull_request_heads where repo = $1 and number = $2`, repo, pull)
			}
			team := uuid.NewString()
			attempt := rig.take(t, "review", team)
			path := "/runs/" + attempt + "/launches/1"
			body := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Repository: repo,
				PullRequest: pull, Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, attempt)}
			writeHead(t, rig.database, repo, pull+1, taskWorkflowHead, "open", rig.issue.Key)
			writeHead(t, rig.database, "acme/unrelated", pull, taskWorkflowHead, "open", rig.issue.Key)
			wantStatus(t, "refuse checkout without the exact assigned pull row", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
			writeAssignedHead(taskWorkflowHead)
			body.ReadinessRevision = rig.launchRevision(t, attempt)
			confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the exact current pull", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK))
			if got := confirmation.Placement; got == nil || got.Repository != repo || got.PullRequest != pull || got.Revision != taskWorkflowHead {
				t.Fatalf("confirmation = %+v, want %s#%d at %s", got, repo, pull, taskWorkflowHead)
			}
			writeAssignedHead(next)
			body.ReadinessRevision = rig.launchRevision(t, attempt)
			wantStatus(t, "refuse replay of the placed launch after its assigned pull moves", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
			writeAssignedHead(taskWorkflowHead)
			body.Session = rig.worker(t, "session-task-review").Token
			body.ReadinessRevision = rig.launchRevision(t, attempt)
			wantStatus(t, "attach the worker while the placed head is current", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK)
			writeAssignedHead(next)
			body.ReadinessRevision = rig.launchRevision(t, attempt)
			repeated := decodeBody[report.Confirmation](t, wantStatus(t, "replay the active worker's exact binding",
				rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK))
			if repeated.Placement == nil || *repeated.Placement != *confirmation.Placement {
				t.Fatalf("active replay returned %+v, want its original placement %+v", repeated.Placement, confirmation.Placement)
			}
			body.Revision = next
			wantStatus(t, "refuse to rewrite the active worker's checkout", rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
		})
	}
}

func TestTaskLaunchRetirementRecordsCheckoutMismatch(t *testing.T) {
	const mismatch = "checkout_mismatch"
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "mismatch", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "plain", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "reported", "role": "implementer", "workspace": "worktree"},
		map[string]any{"id": "shared", "role": "implementer", "workspace": "issue"})
	team := uuid.NewString()
	confirm := func(task, session string) (string, string, string) {
		t.Helper()
		attempt := rig.take(t, task, team)
		path := "/runs/" + attempt + "/launches/1"
		binding := uuid.NewString()
		body := report.Binding{BindingID: binding, TeamRun: team, Session: session, Repository: "acme/widgets",
			Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, attempt)}
		wantStatus(t, "confirm "+task, rig.call(t, http.MethodPut, path+durableReportBind, rig.daemon, body), http.StatusOK)
		return attempt, path, binding
	}
	retire := func(path, binding string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.requestFor(t, http.MethodDelete, path+"?result="+mismatch, rig.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return rig.serve(request)
	}
	mismatchAttempt, path, binding := confirm("mismatch", "")
	for _, option := range []string{"cancel=true", "downgrade=true"} {
		request := rig.requestFor(t, http.MethodDelete, path+"?result="+mismatch+"&"+option, rig.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		wantStatus(t, "refuse checkout mismatch combined with "+option, rig.serve(request), http.StatusBadRequest)
	}
	wantStatus(t, "another binding cannot end the launch", retire(path, uuid.NewString()), http.StatusConflict)
	wantStatus(t, "the binding cannot end a different launch number", retire("/runs/"+mismatchAttempt+"/launches/2", binding), http.StatusNotFound)
	type retired struct {
		Result  string          `json:"result"`
		Receipt *report.Receipt `json:"receipt"`
	}
	for _, name := range []string{"record checkout mismatch", "replay checkout mismatch"} {
		got := decodeBody[retired](t, wantStatus(t, name, retire(path, binding), http.StatusOK))
		if got.Result != mismatch || got.Receipt != nil {
			t.Fatalf("%s returned %+v, want the stored checkout mismatch alone", name, got)
		}
	}
	wantStatus(t, "another binding cannot claim this exact retirement", retire(path, uuid.NewString()), http.StatusConflict)
	_, sharedPath, sharedBinding := confirm("shared", "")
	shared := decodeBody[retired](t, wantStatus(t, "record the missing requested revision in an issue workspace",
		retire(sharedPath, sharedBinding), http.StatusOK))
	if shared.Result != mismatch || shared.Receipt != nil {
		t.Fatalf("shared-workspace retirement = %+v, want the stored checkout mismatch", shared)
	}
	type launchEnd struct {
		Attempt string `json:"attempt"`
		Number  int64  `json:"number"`
		Result  string `json:"result"`
	}
	type release struct {
		ID       string      `json:"release_id"`
		Launches []launchEnd `json:"launches"`
	}
	closed := decodeBody[release](t, wantStatus(t, "close the task", rig.call(t, http.MethodPost, "/tasks/mismatch/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": mismatchAttempt}), http.StatusOK))
	if len(closed.Launches) != 0 {
		t.Fatalf("release requires proof for already ended launch %+v", closed.Launches)
	}
	opened := decodeBody[release](t, wantStatus(t, "open without an active launch to prove ended", rig.call(t, http.MethodPost,
		"/tasks/mismatch/release/open", rig.daemon, map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}), http.StatusOK))
	if want := []launchEnd{{Attempt: mismatchAttempt, Number: 1, Result: mismatch}}; !slices.Equal(opened.Launches, want) {
		t.Errorf("release result = %+v, want the recorded end %+v", opened.Launches, want)
	}
	_, plainPath, plainBinding := confirm("plain", "")
	wantStatus(t, "retire with the old form", rig.call(t, http.MethodDelete, plainPath, rig.daemon, nil), http.StatusOK)
	wantStatus(t, "refuse changing an earlier retirement into a checkout mismatch", retire(plainPath, plainBinding), http.StatusConflict)
	worker := rig.worker(t, "session-task-reported")
	reportedAttempt, reportedPath, reportedBinding := confirm("reported", worker.Token)
	facts := report.Facts{Summary: "Completed the exact checkout", Commit: taskWorkflowHead, Body: "{}"}
	first := decodeBody[report.Receipt](t, wantStatus(t, "accept the task's report", rig.submit(t, reportedAttempt, reportedBinding, worker, facts), http.StatusOK))
	got := decodeBody[retired](t, wantStatus(t, "retain the standing receipt", retire(reportedPath, reportedBinding), http.StatusOK))
	if got.Result != "" || got.Receipt == nil || got.Receipt.ID != first.ID {
		t.Fatalf("retire a reported launch = %+v, want the original receipt %s", got, first.ID)
	}
}

func TestBuiltInJoinerAcceptsItsBoundImplementationReport(t *testing.T) {
	const resultHead = "abcdef0123456789abcdef0123456789abcdef01"
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "join", "role": "joiner", "workspace": "worktree"},
		map[string]any{"id": "observe", "role": "observer"})
	team := uuid.NewString()
	worker := rig.worker(t, "session-bound-joiner")
	attempt := rig.take(t, "join", team)
	binding := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Session: worker.Token,
		Repository: "acme/widgets", Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, attempt)}
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the joiner's exact checkout", rig.call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, binding), http.StatusOK))
	if got := confirmed.Placement; got == nil || got.Workspace != "worktree" || got.Repository != "acme/widgets" || got.Revision != taskWorkflowHead {
		t.Fatalf("joiner checkout = %+v, want acme/widgets at %s in its worktree", got, taskWorkflowHead)
	}
	facts := report.Facts{Summary: "Joined the inputs", Commit: resultHead,
		Body: fmt.Sprintf(`{"head":%q,"summary":"Joined the inputs"}`, resultHead)}
	observer := rig.worker(t, "session-bound-observer")
	other := rig.take(t, "observe", team)
	otherBinding := rig.confirm(t, other, team, observer)
	wantStatus(t, "refuse implementation JSON from a role with no handoff phase",
		rig.submit(t, other, otherBinding, observer, facts), http.StatusBadRequest)
	wantStatus(t, "refuse the same JSON with a different launch binding",
		rig.submit(t, attempt, uuid.NewString(), worker, facts), http.StatusConflict)

	received := decodeBody[report.Receipt](t, wantStatus(t, "accept implementing JSON from the exact bound joiner",
		rig.submit(t, attempt, binding.BindingID, worker, facts), http.StatusOK))
	if !received.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) || received.Status != report.Accepted ||
		received.Commit != resultHead || received.Body != facts.Body || received.HandoffID == "" {
		t.Fatalf("receipt = %+v, want the accepted joiner report, its result head, and its implementation handoff", received)
	}
	path := "/api/v1/issues/" + rig.issue.Key + "/handoffs/implement/latest"
	handoff := decodeBody[model.Handoff](t, wantStatus(t, "read the joined result as an implementation handoff",
		dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	if handoff.ID != received.HandoffID || handoff.Body != facts.Body {
		t.Fatalf("implementation handoff = %+v, want receipt handoff %s with the original body", handoff, received.HandoffID)
	}
}

func TestTaskConfirmationDoesNotReopenASealedLaunch(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	launch := "/runs/" + attempt + "/launches/1"
	retired := decodeBody[report.Retirement](t, wantStatus(t, "seal the missing exact attempt launch",
		rig.call(t, http.MethodDelete, launch+"?downgrade=true", rig.daemon, nil), http.StatusOK))
	if !retired.Retired {
		t.Fatalf("the downgrade did not confirm the seal: %+v", retired)
	}
	wantStatus(t, "refuse a delayed task confirmation for the sealed launch", rig.call(t, http.MethodPut,
		launch, rig.daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": rig.launchRevision(t, attempt)}), http.StatusConflict)
	wantStatus(t, "refuse a skipped launch number without a seal", rig.call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/3", rig.daemon, map[string]any{"team_run": team, "session": worker.Token,
			"binding_id": uuid.NewString(), "readiness_revision": rig.launchRevision(t, attempt)}), http.StatusConflict)
	next := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.launchRevision(t, attempt)}
	wantStatus(t, "confirm launch two after the first was sealed on this same attempt", rig.call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/2", rig.daemon, next), http.StatusOK)
	wantStatus(t, "replay launch two of the same task attempt", rig.call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/2", rig.daemon, next), http.StatusOK)
	var launches []int64
	for _, row := range rig.snapshot(t).Attempts {
		if row.ID == attempt {
			for _, launch := range row.Launches {
				launches = append(launches, launch.Number)
			}
		}
	}
	if !slices.Equal(launches, []int64{2}) {
		t.Fatalf("the same attempt must retain only its confirmed second launch: %v", launches)
	}
	otherTeam := uuid.NewString()
	other := rig.take(t, "other", otherTeam)
	rig.confirm(t, other, otherTeam, worker)
}

func TestWorkflowRecordsExecutionFactsForTheExactTaskLaunch(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const planned = "configured-model"
	const executed = "anthropic/claude-opus-5-5"
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "model": planned},
		map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-execution-facts")
	binding := rig.confirm(t, attempt, team, worker)
	otherTeam := uuid.NewString()
	other := rig.take(t, "other", otherTeam)
	rig.confirm(t, other, otherTeam, rig.worker(t, "session-execution-other"))
	path := "/runs/" + attempt + "/launches/1/execution"
	write := func(payload map[string]any, want int) {
		t.Helper()
		wantStatus(t, "record execution facts for the exact launch", rig.call(t, http.MethodPut, path, rig.daemon, payload), want)
	}
	ended := time.Date(2026, 12, 1, 11, 13, 14, 0, time.UTC)
	original := rig.snapshot(t)
	first := map[string]any{"team_run": team, "binding_id": binding, "execution_model": executed}
	wantStatus(t, "a proven worker cannot add execution observations", rig.call(t, http.MethodPut, path, worker, first), http.StatusForbidden)
	write(map[string]any{"team_run": team, "binding_id": binding}, http.StatusBadRequest)
	write(map[string]any{"team_run": otherTeam, "binding_id": binding, "execution_model": executed}, http.StatusConflict)
	write(first, http.StatusOK)
	modelRevision := rig.snapshot(t).Revision
	if modelRevision <= original.Revision {
		t.Fatalf("the execution observation did not advance the issue snapshot revision: %d to %d", original.Revision, modelRevision)
	}
	write(first, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "execution_model": "different-model"}, http.StatusConflict)
	write(map[string]any{"team_run": team, "binding_id": uuid.NewString(), "ended_at": ended}, http.StatusConflict)
	if got := rig.snapshot(t).Revision; got != modelRevision {
		t.Fatalf("replay or refusal advanced the revision: %d to %d", modelRevision, got)
	}
	wantStatus(t, "retire the exact task launch without clearing its observation", rig.call(t,
		http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", rig.daemon, nil), http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended}, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended.In(time.FixedZone("UTC+1", 3600))}, http.StatusOK)
	write(map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended.Add(time.Second)}, http.StatusConflict)
	response := wantStatus(t, "read immutable launch facts from the workflow snapshot", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)
	payload := decodeBody[struct {
		Attempts []struct {
			ID       string                       `json:"id"`
			Launches []map[string]json.RawMessage `json:"launches"`
		} `json:"attempts"`
	}](t, response)
	seen := 0
	for _, row := range payload.Attempts {
		if len(row.Launches) != 1 {
			t.Fatalf("expected one launch in attempt %s: %+v", row.ID, row.Launches)
		}
		got := row.Launches[0]
		switch row.ID {
		case attempt:
			if string(got["execution_model"]) != fmt.Sprintf("%q", executed) || string(got["ended_at"]) != fmt.Sprintf("%q", ended.Format(time.RFC3339)) {
				t.Errorf("the exact launch lost its resolved model or end time: %+v", got)
			}
			seen++
		case other:
			if string(got["execution_model"]) != "null" || string(got["ended_at"]) != "null" {
				t.Errorf("the unrelated unobserved launch must explicitly lack both facts: %+v", got)
			}
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("workflow snapshot lost an exact attempt: %s", response.Body)
	}
}

func TestTaskRetroReportRetainsItsSignedRating(t *testing.T) {
	for _, historical := range []bool{false, true} {
		name := "current launch"
		if historical {
			name = "closed launch"
		}
		t.Run(name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			rig.setPlan(t, map[string]any{"id": "retro", "role": "retro"})
			team := uuid.NewString()
			attempt := rig.take(t, "retro", team)
			worker := rig.worker(t, "session-task-retro-rating")
			binding := rig.confirm(t, attempt, team, worker)
			if historical {
				wantStatus(t, "close the exact task before its report arrives", rig.call(t, http.MethodPost,
					"/tasks/retro/release/close", rig.daemon, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
			}
			input := map[string]any{"launch": 1, "binding_id": binding, "summary": "Rated the plan",
				"rating": 4, "rating_reason": "The documented scope fit the work."}
			type ratedReceipt struct {
				ID     string  `json:"id"`
				Status string  `json:"status"`
				Rating *int    `json:"rating"`
				Reason *string `json:"rating_reason"`
			}
			check := func(response *httptest.ResponseRecorder, id string) string {
				t.Helper()
				got := decodeBody[ratedReceipt](t, wantStatus(t, "retain the signed rating on the exact receipt", response, http.StatusOK))
				state := "accepted"
				if historical {
					state = "historical"
				}
				if got.Status != state || got.ID == "" || id != "" && got.ID != id || got.Rating == nil || *got.Rating != 4 ||
					got.Reason == nil || *got.Reason != input["rating_reason"] {
					t.Fatalf("wrong signed rating facts on receipt: %+v", got)
				}
				return got.ID
			}
			key := uuid.NewString()
			id := check(rig.serve(rig.reportRequest(t, attempt, worker, input, key)), "")
			check(rig.serve(rig.reportRequest(t, attempt, worker, input, key)), id)
			check(rig.call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+id, worker, nil), id)
			wantStatus(t, "refuse a retry with a different rating reason under a fresh key",
				rig.serve(rig.reportRequest(t, attempt, worker, withFields(input, map[string]any{"rating_reason": "A different reason"}), uuid.NewString())), http.StatusConflict)
			if !historical {
				response := wantStatus(t, "read the standing signed report through the snapshot", rig.call(t,
					http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)
				workflow := decodeBody[struct {
					Attempts []struct {
						ID     string        `json:"id"`
						Report *ratedReceipt `json:"report"`
					} `json:"attempts"`
				}](t, response)
				if len(workflow.Attempts) != 1 || workflow.Attempts[0].ID != attempt || workflow.Attempts[0].Report == nil ||
					workflow.Attempts[0].Report.Rating == nil || *workflow.Attempts[0].Report.Rating != 4 ||
					workflow.Attempts[0].Report.Reason == nil || *workflow.Attempts[0].Report.Reason != input["rating_reason"] {
					t.Fatalf("the workflow omitted its stored retro rating: %s", response.Body)
				}
			}
		})
	}
}
