package delivery_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func coldEvaluator(w *statusLossWindow) {
	warm := w.Evaluator
	w.Evaluator = &mergewindow.Evaluator{Pool: warm.Pool, GitHub: w.GitHubClient(), Worker: warm.Worker,
		Repos: warm.Repos, Load: warm.Load, Clock: warm.Clock}
}

func storedByAnAnswerOnly(t *testing.T, w statusLossWindow, head string) {
	t.Helper()
	w.Exec(`update ci_commit_statuses set repository_id=0 where head_sha=$1`, head)
	w.project(t, head)
}

func TestZZReviewACopyLossWithoutRepositoryIDKeepsTheColdGitHubVerdict(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	head := w.open(t, 1, "required.txt", 90*time.Second)
	storedByAnAnswerOnly(t, w, head)
	w.assertPass(t, "initial", "success", []string{head}, nil)
	w.assertPass(t, "quiet", "", nil, []string{})
	coldEvaluator(&w)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.requireLossAt(t, head, true)
	w.assertPass(t, "cold local loss", "", nil, statusLossColdCredentials)
	w.assertPass(t, "cold local loss again", "", nil, []string{})
}

func TestZZReviewACopyRepairWithoutRepositoryIDKeepsTheColdGitHubVerdict(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	head := w.open(t, 1, "required.txt", 90*time.Second)
	storedByAnAnswerOnly(t, w, head)
	w.assertPass(t, "initial", "success", []string{head}, nil)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.assertPass(t, "local loss on the warm replica", "", nil, []string{})
	coldEvaluator(&w)
	w.Exec(`update ci_commit_statuses set last_message_at=$1, last_delivery_at=$1, newer_at=$1, stream_seq=13
		where repo=$2 and head_sha=$3`, w.start.Add(150*time.Second), mergewindowtest.Repo, head)
	w.project(t, head)
	w.requireLossAt(t, head, false)
	w.assertPass(t, "cold local repair", "", nil, statusLossColdCredentials)
	w.assertPass(t, "cold local repair again", "", nil, []string{})
}

func TestZZReviewALossOfAnOptionalStatusAloneMakesNoStagingWait(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	head := w.open(t, 1, "optional.txt", 150*time.Second)
	insertOptionalStatus(t, w, head, mergewindowtest.RepositoryID)
	var last mergewindow.Evaluation
	w.Evaluator.WantsJudgement = func(string) bool { return true }
	w.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) { last = e }
	w.assertPass(t, "initial", "success", []string{head}, nil)
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.project(t, head)
	w.Pass()
	w.Pass()
	var input string
	if err := w.Store.Pool.QueryRow(t.Context(), `select coalesce(nullif(pending,''),completed) from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&input); err != nil {
		t.Fatal(err)
	}
	var target *mergewindow.PullRequestVerdict
	for _, verdict := range last.Heads {
		if verdict.Head == head {
			for i := range verdict.PullRequests {
				if verdict.PullRequests[i].Number == 1 {
					target = &verdict.PullRequests[i]
				}
			}
		}
	}
	if target == nil || target.UnreadRequiredStatus != "" || last.InputFingerprint != input {
		t.Fatalf("after the loss of an optional status alone: verdict %+v, bot input current %t; want a verdict without a coverage wait",
			target, last.InputFingerprint == input)
	}
}
