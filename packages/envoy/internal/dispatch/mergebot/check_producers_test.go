package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// Check runs and commit statuses are independent producers of the same name. The window can
// admit all these heads, but the bot requires every producer of a readiness check to succeed.
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, run, conclusion, context, state string
		reason                                mergebot.LeftOutReason
		check                                 string
	}{
		{"ci-ok success beside pending ci-ok status", "ci-ok", "success", "ci-ok", "pending", mergebot.LeftOutCIOKNotPassed, ""},
		{"ci-ok success beside failed ci-ok status", "ci-ok", "success", "ci-ok", "failure", mergebot.LeftOutCIOKNotPassed, ""},
		{"skipped required run beside successful status", "lint", "skipped", "lint", "success", mergebot.LeftOutCheckNotPassed, "lint"},
		{"neutral required run beside successful status", "lint", "neutral", "lint", "success", mergebot.LeftOutCheckNotPassed, "lint"},
		{"distinct successful names remain ready", "lint", "success", "legacy", "success", "", ""},
		{"distinct pending status leaves head ready", "lint", "success", "legacy", "pending", "", ""},
		{"distinct failed status leaves head ready", "lint", "success", "legacy", "failure", "", ""},
		{"same-name successes remain ready", "ci-ok", "success", "ci-ok", "success", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			w := newBotWindow(t, mergebot.ModePrint)
			// ci-ok is a bot readiness fact, not a required window check after cutover.
			w.h.Exec(`update merge_window_repositories set required_checks = $1 where repo = $2`, []string{"lint"}, mergewindowtest.Repo)
			key := delivery.CIHeadOf(mergewindowtest.Repo, w.head)
			held, err := w.h.CI.Head(t.Context(), w.h.Store.Pool, key)
			if err != nil || !held.Held {
				t.Fatalf("initial CI record: held=%v, err=%v", held.Held, err)
			}
			checks := slices.DeleteFunc(slices.Clone(held.Checks), func(check delivery.CopiedCheck) bool { return check.Name == "lint" })
			checks = append(checks, delivery.CopiedCheck{CheckRun: cievidence.CheckRun{AppID: 15368, Name: "lint", ID: 2, Status: "completed", Conclusion: "success"}})
			revision, at := held.Revision+1, w.h.Clock.Now().UTC()
			for i := range checks {
				if checks[i].Name == tc.run {
					checks[i].Conclusion = cievidence.Conclusion(tc.conclusion)
				}
				checks[i].Seq = uint64(revision)
				checks[i].Read = &cievidence.ReadPoint{Boundary: uint64(held.Revision), ReadAt: at}
			}
			if _, err := delivery.NewCIRevisions(nil, w.h.Store.Pool, nil, nil, nil).
				WithMergeWindow([]string{mergewindowtest.Repo}, mergewindow.ApprovalCheck{}).
				Apply(t.Context(), delivery.CIHeadRevision{
					Head: key, Revision: revision, RevisionAt: at, Settled: true, Complete: true, Checks: checks,
					Statuses: []delivery.CopiedStatus{{Status: cievidence.Status{Context: tc.context, State: cievidence.StatusState(tc.state), CreatedAt: at}}},
				}); err != nil {
				t.Fatalf("apply intake's copied revision of the head: %v", err)
			}

			var snapshot mergewindow.Snapshot
			var evaluation mergewindow.Evaluation
			onEvaluation := w.h.Evaluator.OnEvaluation
			w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				snapshot, evaluation = s, e
				onEvaluation(ctx, repo, s, e)
			}
			w.h.Pass()
			w.requireHooked(t, "mixed-producer judgement", 1)
			if len(snapshot.PullRequests) != 1 || slices.Contains(snapshot.RequiredChecks, mergebot.CIOKCheck) {
				t.Fatalf("fixture must have one head and ci-ok outside the required set: %+v", snapshot)
			}
			if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
				t.Fatalf("the window must admit this head so the bot's strict rule is tested: %+v", evaluation.Admissions)
			}
			pr := snapshot.PullRequests[0]
			w.bot.Step(t.Context())
			groups := w.groups(t)
			if len(groups) != 1 {
				t.Fatalf("recorded groups = %+v, want one", groups)
			}
			if tc.reason == "" {
				if !slices.Equal(botMembers(groups[0]), []int{1}) || len(groups[0].LeftOut) != 0 {
					t.Fatalf("successful producers must leave #1 ready: %+v", groups[0])
				}
				return
			}
			requireLeftOut(t, groups[0], mergebot.LeftOut{Number: 1, Rank: pr.Rank, Reason: tc.reason, Check: tc.check})
		})
	}
}
