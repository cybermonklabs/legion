package mergewindow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMergeWindowReadyFromFacts is the window's part of c-ready (INFRA-7964's Verification). A pull
// request is ready only where every fact of R1 holds, and each case changes one fact. The git cases
// give GitHub's conflict result and the answer of Dispatch's git worker for the current main apart,
// over the harness's real worker and repository: the conflict is the git worker's answer, and
// GitHub's answer changes nothing ("Readiness facts" in spec v190).
func TestMergeWindowReadyFromFacts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	// Every fact holds: GitHub approves #1 and answers MERGEABLE, its required checks passed at its
	// head, and the git worker answers that it merges clean with the new main. The window frees it.
	t.Run("every_fact_holds", func(t *testing.T) {
		t.Parallel()
		r := newReadyFacts(t, map[string]string{"m.txt": "main\n"})
		r.read(t, mergewindow.MergeableYes)
		pr, readiness := r.pass(t)
		if g := pr.GitConflict; g == nil || g.Head != r.head || g.Base != r.main || g.Verdict != conflicts.VerdictClean {
			t.Fatalf("the pass's git answer for #1 is %+v; want clean at head %.12s and main %.12s", g, r.head, r.main)
		}
		if !readiness.Ready || readiness.Basis != "GitHub approved" {
			t.Fatalf("the window's readiness of #1 is %+v; want ready as GitHub approved", readiness)
		}
		if kind := r.kind(t); kind != mergewindow.Free || !r.freed() {
			t.Fatalf("the window judged #1 %v, freed %t; want Free", kind, r.freed())
		}
	})
	// GitHub requires a review of #1, whose every other fact holds: the window does not free it, in
	// a verdict or an admission. every_fact_holds is the control: there freed sees #1 freed.
	t.Run("review_required", func(t *testing.T) {
		t.Parallel()
		r := newReadyFacts(t, map[string]string{"m.txt": "main\n"})
		r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Approvals, p.ReviewDecision = nil, "REVIEW_REQUIRED" })
		r.read(t, mergewindow.MergeableYes)
		pr, readiness := r.pass(t)
		if o := pr.GitHubReadiness; o == nil || o.Review != "REVIEW_REQUIRED" {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want GitHub's decision REVIEW_REQUIRED", o)
		}
		if readiness.Ready || readiness.Reason != "GitHub requires a review" {
			t.Fatalf("the window's readiness of #1 is %+v; want refused as GitHub requires a review", readiness)
		}
		if r.freed() {
			t.Fatalf("the window freed #1 under GitHub's REVIEW_REQUIRED: heads %+v", r.heads())
		}
	})
	// GitHub keeps its answer on the main that a sibling's squash merge replaced: CONFLICTING, or
	// UNKNOWN where its test merge commit stays on the old main (the collector's reading of live run
	// 20270101T061747Z-7961306c2fcb-e838), each with no test merge commit at this head and main. The
	// head merges clean with the new main, and its required checks passed at the head; the rules
	// also require merge-bot and Legion merge order, the bot's and the window's own checks, neither
	// with a run at the head.
	t.Run("git_clean_github_conflicting", func(t *testing.T) {
		t.Parallel()
		for _, answer := range []string{mergewindow.MergeableConflicting, "UNKNOWN"} {
			t.Run(answer, func(t *testing.T) {
				t.Parallel()
				r := newReadyFacts(t, map[string]string{"m.txt": "main\n"})
				requireOwnChecks(r.h)
				r.read(t, answer)
				pr, readiness := r.pass(t)
				if o := pr.GitHubReadiness; o == nil || o.Conflict != answer {
					t.Fatalf("setup: GitHub's facts of #1 are %+v; want its conflict result %s", o, answer)
				}
				requireOwnChecksUnrun(t, pr)
				if g := pr.GitConflict; g == nil || g.Head != r.head || g.Base != r.main || g.Verdict != conflicts.VerdictClean {
					t.Fatalf("the pass's git answer for #1 is %+v; want clean at head %.12s and main %.12s", g, r.head, r.main)
				}
				if !readiness.Ready || readiness.Basis != "GitHub approved" {
					t.Fatalf("the window's readiness of #1, which merges clean with main %.12s, is %+v; want ready as GitHub approved",
						r.main, readiness)
				}
				if kind := r.kind(t); kind != mergewindow.Free {
					t.Fatalf("the window judged #1 %v; want Free", kind)
				}
			})
		}
	})
	// The head conflicts with the new main in git, where GitHub still answers MERGEABLE at this head and
	// main.
	t.Run("git_conflict", func(t *testing.T) {
		t.Parallel()
		r := newReadyFacts(t, map[string]string{"p.txt": "main\n"})
		r.read(t, mergewindow.MergeableYes)
		pr, readiness := r.pass(t)
		if o := pr.GitHubReadiness; o == nil || o.Conflict != mergewindow.MergeableYes {
			t.Fatalf("setup: GitHub's facts of #1 are %+v; want MERGEABLE", o)
		}
		if readiness.Ready || readiness.Reason != "git answers that #1 conflicts with main" {
			t.Fatalf("the window's readiness of #1, which conflicts with main %.12s in p.txt, is %+v; want refused on git's answer",
				r.main, readiness)
		}
	})
	// The git worker gives no answer. An unknown answer is not clean: the pull request waits, and its
	// unread fact keeps the worker's failure as its cause.
	t.Run("git_unknown", func(t *testing.T) {
		t.Parallel()
		r := newReadyFacts(t, map[string]string{"m.txt": "main\n"})
		down := httptest.NewServer(http.NotFoundHandler())
		down.Close()
		r.h.Evaluator.Worker = conflicts.NewClient(down.URL, nil)
		r.read(t, mergewindow.MergeableYes)
		_, readiness := r.pass(t)
		if readiness.Ready || readiness.Fact != mergewindow.UnreadMergeability || readiness.Cause == "" {
			t.Fatalf("the window's readiness of #1 with no answer of the git worker is %+v; want its conflict result unread, with a cause",
				readiness)
		}
		if kind := r.kind(t); kind != mergewindow.NotJudged {
			t.Fatalf("the window judged #1 %v; want NotJudged", kind)
		}
	})
}

// requireOwnChecks has the rules require merge-bot from the bot's App and Legion merge order from
// the window's, the harness's App 1, beside ci-ok.
func requireOwnChecks(h *mergewindowtest.Harness) {
	h.RequireChecks("ci-ok", checknames.MergeBotCheck, checknames.MergeOrderCheck)
	h.PinChecks(mergewindow.MergeBotApp, checknames.MergeBotCheck)
	h.PinChecks(1, checknames.MergeOrderCheck)
}

// requireOwnChecksUnrun fails unless pr's facts require merge-bot and Legion merge order and hold no
// run of either at the head.
func requireOwnChecksUnrun(t *testing.T, pr mergewindow.PullRequest) {
	t.Helper()
	o := pr.GitHubReadiness
	for _, name := range []string{checknames.MergeBotCheck, checknames.MergeOrderCheck} {
		if o.Rules == nil || !slices.Contains(o.Rules.Required, name) {
			t.Fatalf("setup: the rules of #1 do not require %s: %+v", name, o.Rules)
		}
		if o.HeadChecks == nil || slices.ContainsFunc(o.HeadChecks.Contexts, func(c mergewindow.GitHubCheckEvidence) bool { return c.Name == name }) {
			t.Fatalf("setup: #1's checks at its head are %+v; want them read, with no run of %s", o.HeadChecks, name)
		}
	}
}

// readyFacts is a harness whose pull request #1 holds every readiness fact but its conflict with
// main: an approved head that passed its required checks, on a main that a sibling's squash merge
// moved after GitHub made #1's test merge commit. It keeps the snapshot and evaluation of the
// evaluator's last pass.
type readyFacts struct {
	h                *mergewindowtest.Harness
	base, main, head string

	mu         sync.Mutex
	passes     int
	snapshot   mergewindow.Snapshot
	evaluation mergewindow.Evaluation
}

// newReadyFacts builds the harness, with the sibling's merge writing files on main.
func newReadyFacts(t *testing.T, files map[string]string) *readyFacts {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	r := &readyFacts{h: h, base: h.Origin.SHA("main")}
	r.head = h.Commit(r.base, "p edits p", map[string]string{"p.txt": "p\n"})
	h.Issue("ACME-1", "ACME", 2, "0035")
	h.Open(1, "ACME-1", r.head, "b1", "main")
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	h.Approve(1, r.head)
	h.Settle(1, r.head)
	r.main = h.Commit(r.base, "a sibling's squash merge", files)
	h.PushMain(r.base, r.main)
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.passes++
		r.snapshot, r.evaluation = s, e
	}
	return r
}

// read has GitHub answer mergeable for #1 and reads GitHub's facts at the current main.
func (r *readyFacts) read(t *testing.T, mergeable string) {
	t.Helper()
	r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergeable })
	r.h.Reconcile()
}

// pass runs one pass of the evaluator and answers #1 as that pass's snapshot holds it, with the
// window's readiness of it in that snapshot.
func (r *readyFacts) pass(t *testing.T) (mergewindow.PullRequest, mergewindow.Readiness) {
	t.Helper()
	r.h.Pass()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passes == 0 {
		t.Fatal("the evaluator judged no pass")
	}
	s := r.snapshot
	if s.BaseSHA != r.main {
		t.Fatalf("setup: the pass judged main at %.12s; want the sibling's merge %.12s", s.BaseSHA, r.main)
	}
	for _, pr := range s.PullRequests {
		if pr.Number == 1 {
			if pr.Head != r.head {
				t.Fatalf("setup: the pass judged #1 at %.12s; want %.12s", pr.Head, r.head)
			}
			return pr, mergewindow.WindowReadiness(pr, s.BaseSHA, s.Producer, s.Admission)
		}
	}
	t.Fatalf("the pass's snapshot holds no #1: %+v", s.PullRequests)
	return mergewindow.PullRequest{}, mergewindow.Readiness{}
}

// kind is the window's verdict of #1 in the last pass.
// freed is whether the last pass frees #1 at its head, in a verdict or an admission. A pull request
// that the window judges at no head is not freed.
func (r *readyFacts) freed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.evaluation.Heads {
		for _, v := range h.PullRequests {
			if v.Number == 1 && h.Head == r.head && v.Kind == mergewindow.Free {
				return true
			}
		}
	}
	return slices.ContainsFunc(r.evaluation.Admissions, func(a mergewindow.Admission) bool {
		return a.Number == 1 && a.Head == r.head && a.Kind == mergewindow.Free
	})
}

func (r *readyFacts) heads() []mergewindow.HeadVerdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.evaluation.Heads
}

func (r *readyFacts) kind(t *testing.T) mergewindow.VerdictKind {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.evaluation.Heads {
		for _, v := range h.PullRequests {
			if v.Number == 1 && h.Head == r.head {
				return v.Kind
			}
		}
	}
	t.Fatalf("the last pass judged no #1 at %.12s: %+v", r.head, r.evaluation.Heads)
	return 0
}
