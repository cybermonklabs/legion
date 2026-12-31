package delivery_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func insertOptionalStatus(t *testing.T, w statusLossWindow, head string, id int64) {
	t.Helper()
	w.Exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id,
		state, created_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1,$2,$3,'optional/status',900,'success',$4,$4,$4,$4,12,101,'optional-status')`,
		mergewindowtest.Repo, id, head, w.start.Add(90*time.Second))
	w.project(t, head)
}

func TestAnOptionalStatusWithoutRepositoryIdentityDoesNotHideRequiredStatusLoss(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	head := w.open(t, 1, "required.txt", 90*time.Second)
	insertOptionalStatus(t, w, head, 0)
	w.assertPass(t, "initial", "success", []string{head}, nil)
	w.assertPass(t, "quiet", "", nil, []string{})
	warm := w.Evaluator
	w.Evaluator = &mergewindow.Evaluator{Pool: warm.Pool, GitHub: w.GitHubClient(), Worker: warm.Worker,
		Repos: warm.Repos, Load: warm.Load, Clock: warm.Clock}
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.assertPass(t, "cold loss", "action_required", []string{head},
		slices.Concat(statusLossColdCredentials, []string{"POST /repos/o/r/check-runs"}))
	w.assertPass(t, "repeat loss", "", nil, []string{})
}

func TestAHeadWhoseOnlyLostStatusIsOptionalDoesNotHideAnotherHeadsLoss(t *testing.T) {
	t.Parallel()
	w := newStatusLossWindow(t)
	lost := w.open(t, 1, "required.txt", 90*time.Second)
	kept := w.open(t, 2, "optional.txt", 150*time.Second)
	insertOptionalStatus(t, w, kept, mergewindowtest.RepositoryID)
	w.assertPass(t, "initial", "success", []string{lost, kept}, nil)
	w.assertPass(t, "quiet", "", nil, []string{})
	w.watch(t, 2*time.Minute, 202, 12, 1)
	w.project(t, kept)
	w.assertPass(t, "loss", "action_required", []string{lost}, []string{"POST /repos/o/r/check-runs"})
	w.assertPass(t, "repeat loss", "", nil, []string{})
}
