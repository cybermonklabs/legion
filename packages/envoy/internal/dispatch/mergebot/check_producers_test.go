package mergebot_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			storetest.RequireDatabaseInCI(t)
			w := newBotWindow(t, mergebot.ModePrint)
			// ci-ok is a bot readiness fact, not a required window check after cutover.
			w.h.Exec(`update merge_window_repositories set required_checks = $1 where repo = $2`, []string{"lint"}, mergewindowtest.Repo)
			state, present, err := w.h.CI.Head(t.Context(), "o", "r", "1", w.head)
			if err != nil || !present {
				t.Fatalf("initial CI record: present=%v, err=%v", present, err)
			}
			state.Number = "1"
			state.Checks["lint"] = cistore.Check{Name: "lint", CheckRunID: 2, Status: "completed", Conclusion: "success"}
			state.Checks["pr-title"] = cistore.Check{Name: "pr-title", CheckRunID: 3, Status: "completed", Conclusion: "success"}
			state.Checks["private-names"] = cistore.Check{Name: "private-names", CheckRunID: 4, Status: "completed", Conclusion: "success"}
			run := state.Checks[tc.run]
			run.Conclusion = tc.conclusion
			state.Checks[tc.run] = run
			state.Statuses = map[string]cistore.Status{tc.context: {
				Context: tc.context, State: tc.state, CreatedAt: w.h.Clock.Now().UTC().Format(time.RFC3339Nano),
			}}
			state.Generation++
			body, err := json.Marshal(cistore.SummaryOf(state))
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			w.h.Deliver(payload)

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
			requireLeftOut(t, groups[0], mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: tc.reason, Check: tc.check})
		})
	}
}
