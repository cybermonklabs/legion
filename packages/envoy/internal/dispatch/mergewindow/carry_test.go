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
		name  string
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
		x.approvedConflictingAt("alice", h1)
		h2 := mergeWithEdits(t, x.h.Origin, x.work, h1, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main, resolving s5", h1, x.base)
		x.h.Push(1, h2)
		x.h.Settle(1, h2)
		x.ready(h2, h1)
	})

	for _, row := range []struct {
		name      string
		settle    func(x *laterHead, later string)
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

	t.Run("GitHub's code-owner decision changes after a push", func(t *testing.T) {
		t.Parallel()
		x := newLaterHead(t)
		x.h.RequireCodeOwnerReview()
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

	t.Run("an approval that GitHub dismissed", func(t *testing.T) {
		t.Parallel()
		x := newLaterHead(t)
		x.h.RequireCodeOwnerReview()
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
		name          string
		ends          func(x *laterHead, later string)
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

type laterHead struct {
	t                *testing.T
	h                *mergewindowtest.Harness
	work, main, base string
	forwardMerges    *atomic.Int64
}

func newLaterHead(t *testing.T) *laterHead {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	x := &laterHead{t: t, h: h, work: h.Work(), main: h.Origin.SHA("main"), forwardMerges: watchForwardMerges(t, h)}
	x.base = h.Commit(x.main, "main edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	h.PushMain(x.main, x.base)
	h.Issue("ACME-1", "ACME", 2, "A")
	return x
}

func (x *laterHead) approvedAt(reviewer, approved string) {
	x.t.Helper()
	x.h.Open(1, "ACME-1", approved, "b1", "main")
	x.h.ApproveAs(1, reviewer, approved)
	x.h.Settle(1, approved)
	x.ready(approved, approved)
}

// approvedConflictingAt has reviewer approve approved, a head whose edit conflicts with main's:
// the git worker answers that conflict, and the window posts it.
func (x *laterHead) approvedConflictingAt(reviewer, approved string) {
	x.t.Helper()
	x.h.Open(1, "ACME-1", approved, "b1", "main")
	x.h.ApproveAs(1, reviewer, approved)
	x.h.Settle(1, approved)
	if run := x.judged(approved); !strings.HasPrefix(run.Title, "#1 conflicts with main") {
		x.t.Fatalf("at %s, whose edit conflicts with main's, the window posted %+v; want the git worker's conflict", approved[:7], run)
	}
}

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

func (x *laterHead) ready(head, approved string) {
	x.t.Helper()
	run := x.judged(head)
	if run.Conclusion != "success" || !strings.Contains(run.Summary, "; GitHub approved)") {
		x.t.Fatalf("after the local vote at %s, the window posted %+v at %s; want #1 free and approved by GitHub", approved[:7], run, head[:7])
	}
}

func (x *laterHead) notReady(head, readiness string) {
	x.t.Helper()
	run := x.judged(head)
	if !strings.Contains(run.Summary, "#1 (") || !strings.Contains(run.Summary, "; "+readiness+")") || strings.Contains(run.Summary, "; GitHub approved)") {
		x.t.Fatalf("at %s the window posted %+v, want #1 %q", head[:7], run, readiness)
	}
}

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
			if got := mergewindow.WindowReadiness(p, x.base, s.Producer, s.Admission); got.Ready || got.Reason != reason {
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
