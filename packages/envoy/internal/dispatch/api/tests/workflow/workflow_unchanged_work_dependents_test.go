//go:build testhooks

package workflow_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// v-merge: p, a writer that merges on its own, passes with no commit and no pull request, so its work
// has no change and nothing to merge. w, an implementer that names p, starts on p's pass without
// waiting for a merge, as v, an implementer that names q, a writer that does not merge, starts on q's
// pass. No generated merger and no retro of p becomes ready, since p leaves no pull request to merge.
func TestAWorkerThatNamesATaskWithoutAChangeWaitsForNoMerge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	rig.SetPlan(t,
		map[string]any{"id": "p", "role": "writer", "merges": true},
		map[string]any{"id": "w", "role": "implementer", "needs": []string{"p"}},
		map[string]any{"id": "q", "role": "writer", "merges": false},
		map[string]any{"id": "v", "role": "implementer", "needs": []string{"q"}})

	passes := map[string]string{}
	for _, task := range []string{"q", "p"} {
		attempt := f.Take(t, task, f.Team)
		writer := f.Worker(t, "session-unchanged-"+task)
		f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, writer), writer, report.Facts{Summary: "The notes needed no change"})
		passes[task] = attempt
	}
	passed := f.Workflow(t)
	for task, attempt := range passes {
		if got := apitest.TaskAttemptIn(t, passed, attempt); !got.PassStands || got.Delivered || got.Report == nil || got.Report.Commit != "" {
			t.Fatalf("UNKNOWN: %s's pass does not stand undelivered with no commit: %+v", task, got)
		}
	}

	unchanged := apitest.TaskSlotIn(t, passed, "p")
	for _, slot := range passed.Tasks {
		if strings.HasPrefix(slot.Key, "generated/") && strings.HasSuffix(slot.Key, "/"+unchanged.Key) && slot.Ready {
			t.Errorf("%s is ready, though p passed with no commit and no pull request and left nothing to merge: %+v", slot.Key, slot)
		}
	}

	for _, pair := range []struct{ dependent, named string }{{"v", "q"}, {"w", "p"}} {
		slot := apitest.TaskSlotIn(t, passed, pair.dependent)
		if !slot.Ready && pair.named == "q" {
			t.Fatalf("UNKNOWN: v, which names q, a writer that does not merge, did not become ready on q's pass: %+v", slot)
		}
		if !slot.Ready {
			t.Errorf("w, which names p's pass with no commit and no pull request, did not become ready on that pass: it waits for a merge of work that has nothing to merge: %+v", slot)
			continue
		}
		started := f.Take(t, pair.dependent, f.Team)
		inputs := apitest.TaskAttemptIn(t, f.Workflow(t), started).Inputs
		if len(inputs) != 1 || inputs[0].Attempt != passes[pair.named] {
			t.Errorf("%s started on inputs %+v, want only %s's pass %s", pair.dependent, inputs, pair.named, passes[pair.named])
		}
	}
}
