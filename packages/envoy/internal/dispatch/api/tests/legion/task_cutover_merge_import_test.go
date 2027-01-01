//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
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
