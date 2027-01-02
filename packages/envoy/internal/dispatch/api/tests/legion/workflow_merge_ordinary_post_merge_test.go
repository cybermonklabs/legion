//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestEachRequiredPostMergePassCoversOnlyTheDeliveryItNames(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
	close := testserver.CloseRig{RouteTour: r.RouteTour, Project: core.LegionProjectOfForTest(r.Issue.Key), Issue: r.Issue.Key, Daemon: r.Daemon}
	close.ApproveVerification(t, ownCheckAfterMerge)
	r.selectPlan(t, `:::plan_task{#a workspace="worktree"}
Implement A.
:::

:::plan_task{#b workspace="worktree"}
Implement B.
:::

:::plan_task{#review-a}
Check A independently.
:::

:::plan_task{#review-b}
Check B independently.
:::

:::plan_task{#deliver-a merge_of="a"}
Deliver A.
:::

:::plan_task{#deliver-b merge_of="b"}
Deliver B.
:::
`, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "review-a", "role": "reviewer", "needs": []string{"a"}, "attests": []string{"a"}},
		map[string]any{"id": "review-b", "role": "reviewer", "needs": []string{"b"}, "attests": []string{"b"}},
		map[string]any{"id": "deliver-a", "role": "merger", "merge_of": "a"},
		map[string]any{"id": "deliver-b", "role": "merger", "merge_of": "b"})

	a, b := r.start(t, "a"), r.start(t, "b")
	aHead, bHead := r.commit(t, "a"), r.commit(t, "b")
	aPull, bPull := r.observe(t, "a", apitest.SettlementPull, aHead, ""), r.observe(t, "b", apitest.SettlementPull+1, bHead, "")
	r.report(t, a, aHead, &aPull)
	review := r.start(t, "review-a")
	r.ReportFor(t, review.attempt, review.binding, review.worker, report.Facts{Summary: "Checked A", Verdict: "pass", Commit: aHead, Body: "{}"})
	settleAuthoredCheckFixture(t, r.TaskSettlementFixture)
	aMerge := r.land(t, "a", aPull, aHead, r.start(t, "deliver-a"))
	if apitest.TaskAttemptIn(t, r.Workflow(t), b.attempt).Delivered {
		t.Fatal("A's protected write delivered B before B reported")
	}
	r.report(t, b, bHead, &bPull)
	review = r.start(t, "review-b")
	r.ReportFor(t, review.attempt, review.binding, review.worker, report.Facts{Summary: "Checked B", Verdict: "pass", Commit: bHead, Body: "{}"})
	settleAuthoredCheckFixture(t, r.TaskSettlementFixture)
	bMerge := r.land(t, "b", bPull, bHead, r.start(t, "deliver-b"))
	view := r.Workflow(t)
	if !apitest.TaskAttemptIn(t, view, a.attempt).Delivered || !apitest.TaskAttemptIn(t, view, b.attempt).Delivered {
		t.Fatal("the two protected writes did not deliver both producers")
	}
	if aMerge == bMerge || r.git(t, "merge-base", aMerge, bMerge) != aMerge {
		t.Fatalf("expected distinct protected merges with A before B, got A=%s B=%s", aMerge, bMerge)
	}
	apitest.SeedExec(t, r.Database, "observe the directional ancestry of the protected writes", `insert into commit_holds
		(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now()), ($1, $3, $2, false, now())`, ordinaryRepo, bMerge, aMerge)
	compare := func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
	}
	recordPassAt(t, r.TaskSettlementFixture, "k1", aMerge, compare)
	answer := close.Close(t, r.Daemon, uuid.NewString(), close.Revision(t))
	state := close.CloseState(t, r.Daemon)
	want := issuekit.IssueCloseCheckDelivery{Check: "k1", Repository: ordinaryRepo, PullRequest: bPull.Number, MergeCommit: bMerge}
	if answer.Code != http.StatusConflict || state.State != "open" || close.Events(t, "issue.closed") != 0 ||
		!slices.ContainsFunc(state.Blockers, func(block issuekit.IssueCloseBlocker) bool {
			return block.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(block.Checks, []issuekit.IssueCloseCheckDelivery{want})
		}) {
		t.Fatalf("B's delivery did not stay unsettled with only A's post-merge pass: Close HTTP %d, state=%+v, want pending %+v", answer.Code, state, want)
	}
	recordPassAt(t, r.TaskSettlementFixture, "k1", bMerge, compare)
	requireVerifiedCloseOnce(t, close)
}
