package mergewindow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GitHub can report approval at a later head without a new local vote. The
// window then uses the new head's own check rollup. Changes to the paths or a
// dismissal can change GitHub's decision without changing the local approval.
// None of these cases asks the conflict worker to merge the base forward.
func TestApprovalCountsAtEveryLaterHead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// later makes the later head from x's approved head, approved.
		later func(x *laterHead, approved string) string
	}{
		{"an ordinary commit", func(x *laterHead, approved string) string {
			return x.h.Commit(approved, "an ordinary commit", map[string]string{"after.txt": "after\n"})
		}},
		{"a clean merge of the base", func(x *laterHead, approved string) string {
			return mergeOn(x.t, x.h.Origin, x.work, approved, x.base, "merge main")
		}},
		{"a merge of the base that adds an edit", func(x *laterHead, approved string) string {
			clean := mergeOn(x.t, x.h.Origin, x.work, approved, x.base, "merge main")
			return mergeWithEdits(x.t, x.h.Origin, x.work, clean, map[string]string{"edit.txt": "an edit the merge adds\n"}, "merge main, with an edit", approved, x.base)
		}},
		{"a merge of three parents", func(x *laterHead, approved string) string {
			clean := mergeOn(x.t, x.h.Origin, x.work, approved, x.base, "merge main")
			return mergeWithEdits(x.t, x.h.Origin, x.work, clean, nil, "merge main and its parent", approved, x.base, x.main)
		}},
		{"a merge of a branch other than the base", func(x *laterHead, approved string) string {
			other := x.h.Commit(x.main, "another branch", map[string]string{"other.txt": "other\n"})
			return mergeOn(x.t, x.h.Origin, x.work, approved, other, "merge another branch")
		}},
		{"a force push that replaces the approved head", func(x *laterHead, _ string) string {
			return x.h.Commit(x.main, "edit q5 otherwise", map[string]string{"q.txt": body("q", map[int]string{5: "q5 rewritten"})})
		}},
	} {
		t.Run("after "+row.name, func(t *testing.T) {
			t.Parallel()
			x := newLaterHead(t)
			h1 := x.h.Commit(x.main, "edit q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
			x.approvedAt("alice", h1)
			h2 := row.later(x, h1)
			x.h.Push(1, h2)
			x.h.Settle(1, h2)
			x.ready(h2, h1)
		})
	}

	t.Run("after a merge of the base that resolved a conflict", func(t *testing.T) {
		t.Parallel()
		x := newLaterHead(t)
		h1 := x.h.Commit(x.main, "edit s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
		x.approvedAt("alice", h1)
		h2 := mergeWithEdits(t, x.h.Origin, x.work, h1, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main, resolving s5", h1, x.base)
		x.h.Push(1, h2)
		x.h.Settle(1, h2)
		x.ready(h2, h1)
	})

	for _, row := range []struct {
		name string
		// settle settles the later head's checks, or leaves them as they are.
		settle func(x *laterHead, later string)
		// readiness is the later head's readiness from its own observed rollup.
		readiness string
	}{
		{"a required check still running", func(x *laterHead, later string) {
			x.h.CI.Running(later, "ci-ok")
			x.h.SettleAsRecorded(1, later)
		}, "not ready: the required check ci-ok is still running"},
		{"a required check with no run", func(x *laterHead, later string) {
			x.h.CI.Lacks(later, "ci-ok")
			x.h.SettleAsRecorded(1, later)
		}, "not ready: the required check ci-ok has no run from App 15368"},
		{"a required check failed", func(x *laterHead, later string) {
			x.h.Settle(1, later, "ci-ok")
		}, "not ready: the required check ci-ok has no passing run"},
		{"no record of the checks", func(*laterHead, string) {}, "the required checks of #1 not read"},
	} {
		t.Run(row.name+" at the later head", func(t *testing.T) {
			t.Parallel()
			x := newLaterHead(t)
			h1 := x.h.Commit(x.main, "edit q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
			x.approvedAt("alice", h1)
			h2 := x.h.Commit(h1, "an ordinary commit", map[string]string{"after.txt": "after\n"})
			x.h.Push(1, h2)
			row.settle(x, h2)
			x.notReady(h2, row.readiness)
		})
	}

	t.Run("a code owner's approval counts for that owner's paths", func(t *testing.T) {
		t.Parallel()
		x := newLaterHead(t)
		x.h.RequireCodeOwnerReview("skills/ @sjawhar\ndocs/ @bob\n")
		h1 := x.h.Commit(x.main, "edit a skill", map[string]string{"skills/x/SKILL.md": "a skill\n"})
		x.approvedAt("sjawhar", h1)
		h2 := x.h.Commit(h1, "edit the skill again", map[string]string{"skills/x/SKILL.md": "a skill, edited\n"})
		x.h.Push(1, h2)
		x.h.Settle(1, h2)
		x.ready(h2, h1)
		h3 := x.h.Commit(h2, "add a document", map[string]string{"docs/y.md": "a document\n"})
		x.h.Push(1, h3)
		x.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.ReviewDecision = "REVIEW_REQUIRED" })
		x.h.Settle(1, h3)
		x.reviewDenial(h3, "GitHub requires a review")
		x.h.ApproveAs(1, "bob", h3)
		x.ready(h3, h3)
	})

	// A local approval still stands after GitHub dismisses the owner's approval.
	t.Run("an approval that GitHub dismissed", func(t *testing.T) {
		t.Parallel()
		x := newLaterHead(t)
		x.h.RequireCodeOwnerReview("skills/ @sjawhar\n")
		h1 := x.h.Commit(x.main, "edit a skill", map[string]string{"skills/x/SKILL.md": "a skill\n"})
		x.h.Open(1, "ACME-1", h1, "b1", "main")
		x.h.ApproveAs(1, "alice", h1)
		x.h.ApproveAs(1, "sjawhar", h1)
		x.h.Settle(1, h1)
		x.ready(h1, h1)
		h2 := x.h.Commit(h1, "an ordinary commit", map[string]string{"after.txt": "after\n"})
		x.h.Push(1, h2)
		x.h.Settle(1, h2)
		x.ready(h2, h1)
		x.h.DismissOf(1, "sjawhar")
		x.reviewDenial(h2, "GitHub requires a review")
	})

	for _, row := range []struct {
		name string
		// ends ends the request for changes at the later head.
		ends func(x *laterHead, later string)
		// approvedLater is whether the readiness then names the later head's approval, the
		// reviewer's own, in place of the approved head's.
		approvedLater bool
	}{
		{"its reviewer approves", func(x *laterHead, later string) { x.h.ApproveAs(1, "bob", later) }, true},
		{"GitHub dismisses it", func(x *laterHead, _ string) {
			x.h.DismissOf(1, "bob")
			x.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.ReviewDecision = "APPROVED" })
		}, false},
	} {
		t.Run("a request for changes stands across pushes until "+row.name, func(t *testing.T) {
			t.Parallel()
			x := newLaterHead(t)
			h1 := x.h.Commit(x.main, "edit q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
			x.h.Open(1, "ACME-1", h1, "b1", "main")
			x.h.ApproveAs(1, "alice", h1)
			x.h.RequestChanges(1, "bob", h1)
			x.h.Settle(1, h1)
			x.reviewDenial(h1, "GitHub reports changes requested")
			h2 := x.h.Commit(h1, "an ordinary commit", map[string]string{"after.txt": "after\n"})
			x.h.Push(1, h2)
			x.h.Settle(1, h2)
			x.reviewDenial(h2, "GitHub reports changes requested")
			row.ends(x, h2)
			approved := h1
			if row.approvedLater {
				approved = h2
			}
			x.ready(h2, approved)
		})
	}
}

// laterHead is one case of TestApprovalCountsAtEveryLaterHead: a harness whose window judges pull
// request #1 of issue ACME-1, and the commits its cases start from. main is the origin's main,
// where #1 branches; base is the default branch's later head, which edits s5 and which the harness
// has pushed. work is the harness's worktree, and forwardMerges counts each forward-merge request
// the window sent the conflict worker.
type laterHead struct {
	t                *testing.T
	h                *mergewindowtest.Harness
	work, main, base string
	forwardMerges    *atomic.Int64
}

func newLaterHead(t *testing.T) *laterHead {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	x := &laterHead{t: t, h: h, work: h.Work(), main: h.Origin.SHA("main"), forwardMerges: watchForwardMerges(t, h)}
	x.base = h.Commit(x.main, "main edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	h.PushMain(x.main, x.base)
	h.Issue("ACME-1", "ACME", 2, "A")
	return x
}

// approvedAt opens #1 at approved, has reviewer approve it there and settles its checks there,
// where it is then ready.
func (x *laterHead) approvedAt(reviewer, approved string) {
	x.t.Helper()
	x.h.Open(1, "ACME-1", approved, "b1", "main")
	x.h.ApproveAs(1, reviewer, approved)
	x.h.Settle(1, approved)
	x.ready(approved, approved)
}

// judged reconciles, runs a pass and answers the window's latest check run at head, which the
// pass must have posted with no forward-merge request.
func (x *laterHead) judged(head string) mergewindowtest.PostedCheckRun {
	x.t.Helper()
	x.h.Reconcile()
	x.h.Pass()
	run, ok := x.h.GitHub.LatestCheckRun(head)
	if !ok {
		x.t.Fatalf("the window posted no check run at %s", head[:7])
	}
	if n := x.forwardMerges.Load(); n != 0 {
		x.t.Fatalf("the window sent the conflict worker %d forward-merge requests, want none: %+v", n, run)
	}
	return run
}

// ready requires that GitHub conferred approval at head without a new local vote.
func (x *laterHead) ready(head, approved string) {
	x.t.Helper()
	run := x.judged(head)
	if run.Conclusion != "success" || !strings.Contains(run.Summary, "; GitHub approved)") {
		x.t.Fatalf("after the local vote at %s, the window posted %+v at %s; want #1 free and approved by GitHub", approved[:7], run, head[:7])
	}
}

// notReady requires #1's readiness at head to be readiness.
func (x *laterHead) notReady(head, readiness string) {
	x.t.Helper()
	run := x.judged(head)
	if !strings.Contains(run.Summary, "#1 (") || !strings.Contains(run.Summary, "; "+readiness+")") || strings.Contains(run.Summary, "; GitHub approved)") {
		x.t.Fatalf("at %s the window posted %+v, want #1 %q", head[:7], run, readiness)
	}
}

// A GitHub review denial is not a native publication subject. Check both the refusal
// and the absence of a new publication without substituting the older stored vote.
func (x *laterHead) reviewDenial(head, reason string) {
	x.t.Helper()
	x.h.Reconcile()
	s, err := x.h.Evaluator.PassSnapshot(x.t.Context(), mergewindowtest.Repo, x.h.Clock.Now())
	if err != nil {
		x.t.Fatal(err)
	}
	saw := false
	for _, p := range s.PullRequests {
		if p.Number == 1 && p.Head == head {
			saw = true
			if got := mergewindow.WindowReadiness(p, x.base, s.Producer); got.Ready || got.Reason != reason {
				x.t.Fatalf("readiness at %s = %+v, want %q", head, got, reason)
			}
		}
	}
	if !saw {
		x.t.Fatalf("snapshot omitted #1 at %s", head)
	}
	before := len(x.h.Posted())
	x.h.Pass()
	if len(x.h.Posted()) != before || x.forwardMerges.Load() != 0 {
		x.t.Fatalf("a review-denied pull request triggered a new publication or a forward merge: %v", x.h.Posted()[before:])
	}
}

// watchForwardMerges puts a stand-in before h's conflict worker that answers each request from the
// real worker, and answers the count of the forward-merge requests among them.
func watchForwardMerges(t *testing.T, h *mergewindowtest.Harness) *atomic.Int64 {
	t.Helper()
	worker := h.Evaluator.Worker
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var answer any
		var err error
		switch r.URL.Path {
		case "/v1/forward-merges":
			asked.Add(1)
			var req conflicts.ForwardMergeRequest
			if err = json.NewDecoder(r.Body).Decode(&req); err == nil {
				answer, err = worker.ForwardMerges(r.Context(), req)
			}
		case "/v1/conflicts":
			var req conflicts.Request
			if err = json.NewDecoder(r.Body).Decode(&req); err == nil {
				answer, err = worker.Conflicts(r.Context(), req)
			}
		default:
			t.Errorf("unexpected worker path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	return &asked
}
