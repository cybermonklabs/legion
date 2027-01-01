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

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func cleanWorker(t *testing.T, method int) *conflicts.Client {
	t.Helper()
	return methodWorker(t, method, method)
}

// methodWorker answers every question clean: by baseMethod the questions of each head's conflict
// with main (baseRequest), and by method the rest.
func methodWorker(t *testing.T, baseMethod, method int) *conflicts.Client {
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
		answered := method
		if baseRequest(req) {
			answered = baseMethod
		}
		out := conflicts.Response{Answers: []conflicts.Answer{}}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: answered})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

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

func TestAnAnswerOfAnotherMethodPostsNoSuccess(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("of two pull requests", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		h, w := x.h, x.w
		h.Approve(2, x.q)
		h.Evaluator.Worker = methodWorker(t, conflicts.MethodVersion, conflicts.MethodVersion+1)
		h.Pass()
		w.require(t, "answers of another method", create(x.p, "action_required", "Not judged: #1 waits for its conflict with #2"), create(x.q, "success", freeTitle(2)))

		h.Evaluator.Worker, _ = countingWorker(t, h)
		h.Clock.Advance(time.Minute)
		h.Pass()
		w.require(t, "answers of this method", create(x.p, "failure", "Held by #2"))
	})
	// The git worker's answer of a head's conflict with main by another method is no answer: the
	// pull request waits for it, and neither posts a success.
	t.Run("of a head's conflict with main", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		h, w := x.h, x.w
		h.Approve(2, x.q)
		h.Evaluator.Worker = cleanWorker(t, conflicts.MethodVersion+1)
		h.Pass()
		for _, p := range w.since() {
			if p.Conclusion == "success" {
				t.Fatalf("answers of another method posted the success %+v, want none", p)
			}
		}
		if run, ok := h.GitHub.LatestCheckRun(x.q); !ok || !strings.HasPrefix(run.Title, "Not judged: #2 waits for the git worker's conflict result") {
			t.Fatalf("answers of another method: #2's check run is %+v (posted %t), want Not judged on the git worker's conflict result", run, ok)
		}

		h.Evaluator.Worker, _ = countingWorker(t, h)
		h.Clock.Advance(time.Minute)
		h.Pass()
		if run, ok := h.GitHub.LatestCheckRun(x.q); !ok || run.Conclusion != "success" || run.Title != freeTitle(2) {
			t.Fatalf("answers of this method: #2's check run is %+v (posted %t), want success %q", run, ok, freeTitle(2))
		}
		if run, ok := h.GitHub.LatestCheckRun(x.p); !ok || run.Conclusion != "failure" || run.Title != "Held by #2" {
			t.Fatalf("answers of this method: #1's check run is %+v (posted %t), want failure %q", run, ok, "Held by #2")
		}
	})
}

// request without one. The pass asks the worker nothing even if it holds an approval observation,
// posts Not judged: GitHub not read yet, and completes without retrying until its input changes.
func TestAnUnreadBaseAsksTheWorkerNothing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	w := &writes{h: h}
	worker, requests := countingWorker(t, h)
	h.Evaluator.Worker = worker
	p, q := fmt.Sprintf("%040x", 1), fmt.Sprintf("%040x", 2)
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		s := window(pull(1, issueAt("INFRA", 30), atHead(p)), pull(2, issueAt("INFRA", 20), atHead(q)))
		s.DefaultBranch, s.BaseSHA, s.Unread = "", "", "GitHub not read yet"
		return s, nil
	}
	h.Pass()
	w.require(t, "before the first read", create(p, "action_required", "Not judged: #1 waits for a complete read of GitHub"), create(q, "action_required", "Not judged: #2 waits for a complete read of GitHub"))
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
