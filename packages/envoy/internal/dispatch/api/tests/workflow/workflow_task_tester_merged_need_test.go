//go:build testhooks

package workflow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// v-fix-end: M merges on its own pull request, and its protected merge reaches main. E has no
// implementer: its tester needs M, attests Q and merges Q. A required check fails at E's candidate,
// and the tester's report names Q. Q returns once, with that report as its finding. M keeps its
// delivered attempt: the failure records no defect of M, returns nothing of M and asks no agent,
// the architect included, to repair M, so no work of M starts again.
func TestATesterFailureNamingQReturnsNoMergedInputItNeeds(t *testing.T) {
	t.Parallel()
	const mPull, mHead = apitest.SettlementPull + 1, apitest.LifecycleNextHead
	mMerge := strings.Repeat("d", 40)
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "m", "role": "implementer", "merges": true},
		map[string]any{"id": "q", "role": "implementer", "merges": false},
		map[string]any{"id": "e", "role": "tester", "needs": []string{"m"}, "attests": []string{"q"}, "merges": true,
			"pull_request": apitest.SettlementPull})
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := registerTaskArchitect(t, f)
	implementer := f.Worker(t, "session-implementer")
	m := publishTaskWork(t, f, implementer, "m", mPull, mHead).Run
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, mPull, mHead, f.Issue.Key, "main", mMerge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, mPull)
	q := publishTaskWork(t, f, implementer, "q", apitest.SettlementPull, apitest.TaskWorkflowHead)
	if before := f.Workflow(t); !apitest.TaskAttemptIn(t, before, m).Delivered || apitest.TaskAttemptIn(t, before, q.Run).Delivered ||
		!apitest.TaskSlotIn(t, before, "e").Ready {
		t.Fatalf("UNKNOWN: setup wants M delivered by its protected merge, Q unmerged and E ready: %+v", before)
	}

	test := f.Take(t, "e", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := confirmTaskAt(t, f, test, tester, apitest.SettlementPull, apitest.TaskWorkflowHead)
	if inputs := apitest.TaskAttemptIn(t, f.Workflow(t), test).Inputs; !slices.ContainsFunc(inputs, func(in workflowstore.AttemptInput) bool {
		return in.Attempt == m && !in.Attests
	}) {
		t.Fatalf("UNKNOWN: E's tester does not need M without attesting it: %+v", inputs)
	}
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
		*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Q fails E's tests", Commit: apitest.TaskWorkflowHead,
		FailedTasks: []string{"q"}, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "fail")

	requireMergedKept := func(label string, w workflowstore.TaskWorkflow) {
		t.Helper()
		kept := apitest.TaskAttemptIn(t, w, m)
		slot := apitest.TaskSlotIn(t, w, "m")
		if len(w.Defects) != 0 || len(returnsOf(w, m)) != 0 || slot.Attempt != m || slot.Ready || !kept.Delivered {
			t.Fatalf("%s failed delivered M, which E only needs: defects=%+v returns=%+v slot=%+v", label, w.Defects, returnsOf(w, m), slot)
		}
		for _, a := range w.Attempts {
			if a.TaskKey == kept.TaskKey && a.ID != m {
				t.Fatalf("%s started M's work again in attempt %s: %+v", label, a.ID, a)
			}
		}
		for _, notice := range taskNoticeDeliveries(t, f) {
			if strings.Contains(notice.Body, m) || strings.Contains(notice.Body, mMerge) {
				t.Fatalf("%s asked %s to repair delivered M: %s", label, notice.Target, notice.Body)
			}
		}
	}
	failed := f.Workflow(t)
	if len(failed.FailureRounds) != 1 || !slices.Equal(failed.FailureRounds[0].Failed, []string{q.Run}) {
		t.Fatalf("the report must open one round failing only Q: %+v", failed.FailureRounds)
	}
	requireMergedKept("the report naming Q", failed)

	replacement := f.TaskWorkflowRig.TakeReturned(t, "q", architect.Token, q, []string{receipt.ID})
	after := f.Workflow(t)
	if back := returnsOf(after, q.Run); len(back) != 1 || back[0].ID != replacement || apitest.TaskSlotIn(t, after, "q").Attempt != replacement ||
		!slices.Equal(back[0].Findings, []string{receipt.ID}) {
		t.Fatalf("the report naming Q returned Q %d times, want once with its finding: %+v", len(back), back)
	}
	requireMergedKept("Q's return", after)
}
