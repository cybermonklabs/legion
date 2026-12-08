package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// countingWorker is a conflict worker over the harness's origin, the one NewHarness starts,
// counting every request it takes.
func countingWorker(t *testing.T, h *mergewindowtest.Harness) (*conflicts.Client, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	worker := conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		worker.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client()), &requests
}

// cleanWorker is a conflict worker whose method finds no conflict: it answers every question
// clean, each answer naming method, and every forward merge as carrying.
func cleanWorker(t *testing.T, method int) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/forward-merges") {
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			out := conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{}}
			for _, pair := range req.Pairs {
				out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{}})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		out := conflicts.Response{Answers: []conflicts.Answer{}}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: method})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// A completed input stands only for the build that completed it. An older release, whose method
// found P's conflict with Q clean, published P a success. The same build at the same input skips
// it, asking the worker nothing. A release of another build at the same input judges it again, once,
// and replaces the stale success; after that its passes, and another replica's of it, skip.
func TestACompletedInputStandsOnlyForItsBuild(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Approve(2, x.q)
	old := replica(h.Evaluator)
	old.Build = "legion@" + strings.Repeat("a", 40)
	old.Worker = cleanWorker(t, conflicts.MethodVersion)
	old.Pass(t.Context())
	w.require(t, "the older release", create(x.p, "success", freeTitle(1)), create(x.q, "success", freeTitle(2)))

	worker, requests := countingWorker(t, h)
	same := replica(old)
	same.Worker = worker
	same.Pass(t.Context())
	w.require(t, "the same build at the same input")
	if n := requests.Load(); n != 0 {
		t.Fatalf("the same build at its completed input sent the worker %d requests, want none", n)
	}

	next := replica(same)
	next.Build = "legion@" + strings.Repeat("b", 40)
	next.Pass(t.Context())
	w.require(t, "another build at the same input", create(x.p, "failure", "Held by #2"))
	asked, reads := requests.Load(), h.GitHub.PublicationReads()
	if asked == 0 {
		t.Fatal("another build judged the input again without asking the worker")
	}
	for step, e := range map[string]*mergewindow.Evaluator{"the new build again": next, "another replica of the new build": replica(next)} {
		e.Pass(t.Context())
		w.require(t, step)
	}
	if n := requests.Load(); n != asked {
		t.Fatalf("the new build's completed input sent the worker %d more requests, want none", n-asked)
	}
	if n := h.GitHub.PublicationReads(); n != reads {
		t.Fatalf("the new build's completed input read GitHub's check runs %d more times, want none", n-reads)
	}
}

// An answer of another method than Dispatch's (Answer.Method) is no answer: it makes no success,
// it is not kept, and the pass is not complete, so the next pass asks again.
func TestAnAnswerOfAnotherMethodPostsNoSuccess(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Approve(2, x.q)
	h.Evaluator.Worker = cleanWorker(t, conflicts.MethodVersion+1)
	h.Pass()
	w.require(t, "answers of another method", create(x.p, "failure", "Not judged: the conflict of #1 with #2"), create(x.q, "success", freeTitle(2)))

	h.Evaluator.Worker, _ = countingWorker(t, h)
	h.Clock.Advance(time.Minute)
	h.Pass()
	w.require(t, "answers of this method", create(x.p, "failure", "Held by #2"))
}

// Before the reconcile's first complete read the snapshot has no base, and the worker refuses a
// request without one. The pass asks the worker nothing, posts what it posts with the carry unread
// (Not judged: GitHub not read yet), and completes, so it is not retried until its input changes.
func TestAnUnreadBaseAsksTheWorkerNothing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	worker, requests := countingWorker(t, h)
	h.Evaluator.Worker = worker
	p, q := fmt.Sprintf("%040x", 1), fmt.Sprintf("%040x", 2)
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		s := window(pull(1, issueRank(2, "INFRA", "A"), atHead(p), approvedEarlier), pull(2, issueRank(1, "INFRA", "A"), atHead(q)))
		s.DefaultBranch, s.BaseSHA, s.Unread = "", "", "GitHub not read yet"
		return s, nil
	}
	h.Pass()
	w.require(t, "before the first read", create(p, "failure", "Not judged: GitHub not read yet"), create(q, "failure", "Not judged: GitHub not read yet"))
	if n := requests.Load(); n != 0 {
		t.Fatalf("a pass with no base sent the worker %d requests, want none", n)
	}
	var completed, retry bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select completed <> '', retry_at is not null from merge_window_passes where repo = $1`,
		mergewindowtest.Repo).Scan(&completed, &retry); err != nil || !completed || retry {
		t.Fatalf("the pass with no base recorded completed %t, a retry %t (%v); want a completed input and no retry", completed, retry, err)
	}
	h.Clock.Advance(time.Minute)
	h.Pass()
	w.require(t, "the same input again")
	if n := requests.Load(); n != 0 {
		t.Fatalf("the completed input with no base sent the worker %d requests, want none", n)
	}
}
