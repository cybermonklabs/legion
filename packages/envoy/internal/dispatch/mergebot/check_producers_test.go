package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// Check runs and commit statuses are independent producers of the same name. The window can
// admit all these heads, but the bot requires every producer of a ruleset check to succeed. The
// window's view of the head's checks merges each status with the runs of its name
// (cievents.WindowChecks.MergeStatuses), as the CI intake's view will once the record holds
// statuses, and the harness writes that view (RecordChecks).
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, run, conclusion, context, state string
		reason                                mergebot.LeftOutReason
		check                                 string
	}{
		{"lint success beside pending lint status", "lint", "success", "lint", "pending", mergebot.LeftOutCheckNotPassed, "lint"},
		{"lint success beside failed lint status", "lint", "success", "lint", "failure", mergebot.LeftOutCheckNotPassed, "lint"},
		{"skipped required run beside successful status", "lint", "skipped", "lint", "success", mergebot.LeftOutCheckNotPassed, "lint"},
		{"neutral required run beside successful status", "lint", "neutral", "lint", "success", mergebot.LeftOutCheckNotPassed, "lint"},
		{"distinct successful names remain ready", "lint", "success", "legacy", "success", "", ""},
		{"distinct pending status leaves head ready", "lint", "success", "legacy", "pending", "", ""},
		{"distinct failed status leaves head ready", "lint", "success", "legacy", "failure", "", ""},
		{"same-name successes remain ready", "lint", "success", "lint", "success", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			w := newBotWindow(t, mergebot.ModePrint)
			// lint is the ruleset's one check, which the bot requires at the head.
			w.h.Exec(`update merge_window_repositories set required_checks = $1 where repo = $2`, []string{"lint"}, mergewindowtest.Repo)
			record, err := w.h.CI.Read(t.Context(), mergewindowtest.Repo, w.head)
			if err != nil || !record.Known {
				t.Fatalf("initial CI record: known=%v, err=%v", record.Known, err)
			}
			run := func(id int64, name, conclusion string) cievidence.CheckRun {
				return cievidence.CheckRun{ID: id, Name: name, AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted,
					Conclusion: cievidence.Conclusion(conclusion)}
			}
			record.Runs = append(record.Runs, run(1002, "lint", "success"), run(1003, "pr-title", "success"), run(1004, "private-names", "success"))
			for i := range record.Runs {
				if record.Runs[i].Name == tc.run {
					record.Runs[i].Conclusion = cievidence.Conclusion(tc.conclusion)
				}
			}
			record.Generation++
			view := cievents.WindowView(record, cievents.WindowInput{Required: []string{"lint"}})
			view.MergeStatuses([]cievents.WindowStatus{{Context: tc.context, State: tc.state, CreatedAt: w.h.Clock.Now().UTC()}})
			w.h.RecordChecks(1, w.head, view)

			var snapshot mergewindow.Snapshot
			var evaluation mergewindow.Evaluation
			onEvaluation := w.h.Evaluator.OnEvaluation
			w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				snapshot, evaluation = s, e
				onEvaluation(ctx, repo, s, e)
			}
			w.h.Pass()
			w.requireHooked(t, "mixed-producer judgement", 1)
			if len(snapshot.PullRequests) != 1 || !slices.Equal(snapshot.RequiredChecks, []string{"lint"}) {
				t.Fatalf("fixture must have one head and lint alone required: %+v", snapshot)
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
			requireLeftOut(t, groups[0], mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: tc.reason, Check: tc.check})
		})
	}
}
