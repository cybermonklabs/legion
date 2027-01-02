//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestRetroImportRequiresItsOriginalEligibleSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, edge, sourceResult, retroResult                              string
		planGeneration, workGeneration                                     int
		oldAlias, hasRetroRecord, protectedPull, hasRetroReport, priorPass bool
		want                                                               int
	}{
		{"valid source without a pull", "work", "pass", "", 1, 1, false, true, false, false, false, http.StatusOK},
		{"retained earlier generation", "work", "pass", "", 2, 1, false, true, true, false, false, http.StatusOK},
		{"same name in the wrong generation", "work", "pass", "", 2, 2, false, true, true, false, false, http.StatusConflict},
		{"missing source edge", "", "pass", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"other source", "other", "pass", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"failed source", "work", "fail", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"unpassed source", "work", "", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"sealed earlier legacy alias", "", "pass", "", 2, 1, true, true, true, false, false, http.StatusOK},
		{"legacy alias after a second pass", "", "pass", "", 2, 1, true, true, true, false, true, http.StatusOK},
		{"sealed earlier legacy alias already reported", "", "pass", "passed", 2, 1, true, true, true, true, false, http.StatusOK},
		{"legacy alias without a qualifying run", "", "", "", 1, 1, true, true, false, false, false, http.StatusOK},
		{"fabricated legacy alias", "", "pass", "", 1, 1, true, false, true, false, false, http.StatusOK},
		{"fabricated generated duty", "work", "pass", "", 1, 1, false, false, false, false, false, http.StatusConflict},
		{"stopped legacy alias", "", "pass", "stopped", 2, 1, true, true, true, false, false, http.StatusOK},
		{"stopped legacy alias with a claimed pass", "", "pass", "stopped", 2, 1, true, true, true, true, false, http.StatusConflict},
		{"stopped generated duty", "work", "pass", "stopped", 2, 1, false, true, true, false, false, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			team, importID, planID := uuid.NewString(), uuid.New(), uuid.NewString()
			work, retro := uuid.NewString(), uuid.NewString()
			const slot = "generated/retro/1/default/work"
			taskKey := slot
			tasks := []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "other", "role": "implementer", "merges": true},
			}
			if tc.oldAlias {
				taskKey = "converted-" + uuid.NewSHA1(importID, []byte("retro/work")).String()
				tasks = append(tasks, map[string]any{"id": taskKey, "role": "retro", "merges": false})
			}
			placement := map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": apitest.TaskWorkflowHead}
			if tc.protectedPull {
				rig.HoldSettlementRepository(t)
				apitest.SeedExec(t, rig.Database, "the protected default branch",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
				apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, issue, "main", apitest.MergeCommit)
				apitest.SeedExec(t, rig.Database, "attribute the verified pull",
					`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
					apitest.SettlementRepo, apitest.SettlementPull, issue)
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
				placement["repository"], placement["pull_request"] = apitest.SettlementRepo, apitest.SettlementPull
				placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			}
			worker := rig.Worker(t, "session-before-retro")
			const rating, ratingReason = 4, "The plan named the queue's owner."
			if tc.sourceResult != "" {
				end := map[string]string{"pass": "passed", "fail": "failed"}[tc.sourceResult]
				rig.WriteStep(t, rig.Issue, work, map[string]any{
					"task": "work", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
					"generation": tc.workGeneration, "agent": "legion-worker", "session": worker.Token,
					"started_at": apitest.At(0), "ended_at": apitest.At(1), "result": end,
				})
				apitest.WantStatus(t, "record the positional source's commit", rig.Send(t,
					rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
					testserver.StepWriteOf(rig.Issue, work, map[string]any{"end_commit": apitest.TaskWorkflowHead}), ""), http.StatusOK)
			}
			if tc.hasRetroRecord {
				record := map[string]any{
					"task": "work", "step": 0, "kind": "retro", "role": "implementer",
					"generation": 1, "agent": "legion-worker", "started_at": apitest.At(2),
				}
				if tc.retroResult != "" {
					record["ended_at"], record["result"], record["session"] = apitest.At(3), tc.retroResult, worker.Token
					if tc.retroResult == "passed" {
						record["rating"], record["rating_reason"] = rating, ratingReason
					}
				}
				rig.WriteStep(t, rig.Issue, retro, record)
			}
			source := map[string]any{
				"id": work, "task": "work", "team_run": team, "current": tc.planGeneration == tc.workGeneration,
				"legacy_task": "work", "legacy_place": 1,
			}
			if tc.sourceResult != "" {
				source["decision"] = tc.sourceResult
				source["launches"] = []map[string]any{{"number": 1, "session": worker.Token, "retired": true,
					"binding_id": uuid.NewString(), "placement": placement}}
				receipt := map[string]any{
					"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": worker.Token,
					"status": "applied", "verdict": tc.sourceResult, "commit": apitest.TaskWorkflowHead,
				}
				if tc.protectedPull {
					receipt["pull_request"] = map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}
				}
				source["report"] = receipt
				if tc.planGeneration != tc.workGeneration {
					source["result"] = true
				}
			}
			duty := map[string]any{"id": retro, "task": taskKey, "team_run": team, "current": true, "legacy_task": "work"}
			if tc.hasRetroReport {
				duty["decision"] = "pass"
				duty["launches"] = []map[string]any{{"number": 1, "session": worker.Token, "retired": true,
					"binding_id": uuid.NewString(), "placement": placement}}
				duty["report"] = map[string]any{
					"id": uuid.NewString(), "issue": issue, "run": retro, "launch": 1, "session": worker.Token,
					"status": "applied", "verdict": "pass", "summary": "Retrospective recorded.",
					"rating": rating, "rating_reason": ratingReason,
				}
			}
			attempts := []map[string]any{source, duty}
			if tc.priorPass {
				previous, oldHead := uuid.NewString(), strings.Repeat("d", 40)
				rig.WriteStep(t, rig.Issue, previous, map[string]any{
					"task": "work", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
					"generation": tc.workGeneration, "agent": "legion-worker", "session": worker.Token,
					"started_at": apitest.At(-2), "ended_at": apitest.At(-1), "result": "passed",
				})
				apitest.WantStatus(t, "record the earlier pass at another commit", rig.Send(t,
					rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
					testserver.StepWriteOf(rig.Issue, previous, map[string]any{"end_commit": oldHead}), ""), http.StatusOK)
				source["previous_attempt"] = previous
				attempts = append(attempts[:0], map[string]any{
					"id": previous, "task": "work", "team_run": team, "legacy_task": "work", "legacy_place": 1, "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(),
						"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": oldHead}}},
					"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": previous, "launch": 1, "session": worker.Token,
						"status": "applied", "verdict": "pass", "commit": oldHead},
				}, source, duty)
			}
			switch tc.edge {
			case "work":
				duty["inputs"] = []map[string]any{{"attempt": work}}
			case "other":
				unrelated := uuid.NewString()
				duty["inputs"] = []map[string]any{{"attempt": unrelated}}
				attempts = append(attempts, map[string]any{"id": unrelated, "task": "other", "team_run": team, "current": true})
			}
			input := map[string]any{
				"import_id": importID.String(), "team_run": team,
				"plan":     map[string]any{"id": planID, "source": "default", "generation": tc.planGeneration, "tasks": tasks},
				"attempts": attempts,
			}
			put := func() *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input)
			}
			answer := apitest.WantStatus(t, "receive the retrospective import", put(), tc.want)
			if tc.want != http.StatusOK {
				if n := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_imports where issue_key = $1`, issue); n != 0 {
					t.Fatalf("a refused import changed its receipt: got %d rows", n)
				}
				return
			}
			apitest.CheckImportReceipt(t, answer, importID.String(), planID, 1)
			apitest.CheckImportReceipt(t, put(), importID.String(), planID, 0)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: team}
			view := f.Workflow(t)
			got := apitest.TaskAttemptIn(t, view, retro)
			if !got.Current || (got.Report != nil) != tc.hasRetroReport ||
				tc.hasRetroReport && (got.Report.Status != report.Applied || got.Report.Rating == nil || *got.Report.Rating != rating ||
					got.Report.RatingReason == nil || *got.Report.RatingReason != ratingReason) {
				t.Fatalf("import changed the original retrospective: %+v", got)
			}
			if tc.oldAlias && (!tc.hasRetroRecord || tc.sourceResult != "pass" || tc.retroResult == "stopped") {
				legacy := apitest.TaskSlotIn(t, view, got.Task)
				if legacy.LaunchReady || legacy.Serves != nil {
					t.Fatalf("an unproved alias gained a retrospective duty: %+v", legacy)
				}
				if tc.protectedPull {
					next := fmt.Sprintf("generated/retro/%d/default/work", tc.planGeneration)
					slot := apitest.TaskSlotIn(t, view, next)
					if !slot.Ready {
						t.Fatal("the unproved alias suppressed the real protected merge's retrospective")
					}
					apitest.WantStatus(t, "take the real protected merge's retrospective", f.Call(t, http.MethodPost,
						"/tasks/"+url.PathEscape(next)+"/take", f.Daemon,
						apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
				}
				return
			}
			kept := apitest.TaskSlotIn(t, view, got.Task)
			if kept.Serves == nil || *kept.Serves != "default/work" || kept.LaunchReady == tc.hasRetroReport {
				t.Fatalf("the retained attempt does not hold the original work: %+v", kept)
			}
			if tc.protectedPull && !apitest.TaskAttemptIn(t, view, work).Delivered {
				t.Fatal("the fixture has not established protected delivery")
			}
			next := fmt.Sprintf("generated/retro/%d/default/work", tc.planGeneration)
			var revision int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select readiness_revision from workflow_task_slots
				where issue_key = $1 and task_key = $2`, issue, next).Scan(&revision); err != nil {
				t.Fatal(err)
			}
			apitest.WantStatus(t, "refuse another retrospective take for the same merge",
				f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(next)+"/take", f.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), revision)), http.StatusConflict)
		})
	}
}

func TestImportedCompletedWorkUsesTheObservedOriginalPull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, evidence                 string
		beforeImport, adopted, renamed bool
		wantDelivered                  bool
	}{
		{name: "already observed", beforeImport: true, wantDelivered: true},
		{name: "historical observation arrives after import", wantDelivered: true},
		{name: "standing receipt has checked but unknown IDs", adopted: true, wantDelivered: true},
		{name: "renamed repository keeps its identity", renamed: true, wantDelivered: true},
		{name: "merge follows an observed opening", evidence: "opening", wantDelivered: true},
		{name: "different branch", evidence: "branch"},
		{name: "different head", evidence: "head"},
		{name: "different pull with the same branch and head", evidence: "number"},
		{name: "lacks immutable IDs", evidence: "unknown"},
		{name: "late replacement of the same name", evidence: "late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			signed := startSignedPullIntake(t, rig)
			issue, attempt, team := rig.Issue.Key, uuid.NewString(), uuid.NewString()
			fixture := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: team}
			importID, planID := uuid.NewString(), uuid.NewString()
			repo, number, head := apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
			branch := "legion/" + issue
			earlier := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			binding, session, handoff := uuid.NewString(), "finished-worker", ""
			var standingID string
			if tc.adopted {
				worker := rig.Worker(t, session)
				session = worker.Token
				rig.WriteStep(t, rig.Issue, attempt, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))))
				apitest.WantStatus(t, "bind the still-positional launch",
					rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
						report.Binding{Session: session, Start: 1, BindingID: binding}), http.StatusOK)
				facts := report.Facts{Summary: "Completed the original work", Commit: head, Body: "{}"}
				saved := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the old report without IDs",
					rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
				handoff, standingID = saved.HandoffID, saved.ID
			}
			apitest.SeedExec(t, rig.Database, "record the protected base", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("b", 40))
			placement := map[string]any{"workspace": "issue", "place_key": branch, "repository": repo, "pull_request": number}
			body := map[string]any{
				"import_id": importID, "team_run": team,
				"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
					{"id": "work", "role": "implementer", "merges": true},
				}},
				"attempts": []map[string]any{{
					"id": attempt, "task": "work", "team_run": team, "current": true, "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": session, "retired": true,
						"binding_id": binding, "agent_key": "old-implementer", "placement": placement}},
					"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": attempt, "launch": 1,
						"session": session, "status": "applied", "verdict": "pass", "commit": head, "handoff_id": handoff,
						"pull_request": map[string]any{"repository": repo, "number": number}},
				}},
			}
			observationRepo, observationNo, observationAt := repo, number, earlier
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			seenBranch, seenHead := branch, head
			if tc.renamed {
				observationRepo = "acme/renamed-settlement"
				apitest.SeedExec(t, rig.Database, "record the renamed protected base", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, observationRepo, strings.Repeat("b", 40))
			}
			switch tc.evidence {
			case "branch":
				seenBranch = "unassigned-work"
			case "head":
				seenHead = strings.Repeat("a", 40)
			case "number":
				observationNo++
				_, pullID = apitest.TestPullIDs(repo, observationNo)
			case "unknown":
				repositoryID, pullID = 0, 0
			case "late":
				repositoryID++
				pullID++
				observationAt = time.Now().UTC().Add(time.Minute)
			}
			observe := func(action string) {
				if tc.renamed || tc.evidence == "opening" {
					observationAt = time.Now().UTC().Truncate(time.Second)
				}
				signed(observationRepo, observationNo, repositoryID, pullID, observationAt, action, "Dispatch: "+issue,
					func(observed map[string]any) { observed["ref"], observed["sha"] = seenBranch, seenHead })
			}
			if tc.renamed || tc.evidence == "opening" {
				signed(repo, number, repositoryID, pullID, earlier, "opened", "Dispatch: "+issue,
					func(observed map[string]any) { observed["ref"] = branch })
			}
			if tc.beforeImport {
				observe("closed")
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
			if !tc.beforeImport {
				if got := apitest.TaskAttemptIn(t, fixture.Workflow(t), attempt); got.Delivered {
					t.Fatal("work was delivered before its pull was observed")
				}
				observe("closed")
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 0)
			got := apitest.TaskAttemptIn(t, fixture.Workflow(t), attempt)
			if got.Delivered != tc.wantDelivered {
				t.Fatalf("completed imported work delivered = %t, want %t", got.Delivered, tc.wantDelivered)
			}
			if tc.adopted && (got.Report == nil || got.Report.ID != standingID) {
				t.Fatalf("import did not retain the standing receipt %s: %+v", standingID, got.Report)
			}
			if tc.wantDelivered {
				var revision int64
				if err := rig.Database.Pool.QueryRow(t.Context(),
					`select last_seq from issues where key = $1`, issue).Scan(&revision); err != nil {
					t.Fatal(err)
				}
				close := map[string]any{"request_id": uuid.NewString(), "expected_revision": revision}
				apitest.WantStatus(t, "close the delivered issue", rig.Call(t, http.MethodPost, "/close", rig.Daemon, close), http.StatusOK)
				apitest.WantStatus(t, "replay Close without closing again", rig.Call(t, http.MethodPost, "/close", rig.Daemon, close), http.StatusOK)
				apitest.EnablePlannedBlockerDelivery(t, rig.Database)
				waiter := testserver.NewRule7Issue(t, rig, "Wait for the imported delivery")
				apitest.SeedExec(t, rig.Database, "make the issue wait for the imported work",
					`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiter, issue)
				var waiting []string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), waiter).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if len(waiting) != 0 {
					t.Fatalf("verified Close still holds the dependent on %v", waiting)
				}
				if n := apitest.CountRows(t, rig.Database,
					`select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); n != 1 {
					t.Fatalf("close left %d issue.closed events, want one", n)
				}
			}
		})
	}
}
