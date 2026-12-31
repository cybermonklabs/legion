package delivery_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func lastConclusionAt(w statusLossWindow, head string) string {
	for _, run := range slices.Backward(w.Posted()) {
		if run.Head == head {
			return run.Conclusion
		}
	}
	return "none"
}

func bringStatusBack(t *testing.T, w statusLossWindow, head string) {
	t.Helper()
	w.Exec(`update ci_commit_statuses set last_message_at=$1, last_delivery_at=$1, stream_seq=13
		where repo=$2 and head_sha=$3`, w.start.Add(150*time.Second), mergewindowtest.Repo, head)
	w.project(t, head)
}

func TestZZReviewAHeadWhoseStatusIsBackGetsItsSuccessWhileAnotherHeadStillLacksIts(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	a := w.open(t, 1, "a.txt", 90*time.Second)
	b := w.open(t, 2, "b.txt", 90*time.Second)
	w.assertPass(t, "initial", "success", []string{a, b}, nil)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.Pass()
	if got := lastConclusionAt(w, a); got == "success" {
		t.Fatalf("premise: the loss left %s at success", a)
	}
	bringStatusBack(t, w, a)
	w.Pass()
	w.Pass()
	w.Pass()
	if got := lastConclusionAt(w, a); got != "success" {
		t.Fatalf("three passes after the status of head a came back its check is %q, want success; head b, still without its status, has %q", got, lastConclusionAt(w, b))
	}
	if got := lastConclusionAt(w, b); got != "action_required" {
		t.Fatalf("the unrepaired head's check is %q, want action_required", got)
	}
}

func TestZZReviewTheBotCanStartAStagingAfterCoverageCameBack(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	head := w.open(t, 1, "required.txt", 90*time.Second)
	var last mergewindow.Evaluation
	w.Evaluator.WantsJudgement = func(string) bool { return true }
	w.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) { last = e }
	current := func(stage string) bool {
		t.Helper()
		var judgement int64
		var input, window string
		if err := w.Store.Pool.QueryRow(t.Context(), `select d.judgement, d.input, coalesce(nullif(p.pending,''),p.completed)
			from merge_window_decision_inputs d join merge_window_passes p on p.repo=d.repo where d.repo=$1`, mergewindowtest.Repo).Scan(&judgement, &input, &window); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: the window's decisions are of judgement %d, the bot's newest is %d, input current %t", stage, judgement, last.Judgement, input == window)
		return judgement == last.Judgement && input == window
	}
	w.assertPass(t, "initial", "success", []string{head}, nil)
	if !current("before the loss") {
		t.Fatal("premise: the store would refuse a staging before the loss")
	}
	beforeLoss := last.InputFingerprint
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.Pass()
	if !current("during the loss") || last.InputFingerprint == beforeLoss {
		t.Fatal("the loss did not replace the pre-loss judgement and input")
	}
	bringStatusBack(t, w, head)
	w.Pass()
	w.Pass()
	w.Pass()
	if got := lastConclusionAt(w, head); got != "success" {
		t.Fatalf("premise: the head's check is %q after coverage came back", got)
	}
	if !current("after coverage came back") {
		t.Fatal("three passes after coverage came back StartStaging's rule (d.judgement = j.judgement) still refuses each new staging")
	}
}

func TestZZReviewTheFailureStandsUntilCoverageIsBackAlsoAfterAnotherPullRequestOpens(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	lost := w.open(t, 1, "lost.txt", 90*time.Second)
	w.assertPass(t, "initial", "success", []string{lost}, nil)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.Pass()
	w.project(t, lost)
	w.Pass()
	before := lastConclusionAt(w, lost)
	w.open(t, 2, "other.txt", 150*time.Second)
	w.Pass()
	w.Pass()
	if got := lastConclusionAt(w, lost); before == "success" || got == "success" {
		t.Fatalf("the check of the head without its status was %q and is %q once another pull request opened, though coverage is not back", before, got)
	}
}
