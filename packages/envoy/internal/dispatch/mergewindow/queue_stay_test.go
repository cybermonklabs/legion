package mergewindow_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// queuedTitle is the title of a head whose pull request n is in the merge queue.
func queuedTitle(n int) string { return fmt.Sprintf("In the merge queue: #%d lands", n) }

const mergeGroupTitle = "Merge group: the queued pull requests land"

// stay is a pair (newPair) with P queued by a read of GitHub's queue and its head given the
// queued success, and Q approved at its head: Q is ready, ranks above P and conflicts with it, so
// P judged out of the queue is held by Q. run is P's published run.
type stay struct {
	*pair
	run mergewindowtest.PostedCheckRun
}

// newStay builds a stay. With alias, pull request #3, of a P3 issue, is opened at P's own head,
// approved and settled there, so P's check is the check of two pull requests.
func newStay(t *testing.T, alias bool) *stay {
	t.Helper()
	x := newPair(t)
	h := x.h
	if alias {
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Open(3, "ACME-3", x.p, "b3", "main")
		h.Approve(3, x.p)
		h.Settle(3, x.p)
	}
	h.Enqueue(1)
	h.Approve(2, x.q)
	h.Pass()
	s := &stay{pair: x}
	for _, p := range x.w.since() {
		if p.Head == x.p && p.Method == http.MethodPost {
			s.run = p
		}
	}
	if s.run.Conclusion != "success" || s.run.Title != queuedTitle(1) {
		t.Fatalf("P's head was given %+v, want the queued success", s.run)
	}
	return s
}

// failQueueRead runs a complete reconcile pass whose read of the merge queue GitHub refuses.
func (s *stay) failQueueRead(t *testing.T) {
	t.Helper()
	s.h.GitHub.FailQueueReads(1)
	if err := s.h.TryReconcile(); err == nil {
		t.Fatal("the reconcile pass read a merge queue GitHub refused to answer")
	}
}

// published is the run merge_window_verdicts holds for head, and whether it holds one.
func published(t *testing.T, h *mergewindowtest.Harness, head string) (conclusion, title string, id int64, ok bool) {
	t.Helper()
	err := h.Store.Pool.QueryRow(t.Context(), `select conclusion, title, check_run_id from merge_window_verdicts where repo = $1 and head_sha = $2`,
		mergewindowtest.Repo, head).Scan(&conclusion, &title, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", 0, false
	}
	if err != nil {
		t.Fatalf("read the run published at %s: %v", head, err)
	}
	return conclusion, title, id, true
}

// requireKept fails the test unless the writes since the last read are exactly one patch of P's
// published run plus extra, and that run is still published at P's head with its conclusion and
// title.
func (s *stay) requireKept(t *testing.T, step string, extra ...write) {
	t.Helper()
	got := s.w.require(t, step, append([]write{patch(s.p)}, extra...)...)
	for _, p := range got {
		if p.Head == s.p && p.ID != s.run.ID {
			t.Fatalf("%s: patched run %d, want P's published run %d", step, p.ID, s.run.ID)
		}
	}
	if conclusion, title, id, ok := published(t, s.h, s.p); !ok || conclusion != "success" || title != queuedTitle(1) || id != s.run.ID {
		t.Fatalf("%s: P's head holds %q %q run %d (%t), want run %d, success, %q", step, conclusion, title, id, ok, s.run.ID, queuedTitle(1))
	}
}

// A queued request's check stays successful for its stay, and Dispatch posts no new success while
// a fact is unread. A read of the queue that fails, or answers an entry with no pull request, says
// nothing of whether P left the queue: where the last read found P queued at this very head, and
// no queue move is recorded since, P's head keeps the run published at it, with no new run of
// either conclusion, until a read says where P is. Nothing else is kept: a pending move, another
// head, a retarget, and a head with no run published are judged as any pull request whose queue
// place is unread.
func TestAQueuedRequestKeepsItsPublishedSuccessWhileTheQueueIsUnread(t *testing.T) {
	requireDatabaseInCI(t)
	t.Run("a failed queue read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read", create(s.q, "failure", "Not judged: the state of #1"))
	})
	t.Run("an incomplete queue read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.h.GitHub.HideQueuePulls()
		s.h.Reconcile()
		s.h.Pass()
		s.requireKept(t, "after a read whose entry names no pull request", create(s.q, "failure", "Not judged: the state of #1"))
	})
	// Another request's queue move asks for a refresh, and the refresh's read of the queue fails:
	// every queued row's queue place is then unread, P's too, though no move of P is recorded.
	t.Run("a refresh another request's move asked for fails", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		other := s.h.Commit(s.base, "r adds a file", map[string]string{"r.txt": "r\n"})
		s.h.Issue("ACME-3", "ACME", 3, "A")
		s.h.Open(3, "ACME-3", other, "b3", "main")
		s.h.GitHub.FailQueueReads(1)
		if err := s.h.TryQueue(3, true); err == nil {
			t.Fatal("the refresh read a merge queue GitHub refused to answer")
		}
		s.h.Pass()
		s.requireKept(t, "after the failed refresh", create(s.q, "failure", "Not judged: the state of #1"))
	})
	t.Run("an alias at the queued head", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, true)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read, with #3 unqueued at P's head", create(s.q, "failure", "Not judged: the state of #1"))
	})
	t.Run("a queued upper layer whose stack targets the default branch", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		lower := h.Commit(x.base, "lower layer", map[string]string{"lower.txt": "lower\n"})
		h.Issue("ACME-3", "ACME", 3, "Z")
		h.Open(3, "ACME-3", lower, "b3", "main")
		h.Stack(3, 7, "main")
		x.p = h.Commit(lower, "p edits s", map[string]string{"s.txt": "p\n"})
		h.Push(1, x.p)
		h.Retarget(1, "b3")
		h.Stack(1, 7, "main")
		h.Approve(1, x.p)
		h.Settle(1, x.p)
		h.Enqueue(3)
		h.Enqueue(1)
		h.Approve(2, x.q)
		h.Pass()
		_, _, id, ok := published(t, h, x.p)
		if !ok {
			t.Fatal("the admitted upper layer never got a check")
		}
		s := &stay{pair: x, run: mergewindowtest.PostedCheckRun{ID: id}}
		x.w.since()
		s.failQueueRead(t)
		h.Pass()
		conclusion, title, currentID, ok := published(t, h, x.p)
		if !ok || conclusion != "success" || title != queuedTitle(1) || currentID != id {
			t.Fatalf("a failed queue read replaced the upper layer's run %d with %d (%s: %s)", id, currentID, conclusion, title)
		}
		found := false
		for _, p := range x.w.since() {
			if p.Head == x.p && p.Method == http.MethodPatch && p.ID == id {
				found = true
			}
		}
		if !found {
			t.Fatal("the published check did not explain the unread queue place")
		}
		// The signed base-edit event can arrive after another event carrying the new base.
		h.Deliver(map[string]any{
			"kind": "pr", "action": "ready_for_review", "number": "1", "head_sha": x.p,
			"head_ref": "b1", "base_ref": "main", "head_repo": mergewindowtest.Repo,
			"issue_key": "ACME-1", "stack_read": "true", "draft": "false",
		})
		h.Pass()
		if _, _, changedID, _ := published(t, h, x.p); changedID == id {
			t.Fatalf("the first event at the new base kept the old queued run %d", id)
		}
		h.Retarget(1, "main")
		h.Pass()
		if _, _, changedID, _ := published(t, h, x.p); changedID == id {
			t.Fatalf("retarget to main kept the admitted stack's old run %d", id)
		}
	})
	t.Run("the read recovers and the request is still queued", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read", create(s.q, "failure", "Not judged: the state of #1"))
		s.h.Reconcile()
		s.h.Pass()
		s.requireKept(t, "after a read that finds P queued", create(s.q, "failure", "Held by #1"))
	})
	t.Run("a read says the request left the queue", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read", create(s.q, "failure", "Not judged: the state of #1"))
		s.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Queued = false })
		s.h.Reconcile()
		s.h.Pass()
		s.w.require(t, "after a read that finds P out of the queue", create(s.p, "failure", "Held by #2"), create(s.q, "success", freeTitle(2)))
	})
	// A head no success was published at keeps nothing, and gets no new run of either conclusion.
	t.Run("no success published at the head", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		group := x.h.Enqueue(1)
		x.h.Approve(2, x.q)
		s := &stay{pair: x}
		s.failQueueRead(t)
		x.h.Pass()
		x.w.require(t, "the first pass, the queue unread", create(x.q, "failure", "Not judged: the state of #1"), create(group, "success", mergeGroupTitle))
		if _, _, _, ok := published(t, x.h, x.p); ok {
			t.Fatal("a run was published at P's head")
		}
	})
	// P's queue place is P's only basis of readiness, and it is unread: P holds nothing, and R,
	// which P held while P's place was read, is not judged rather than held or free.
	t.Run("the kept success lends no readiness", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		h := x.h
		r := h.Commit(x.base, "r edits s", map[string]string{"s.txt": "r\n"})
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Open(3, "ACME-3", r, "b3", "main")
		h.Approve(3, r)
		h.Settle(3, r)
		h.Enqueue(1)
		h.Dismiss(1)
		h.Pass()
		s := &stay{pair: x}
		for _, p := range x.w.since() {
			if p.Head == x.p && p.Method == http.MethodPost {
				s.run = p
			}
		}
		if conclusion, title, _, _ := published(t, h, r); conclusion != "failure" || title != "Held by #1" {
			t.Fatalf("R's head holds %q %q while P is queued, want failure Held by #1", conclusion, title)
		}
		s.failQueueRead(t)
		h.Pass()
		got := x.w.require(t, "after the failed read", patch(x.p), create(r, "failure", "Not judged: the state of #1"))
		for _, p := range got {
			if p.Head == x.p && p.ID != s.run.ID {
				t.Fatalf("patched run %d at P's head, want %d", p.ID, s.run.ID)
			}
		}
	})
	// A patch of the kept run that GitHub refuses never turns into a new run while the queue is
	// unread: a refusal keeps the run and patches it again, and a run GitHub says is gone leaves the
	// head with none.
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run("a refused patch: "+http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			s := newStay(t, false)
			s.failQueueRead(t)
			attempts := s.h.GitHub.Attempts()
			s.h.GitHub.RefuseWrites(http.MethodPatch, status, 1)
			s.h.Pass()
			s.w.require(t, "the refused patch", create(s.q, "failure", "Not judged: the state of #1"))
			if n := s.h.GitHub.Attempts() - attempts; n != 2 {
				t.Fatalf("%d writes reached GitHub, want the refused patch and Q's check", n)
			}
			s.h.Clock.Advance(time.Minute)
			s.h.Pass()
			if status == http.StatusNotFound {
				s.w.require(t, "the next pass, with P's run gone")
				if _, _, _, ok := published(t, s.h, s.p); ok {
					t.Fatal("a run is still published at P's head after GitHub said it is gone")
				}
				return
			}
			s.requireKept(t, "the next pass")
		})
	}
	// Controls: each history is one the kept success must not reach.
	t.Run("control: a signed dequeue after the failed read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		// The dequeue is recorded as a queue move; the refresh it asks for waits out the failed
		// read's delay, so the move stays unanswered.
		s.h.Dequeue(1)
		s.h.Pass()
		s.w.require(t, "after the dequeue", create(s.p, "failure", "Held by #2"), create(s.q, "failure", "Not judged: the state of #1"))
	})
	t.Run("control: a push to the queued request", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		p2 := s.h.Commit(s.p, "p edits s again", map[string]string{"s.txt": "p2\n"})
		s.h.Push(1, p2)
		s.h.Settle(1, p2)
		s.h.Pass()
		s.w.require(t, "after the push", create(p2, "failure", "Held by #2"), create(s.q, "failure", "Not judged: the state of #1"))
	})
	t.Run("control: a retarget of the queued request", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Retarget(1, "feature")
		s.h.Pass()
		s.w.require(t, "after the retarget", create(s.p, "failure", "Not judged: the stack of #1"), create(s.q, "failure", "Not judged: the state of #1"))
	})
}
