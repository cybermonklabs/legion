//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskCutoverImportKeepsExactlyOneMergeOfADoneTask(t *testing.T) {
	t.Parallel()
	const generation = 2
	const merger, retro = "generated/merger/2/default/work", "generated/retro/2/default/work"
	importDoneWork := func(t *testing.T, delivered bool) (testserver.TaskSettlementFixture, string) {
		t.Helper()
		rig := testserver.NewTaskWorkflowRig(t)
		rig.HoldSettlementRepository(t)
		f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
		issue := f.Issue.Key
		apitest.SeedExec(t, f.Database, "the protected default branch of "+apitest.SettlementRepo,
			`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
		if delivered {
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, issue, "main", strings.Repeat("c", 40))
		} else {
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", issue)
		}
		apitest.SeedExec(t, f.Database, "attribute the pull to the issue", `update pull_request_heads set attribution_complete = true
			where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, issue)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
		attempt := func(task, agent string, inputs []map[string]any) map[string]any {
			id, worker := uuid.NewString(), f.Worker(t, "session-imported-"+agent)
			placement := map[string]any{"workspace": "issue", "place_key": "legion/" + issue,
				"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull}
			if delivered {
				placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			}
			return map[string]any{
				"id": id, "task": task, "team_run": f.Team, "current": true, "decision": "pass", "inputs": inputs,
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(),
					"agent_key": "legion-" + agent, "placement": placement}},
				"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1, "session": worker.Token,
					"status": "applied", "verdict": "pass", "commit": apitest.TaskWorkflowHead,
					"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}},
			}
		}
		work := attempt("work", "implementer", nil)
		test := attempt("test", "tester", []map[string]any{{"attempt": work["id"], "attests": true}})
		importID, planID := uuid.NewString(), uuid.NewString()
		apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
			"import_id": importID, "team_run": f.Team,
			"plan": map[string]any{"id": planID, "source": "default", "generation": generation, "tasks": []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "test", "role": "tester", "attests": []string{"work"}, "merges": false},
			}},
			"attempts": []map[string]any{work, test},
		}), importID, planID, 1)
		return f, work["id"].(string)
	}
	refuseTake := func(t *testing.T, f testserver.TaskSettlementFixture, what, team string, revision int64) {
		t.Helper()
		apitest.WantStatus(t, what, f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(merger)+"/take", f.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), revision)), http.StatusConflict)
	}
	mergerAttempts := func(t *testing.T, f testserver.TaskSettlementFixture) int64 {
		t.Helper()
		return apitest.CountRows(t, f.Database, `select count(*) from workflow_task_attempts
			where issue_key = $1 and task_key = $2`, f.Issue.Key, merger)
	}
	slotOf := func(view workflowstore.TaskWorkflow, key string) *workflowstore.TaskSlot {
		for i := range view.Tasks {
			if view.Tasks[i].Key == key {
				return &view.Tasks[i]
			}
		}
		return nil
	}

	t.Run("pending", func(t *testing.T) {
		t.Parallel()
		f, _ := importDoneWork(t, false)
		view := f.Workflow(t)
		slot := slotOf(view, merger)
		if slot == nil || !slot.Ready {
			t.Fatalf("the imported done task's merger %s is not ready: slots %+v, attempts %+v", merger, view.Tasks, view.Attempts)
		}
		attempt := testserver.TakeGeneratedRolesTask(t, f, *slot)
		held := slotOf(f.Workflow(t), merger)
		if held == nil || held.Attempt != attempt {
			t.Fatalf("the merger slot does not hold the taken attempt %s: %+v", attempt, held)
		}
		for _, team := range []string{f.Team, uuid.NewString()} {
			refuseTake(t, f, "a second take of the imported merge by team "+team, team, held.ReadinessRevision)
		}
		if count := mergerAttempts(t, f); count != 1 {
			t.Fatalf("the imported merge has %d merger attempts, want exactly one", count)
		}
	})

	t.Run("delivered", func(t *testing.T) {
		t.Parallel()
		f, work := importDoneWork(t, true)
		view := f.Workflow(t)
		if got := apitest.TaskAttemptIn(t, view, work); !got.Delivered {
			t.Fatalf("the import did not carry the delivered task: %+v", got)
		}
		if slot := slotOf(view, retro); slot == nil || !slot.Ready {
			t.Fatalf("the delivered task's retro %s is not ready, so its generated slots are not this generation's: %+v", retro, view.Tasks)
		}
		if slot := slotOf(view, merger); slot != nil && slot.Ready {
			t.Fatalf("the delivered task offers a ready merger: %+v", slot)
		}
		var revision int64
		if err := f.Database.Pool.QueryRow(t.Context(), `select readiness_revision from workflow_task_slots
			where issue_key = $1 and task_key = $2`, f.Issue.Key, merger).Scan(&revision); err != nil {
			t.Fatalf("read the delivered task's merger slot %s: %v", merger, err)
		}
		refuseTake(t, f, "a take of the delivered task's merger", f.Team, revision)
		if count := mergerAttempts(t, f); count != 0 {
			t.Fatalf("the delivered task has %d merger attempts, want none", count)
		}
	})
}

func TestImportedOpenRetroKeepsOneSlotAndReportsAfterVerifiedClose(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	const key = "generated/retro/4/default/work"
	issue, head := f.Issue.Key, apitest.TaskWorkflowHead
	merge := strings.Repeat("c", 40)
	apitest.SeedExec(t, f.Database, "the protected default branch of "+apitest.SettlementRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, "open", issue)
	apitest.SeedExec(t, f.Database, "attribute the pull to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, issue)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	work, retro, importID, planID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	original := f.Worker(t, "session-original-retrospective")
	replacement := f.Worker(t, "session-replacement-retrospective")
	originalBinding, replacementBinding := uuid.NewString(), uuid.NewString()
	placement := map[string]any{"workspace": "issue", "place_key": "legion/" + issue,
		"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": head}
	pull := map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}
	body := map[string]any{
		"import_id": importID, "team_run": f.Team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 4,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}}},
		"attempts": []map[string]any{
			{"id": work, "task": "work", "team_run": f.Team, "current": true, "decision": "pass", "legacy_task": "work", "legacy_place": 1,
				"launches": []map[string]any{{"number": 3, "session": original.Token, "retired": true, "binding_id": uuid.NewString(), "placement": placement}},
				"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 3, "session": original.Token,
					"status": "applied", "summary": "Ready to merge", "verdict": "pass", "commit": head, "pull_request": pull}},
			{"id": retro, "task": key, "team_run": f.Team, "current": true, "legacy_task": "work",
				"launches": []map[string]any{{"number": 3, "session": original.Token, "binding_id": originalBinding, "placement": placement}},
				"inputs":   []map[string]any{{"attempt": work, "attests": false}}},
		},
	}
	checkImport := func() {
		t.Helper()
		apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 1)
	}
	checkImport()
	checkImport()
	initial := f.Workflow(t)
	slot := apitest.TaskSlotIn(t, initial, key)
	run := apitest.TaskAttemptIn(t, initial, retro)
	if slot.Attempt != retro || slot.Ready || !slot.LaunchReady || run.LatestLaunch() == nil ||
		run.LatestLaunch().Session != original.Token || run.LatestLaunch().Number != 3 {
		t.Fatalf("the original session did not keep the one retro beside the pending merge: slot %+v, attempt %+v", slot, run)
	}
	apitest.WantStatus(t, "refuse a second retrospective take", f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take",
		f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	path := "/runs/" + retro
	apitest.WantStatus(t, "retire the original exited process", f.Call(t, http.MethodDelete, path+"/launches/3", f.Daemon, nil), http.StatusOK)
	apitest.WantStatus(t, "confirm the next launch of the same retrospective", f.Call(t, http.MethodPut, path+"/launches/4"+apitest.DurableReportBind,
		f.Daemon, report.Binding{TeamRun: f.Team, Session: replacement.Token, BindingID: replacementBinding, AgentKey: replacement.Token,
			Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: head, ReadinessRevision: f.LaunchRevision(t, retro)}), http.StatusOK)
	tryClose := func() *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPost, "/close", f.Daemon, map[string]any{
			"request_id": uuid.NewString(), "expected_revision": f.Workflow(t).Revision,
		})
	}
	held := apitest.WantStatus(t, "refuse close while the merge is pending", tryClose(), http.StatusConflict)
	if !strings.Contains(held.Body.String(), "CLOSE_PULL_REQUEST_OPEN") {
		t.Fatalf("a pending merge did not hold verified Close: %s", held.Body.String())
	}
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, issue, "main", merge)
	testserver.WantClosed(t, tryClose(), "closed")
	state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the verified close",
		f.Call(t, http.MethodGet, "/close", testserver.TourPerson("alice"), nil), http.StatusOK))
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseVerified {
		t.Fatalf("the close is not verified: %+v", state)
	}
	if w := f.Workflow(t); w.Open || apitest.TaskAttemptIn(t, w, retro).Report != nil {
		t.Fatal("the verified Close did not precede the held retrospective's report")
	}
	rating, reason := 4, "The approved plan covered the work."
	reportKey := uuid.NewString()
	facts := report.Facts{Summary: "Reviewed the delivered work.", Rating: &rating, RatingReason: &reason}
	lateOld := f.Serve(f.ReportRequest(t, retro, original, report.Submission{
		Launch: 3, BindingID: originalBinding, Facts: facts,
	}, uuid.NewString()))
	if lateOld.Code == http.StatusOK && apitest.DecodeBody[report.Receipt](t, lateOld).Status != report.Historical ||
		lateOld.Code != http.StatusOK && lateOld.Code != http.StatusConflict {
		t.Fatalf("the superseded process was not rejected or archived as history: %d %s", lateOld.Code, lateOld.Body.String())
	}
	if retro := apitest.TaskAttemptIn(t, f.Workflow(t), retro); retro.Report != nil {
		t.Fatalf("the superseded process changed the current retrospective: %+v", retro.Report)
	}
	reported := func() report.Receipt {
		t.Helper()
		req := f.ReportRequest(t, retro, replacement, report.Submission{
			Launch: 4, BindingID: replacementBinding, Facts: facts,
		}, reportKey)
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the late report of launch 4", f.Serve(req), http.StatusOK))
	}
	before := f.EventCount(t, issue, report.Event)
	first, again := reported(), reported()
	if first.Status != report.Accepted || first.ID == "" || again.ID != first.ID || f.EventCount(t, issue, report.Event) != before+1 ||
		apitest.CountRows(t, f.Database, "select count(*) from workflow_task_attempts where issue_key = $1 and task_key like 'generated/retro/%'", issue) != 1 {
		t.Fatalf("the late report did not settle exactly one retained retrospective: first %+v, replay %+v", first, again)
	}
}

func TestImportedAttesterDoesNotOweDeliveryForItsReportedPull(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	const head = apitest.TaskWorkflowHead
	issue, team := rig.Issue.Key, uuid.NewString()
	apitest.WriteHead(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, head, "open", issue)
	attempt := func(task, session string, pull int) map[string]any {
		id := uuid.NewString()
		return map[string]any{
			"id": id, "task": task, "team_run": team, "current": true,
			"legacy_task": task, "legacy_place": 1,
			"launches": []map[string]any{{"number": 1, "session": session, "binding_id": uuid.NewString(),
				"agent_key": task, "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue,
					"repository": apitest.SettlementRepo, "revision": head, "pull_request": pull}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1, "session": session,
				"status": "accepted", "summary": "Finished the assigned task", "verdict": "pass", "commit": head},
		}
	}
	work := attempt("work", "session-imported-author", 0)
	work["decision"] = "pass"
	check := attempt("check", "session-imported-checker", 0)
	check["inputs"] = []map[string]any{{"attempt": work["id"], "attests": true}}
	check["report"].(map[string]any)["pull_request"] = map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}

	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "work", "role": "implementer", "merges": false},
			{"id": "check", "role": "implementer", "type": "implementation", "attests": []string{"work"}, "merges": true},
			{"id": "next", "role": "planner", "needs": []string{"check"}},
		}},
		"attempts": []map[string]any{work, check},
	}), importID, planID, 1)
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	got := w.Attempt(check["id"].(string))
	if !got.PassStands || w.TaskForAttempt(got).ProducesWork() ||
		w.MergeProducer(apitest.SettlementRepo, apitest.SettlementPull) != nil || !apitest.TaskSlotIn(t, *w, "next").Ready {
		t.Fatalf("the imported report must stand as a check and release next without owning the pull: %+v", got)
	}
	if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots
		where issue_key = $1 and task_key = 'generated/merger/1/default/check'`, issue); count != 0 {
		t.Fatalf("the imported attester has %d generated merger slots", count)
	}
}
