//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
		name, edge, sourceResult, retroResult, mode                        string
		planGeneration, workGeneration                                     int
		oldAlias, hasRetroRecord, protectedPull, hasRetroReport, priorPass bool
		want                                                               int
	}{
		{"valid source without a pull", "work", "pass", "", "", 1, 1, false, true, false, false, false, http.StatusOK},
		{"retained earlier generation", "work", "pass", "", "", 2, 1, false, true, true, false, false, http.StatusOK},
		{"same name in the wrong generation", "work", "pass", "", "", 2, 2, false, true, true, false, false, http.StatusConflict},
		{"missing source edge", "", "pass", "", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"other source", "other", "pass", "", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"failed source", "work", "fail", "", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"unpassed source", "work", "", "", "", 1, 1, false, true, false, false, false, http.StatusConflict},
		{"sealed earlier legacy alias", "", "pass", "", "", 2, 1, true, true, true, false, false, http.StatusOK},
		{"legacy alias after a second pass", "", "pass", "", "", 2, 1, true, true, true, false, true, http.StatusOK},
		{"canonical duty rejects the superseded pass", "previous", "pass", "", "", 2, 1, false, true, true, false, true, http.StatusConflict},
		{"sealed earlier legacy alias already reported", "", "pass", "passed", "", 2, 1, true, true, true, true, false, http.StatusOK},
		{"sealed legacy report waits for the original end record", "", "pass", "", "late retro end", 2, 1, true, true, true, true, false, http.StatusOK},
		{"sealed canonical report waits for the original end record", "work", "pass", "", "late retro end", 2, 1, false, true, true, true, false, http.StatusOK},
		{"accepted legacy report keeps its duty while application is pending", "", "pass", "", "pending retro application", 2, 1, true, true, true, false, false, http.StatusOK},
		{"legacy report cannot claim another session's end", "", "pass", "passed", "wrong retro session", 2, 1, true, true, true, true, false, http.StatusConflict},
		{"legacy completion without a producer end commit stays unproved", "", "pass", "passed", "missing producer commit", 1, 1, true, true, false, true, false, http.StatusOK},
		{"legacy completion without its retrospective record stays unproved", "", "pass", "", "", 1, 1, true, false, false, true, false, http.StatusOK},
		{"legacy alias beside newer work without pull IDs", "", "pass", "", "newer work", 2, 1, true, true, true, false, false, http.StatusOK},
		{"canonical import beside newer work without pull IDs", "work", "pass", "", "newer work", 2, 1, false, true, true, false, false, http.StatusOK},
		{"canonical import cannot substitute the result for an unseen anchored pull", "work", "pass", "", "anchored newer work", 2, 1, false, true, true, false, false, http.StatusOK},
		{"canonical import uses the observed moved pull head", "work", "pass", "", "moved pull", 1, 1, false, true, true, false, false, http.StatusOK},
		{"legacy alias replays a launch with no assigned pull", "", "pass", "", "unassigned launch", 1, 1, true, true, true, false, false, http.StatusOK},
		{"legacy alias registers one replacement at its retained moved head", "", "pass", "", "moved alias", 1, 1, true, true, true, false, false, http.StatusOK},
		{"legacy alias keeps its checkout when an anchored pull moves after import", "", "pass", "", "alias head moves after import", 1, 1, true, true, true, false, false, http.StatusOK},
		{"canonical replay keeps its checkout when the assigned pull moves", "work", "pass", "", "canonical head moves after import", 1, 1, false, true, true, false, false, http.StatusOK},
		{"legacy alias without a qualifying run", "", "", "", "", 1, 1, true, true, false, false, false, http.StatusOK},
		{"fabricated legacy alias", "", "pass", "", "", 1, 1, true, false, true, false, false, http.StatusOK},
		{"an unproved alias cannot suppress the later merge of an anchored pull", "", "pass", "", "merge after import", 1, 1, true, false, true, false, false, http.StatusOK},
		{"legacy alias written by another daemon", "", "pass", "", "other writer", 1, 1, true, true, true, false, false, http.StatusOK},
		{"fabricated generated duty", "work", "pass", "", "", 1, 1, false, false, false, false, false, http.StatusConflict},
		{"stopped legacy alias", "", "pass", "stopped", "", 2, 1, true, true, true, false, false, http.StatusOK},
		{"stopped legacy alias with a claimed pass", "", "pass", "stopped", "", 2, 1, true, true, true, true, false, http.StatusConflict},
		{"stopped generated duty", "work", "pass", "stopped", "", 2, 1, false, true, true, false, false, http.StatusConflict},
		{"stopped legacy alias beside newer work without pull IDs", "", "pass", "stopped", "newer work", 2, 1, true, true, true, false, false, http.StatusOK},
		{"stopped canonical import beside newer work without pull IDs", "work", "pass", "stopped", "newer work", 2, 1, false, true, true, false, false, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			anchoredNewer := tc.mode == "anchored newer work"
			newerWork := tc.mode == "newer work" || anchoredNewer
			aliasMovesLater := tc.mode == "alias head moves after import"
			canonicalMovesLater := tc.mode == "canonical head moves after import"
			aliasRetry := tc.mode == "moved alias" || aliasMovesLater
			mergeLater := tc.mode == "merge after import"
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
			pullHead := apitest.TaskWorkflowHead
			if tc.mode == "moved pull" || tc.mode == "moved alias" {
				pullHead = strings.Repeat("c", 40)
			}
			var heldBinding string
			if tc.protectedPull {
				rig.HoldSettlementRepository(t)
				apitest.SeedExec(t, rig.Database, "the protected default branch",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
				if !anchoredNewer {
					if tc.mode == "moved pull" || aliasMovesLater || canonicalMovesLater || mergeLater {
						apitest.WriteHead(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, pullHead, "open", issue)
					} else {
						apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, pullHead, issue, "main", apitest.MergeCommit)
					}
					apitest.SeedExec(t, rig.Database, "attribute the verified pull",
						`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
						apitest.SettlementRepo, apitest.SettlementPull, issue)
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
				}
				placement["repository"], placement["pull_request"] = apitest.SettlementRepo, apitest.SettlementPull
				if tc.mode != "newer work" && tc.mode != "moved alias" && tc.mode != "moved pull" &&
					tc.mode != "unassigned launch" && !canonicalMovesLater {
					placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
				}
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
				if tc.mode != "missing producer commit" {
					apitest.WantStatus(t, "record the positional source's commit", rig.Send(t,
						rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
						testserver.StepWriteOf(rig.Issue, work, map[string]any{"end_commit": apitest.TaskWorkflowHead}), ""), http.StatusOK)
				}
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
					if tc.mode == "wrong retro session" {
						record["session"] = rig.Worker(t, "session-not-the-retro").Token
					}
				}
				rig.WriteStep(t, rig.Issue, retro, record)
			}
			if tc.mode == "other writer" {
				apitest.SeedExec(t, rig.Database, "replace the positional writers with another daemon",
					`update workflow_nodes set made_by = jsonb_set(made_by, '{id}', '"legion-daemon:other"')
					where kind = $1 and id in ($2, $3)`, workflowstore.KindStep, work, retro)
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
				if tc.mode == "other writer" {
					receipt["summary"] = "The import supplies this result without claiming a positional receipt."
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
			if tc.mode == "other writer" {
				duty["launches"] = []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(), "placement": placement}}
			}
			if tc.mode == "unassigned launch" || aliasRetry || canonicalMovesLater {
				heldBinding = uuid.NewString()
				prior := map[string]any{"workspace": "issue", "place_key": "legion/" + issue,
					"repository": apitest.SettlementRepo, "revision": strings.Repeat("b", 40)}
				if aliasRetry || canonicalMovesLater {
					prior["revision"], prior["pull_request"] = pullHead, apitest.SettlementPull
				}
				if aliasMovesLater {
					prior["repository_id"], prior["pull_id"] = placement["repository_id"], placement["pull_id"]
				}
				duty["launches"] = []map[string]any{{"number": 1, "session": worker.Token, "binding_id": heldBinding,
					"agent_key": worker.Token, "placement": prior}}
			}
			if tc.mode == "pending retro application" {
				heldBinding = uuid.NewString()
				duty["launches"] = []map[string]any{{"number": 1, "session": worker.Token, "binding_id": heldBinding,
					"agent_key": worker.Token, "placement": placement}}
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
			if newerWork {
				newer := uuid.NewString()
				rig.WriteStep(t, rig.Issue, newer, map[string]any{
					"task": "work", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
					"generation": tc.planGeneration, "agent": "legion-worker", "started_at": apitest.At(4),
				})
				attempts = append(attempts, map[string]any{
					"id": newer, "task": "work", "team_run": team, "current": true, "legacy_task": "work", "legacy_place": 1,
				})
			}
			switch tc.edge {
			case "work":
				duty["inputs"] = []map[string]any{{"attempt": work}}
			case "previous":
				duty["inputs"] = []map[string]any{{"attempt": source["previous_attempt"]}}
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
			if tc.mode == "late retro end" {
				apitest.WantStatus(t, "refuse the report before its positional end arrives", put(), http.StatusConflict)
				if n := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_imports where issue_key = $1`, issue); n != 0 {
					t.Fatalf("an unproved completion sealed %d imports", n)
				}
				rig.WriteStep(t, rig.Issue, retro, map[string]any{
					"task": "work", "step": 0, "kind": "retro", "role": "implementer",
					"generation": 1, "agent": "legion-worker", "started_at": apitest.At(2),
					"ended_at": apitest.At(3), "result": "passed", "session": worker.Token,
					"rating": rating, "rating_reason": ratingReason,
				})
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
			if tc.oldAlias && (!tc.hasRetroRecord || tc.sourceResult != "pass" || tc.retroResult == "stopped" ||
				tc.mode == "other writer" || tc.mode == "missing producer commit") {
				legacy := apitest.TaskSlotIn(t, view, got.Task)
				if got.PassStands || got.Decision == report.TaskPass {
					t.Fatalf("an unproved alias's recorded receipt counted as a pass: %+v", got)
				}
				if legacy.LaunchReady || legacy.Serves != nil {
					t.Fatalf("an unproved alias gained a retrospective duty: %+v", legacy)
				}
				if legacy.TeamRun != team || legacy.Role != "retro" || !legacy.ReleaseRequired {
					t.Fatalf("the unproved alias's original team cannot stop it: %+v", legacy)
				}
				if tc.mode == "other writer" {
					release := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "stop the unproved alias's bound launch",
						f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(got.TaskKey)+"/release/close", f.Daemon,
							report.TaskCloseInput{TeamRun: team, Attempt: retro, ReleaseID: uuid.NewString()}), http.StatusOK))
					if release.ClosedAt == nil || len(release.Launches) != 1 ||
						release.Launches[0].Attempt != retro || release.Launches[0].Number != 1 {
						t.Fatalf("release does not name the original launch to stop: %+v", release)
					}
				}
				if tc.protectedPull && !newerWork && tc.mode != "other writer" {
					next := fmt.Sprintf("generated/retro/%d/default/work", tc.planGeneration)
					if mergeLater {
						apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, pullHead, issue, "main", apitest.MergeCommit)
						apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
						view = f.Workflow(t)
					}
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
			if newerWork {
				if original := apitest.TaskAttemptIn(t, view, work); original.Delivered || original.PassStands {
					t.Fatalf("expected only the original positional evidence to stand beside newer work: %+v", original)
				}
			}
			if tc.mode == "pending retro application" {
				r, reason := rating, ratingReason
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the original worker's retrospective",
					f.Serve(f.ReportRequest(t, retro, worker, report.Submission{
						Launch: 1, BindingID: heldBinding, Facts: report.Facts{Summary: "Done.", Rating: &r, RatingReason: &reason},
					}, uuid.NewString())), http.StatusOK))
				if receipt.Status != report.Accepted || receipt.Session != worker.Token {
					t.Fatalf("expected a pending receipt belonging to the original worker: %+v", receipt)
				}
				rig.WriteStep(t, rig.Issue, retro, map[string]any{
					"task": "work", "step": 0, "kind": "retro", "role": "implementer",
					"generation": 1, "agent": "legion-worker", "started_at": apitest.At(2),
					"ended_at": apitest.At(3), "result": "passed", "session": worker.Token,
				})
			}
			if newerWork || tc.mode == "moved pull" {
				binding := report.Binding{
					TeamRun: team, BindingID: uuid.NewString(), AgentKey: worker.Token,
					Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull,
					Revision: pullHead, ReadinessRevision: f.LaunchRevision(t, retro),
				}
				url := "/runs/" + retro + "/launches/1" + apitest.DurableReportBind
				if anchoredNewer {
					apitest.WantStatus(t, "refuse a checkout whose recorded pull identity is unavailable",
						f.Call(t, http.MethodPut, url, f.Daemon, binding), http.StatusConflict)
				} else {
					wrong := binding
					wrong.Revision = strings.Repeat("e", 40)
					if !tc.oldAlias {
						apitest.WantStatus(t, "refuse a checkout other than the authorized revision",
							f.Call(t, http.MethodPut, url, f.Daemon, wrong), http.StatusConflict)
					}
					confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t,
						"reserve the retrospective at the authorized revision",
						f.Call(t, http.MethodPut, url, f.Daemon, binding), http.StatusOK))
					if p := confirmation.Placement; p == nil || p.Revision != pullHead ||
						p.RepositoryID != 0 || p.PullID != 0 {
						t.Fatalf("confirmation changed the authorized revision or assigned a pull identity: %+v", p)
					}
					binding.Session = worker.Token
					binding.ReadinessRevision = f.LaunchRevision(t, retro)
					wrong.Session, wrong.ReadinessRevision = binding.Session, binding.ReadinessRevision
					apitest.WantStatus(t, "refuse a revision change on the existing reservation",
						f.Call(t, http.MethodPut, url, f.Daemon, wrong), http.StatusConflict)
					apitest.WantStatus(t, "register the session on the original retrospective launch",
						f.Call(t, http.MethodPut, url, f.Daemon, binding), http.StatusOK)
				}
			} else if heldBinding != "" && tc.mode != "pending retro application" {
				head, number := strings.Repeat("b", 40), 0
				if aliasRetry || canonicalMovesLater {
					head, number = pullHead, apitest.SettlementPull
				}
				bind := report.Binding{
					TeamRun: team, Session: worker.Token, BindingID: heldBinding, AgentKey: worker.Token,
					Repository: apitest.SettlementRepo, Revision: head, PullRequest: number,
				}
				confirm := func(what, route string) {
					t.Helper()
					bind.ReadinessRevision = f.LaunchRevision(t, retro)
					answer := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, what,
						f.Call(t, http.MethodPut, route+apitest.DurableReportBind, f.Daemon, bind), http.StatusOK))
					if p := answer.Placement; p == nil || p.Revision != head || p.PullRequest != number {
						t.Fatalf("%s changed the original launch placement: %+v", what, p)
					}
				}
				route := "/runs/" + retro + "/launches/"
				movedHead := strings.Repeat("d", 40)
				if aliasMovesLater || canonicalMovesLater {
					apitest.WriteHead(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull, movedHead, "open", issue)
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
				}
				confirm("replay the original launch", route+"1")
				if aliasRetry || canonicalMovesLater {
					apitest.WantStatus(t, "retire the original launch", f.Call(t, http.MethodDelete, route+"1", f.Daemon, nil), http.StatusOK)
					replacement := rig.Worker(t, "replacement-retro-session")
					bind.BindingID, bind.AgentKey, bind.Session = uuid.NewString(), replacement.Token, ""
					if canonicalMovesLater {
						head, bind.Revision = movedHead, movedHead
					}
					confirm("reserve the replacement at the authorized revision", route+"2")
					confirm("replay the replacement reservation", route+"2")
					bind.Session = replacement.Token
					confirm("register the replacement's session", route+"2")
					if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), retro); len(attempt.Launches) != 2 ||
						!attempt.Launches[0].Retired || attempt.Launches[1].Session != replacement.Token {
						t.Fatalf("expected only the retired original and its replacement: %+v", attempt.Launches)
					}
				}
			} else if tc.protectedPull && !apitest.TaskAttemptIn(t, view, work).Delivered {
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

func TestConvertedRetroEndSettlesHeldCI(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"report", "retire"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			checks := checkedSettlement(t, f)
			issue, head := f.Issue.Key, apitest.TaskWorkflowHead
			importID, planID, work, retro := uuid.New(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			worker, teller := f.Worker(t, "session-work"), f.Worker(t, "session-retro")
			placement := map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": head,
				"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull}
			placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			f.WriteStep(t, f.Issue, work, map[string]any{"task": "work", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
				"generation": 1, "agent": "legion-worker", "session": worker.Token, "started_at": apitest.At(0), "ended_at": apitest.At(1), "result": "passed"})
			apitest.WantStatus(t, "record the positional producer's commit", f.Send(t,
				f.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
				testserver.StepWriteOf(f.Issue, work, map[string]any{"end_commit": head}), ""), http.StatusOK)
			f.WriteStep(t, f.Issue, retro, map[string]any{"task": "work", "step": 0, "kind": "retro", "role": "implementer",
				"generation": 1, "agent": "legion-worker", "started_at": apitest.At(2)})
			key := "converted-" + uuid.NewSHA1(importID, []byte("retro/work")).String()
			binding := uuid.NewString()
			apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
				"import_id": importID.String(), "team_run": f.Team,
				"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
					{"id": "work", "role": "implementer"},
					{"id": key, "role": "retro", "merges": false},
				}},
				"attempts": []map[string]any{
					{"id": work, "task": "work", "team_run": f.Team, "current": true, "decision": "pass", "legacy_task": "work", "legacy_place": 1,
						"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(), "placement": placement}},
						"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": worker.Token,
							"status": "applied", "verdict": "pass", "commit": head,
							"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}}},
					{"id": retro, "task": key, "team_run": f.Team, "current": true, "legacy_task": "work",
						"launches": []map[string]any{{"number": 1, "session": teller.Token, "binding_id": binding, "agent_key": teller.Token, "placement": placement}}},
				},
			}), importID.String(), planID, 1)
			checks.publish("yes", "", "success")
			checks.publish("no", "fail", "failure")
			if got := f.Workflow(t).CIFailures; len(got) != 0 {
				t.Fatalf("the running retrospective did not hold CI: %+v", got)
			}
			if end == "report" {
				rating, reason := 4, "The plan named the queue's owner."
				apitest.WantStatus(t, "report the converted retrospective", f.Serve(f.ReportRequest(t, retro, teller, report.Submission{
					Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Done.", Rating: &rating, RatingReason: &reason},
				}, uuid.NewString())), http.StatusOK)
			} else {
				apitest.WantStatus(t, "retire the converted retrospective", f.Call(t, http.MethodDelete,
					"/runs/"+retro+"/launches/1", f.Daemon, nil), http.StatusOK)
			}
			assertReleased := func() {
				t.Helper()
				got := f.Workflow(t).CIFailures
				if len(got) != 1 || got[0].Source != work || got[0].Fix != "" {
					t.Fatalf("want one pending CI failure for the original producer, got %+v", got)
				}
			}
			assertReleased()
			checks.publish("no", "fail", "failure")
			assertReleased()
		})
	}
}
