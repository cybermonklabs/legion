package mergewindow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func queuedTitle(n int) string { return fmt.Sprintf("In the merge queue: #%d lands", n) }

const mergeGroupTitle = "Merge group: the queued pull requests land"

type stay struct {
	*pair
	run mergewindowtest.PostedCheckRun
}

func newStay(t *testing.T, alias bool) *stay {
	t.Helper()
	x := newPair(t)
	x.h.Evaluator.FactWait = -1
	h := x.h
	if alias {
		h.Issue("ACME-3", "ACME", 3, "0040")
		h.Open(3, "ACME-3", x.p, "b3", "main")
		h.Approve(3, x.p)
		h.Settle(3, x.p)
	}
	h.Enqueue(1)
	h.Approve(2, x.q)
	h.Pass()
	s := &stay{pair: x}
	var q mergewindowtest.PostedCheckRun
	for _, p := range x.w.since() {
		if p.Head == x.p && p.Method == http.MethodPost {
			s.run = p
		}
		if p.Head == x.q && p.Method == http.MethodPost {
			q = p
		}
	}
	if s.run.Conclusion != "success" || s.run.Title != queuedTitle(1) {
		t.Fatalf("P's head was given %+v, want the queued success", s.run)
	}
	if q.Conclusion != "success" || q.Title != freeTitle(2) {
		t.Fatalf("Q's head was given %+v, want %q: P's queue place holds nobody, and P ranks below Q", q, freeTitle(2))
	}
	return s
}

func (s *stay) failQueueRead(t *testing.T) {
	t.Helper()
	s.h.GitHub.FailQueueReads(1)
	if err := s.h.TryReconcile(); err == nil {
		t.Fatal("the reconcile pass read a merge queue GitHub refused to answer")
	}
}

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

func TestAQueuedRequestKeepsItsPublishedSuccessWhileTheQueueIsUnread(t *testing.T) {
	requireDatabaseInCI(t)
	t.Run("a failed queue read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read")
	})
	t.Run("an incomplete queue read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.h.GitHub.HideQueuePulls()
		s.h.Reconcile()
		s.h.Pass()
		s.requireKept(t, "after a read whose entry names no pull request")
	})
	t.Run("a refresh another request's move asked for fails", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		other := s.h.Commit(s.base, "r adds a file", map[string]string{"r.txt": "r\n"})
		s.h.Issue("ACME-3", "ACME", 3, "0040")
		s.h.Open(3, "ACME-3", other, "b3", "main")
		s.h.GitHub.FailQueueReads(1)
		if err := s.h.TryQueue(3, true); err == nil {
			t.Fatal("the refresh read a merge queue GitHub refused to answer")
		}
		s.h.Pass()
		s.requireKept(t, "after the failed refresh")
	})
	t.Run("an alias at the queued head", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, true)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read, with #3 unqueued at P's head")
	})
	t.Run("a queued upper layer whose stack targets the default branch", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		h := x.h
		lower := h.Commit(x.base, "lower layer", map[string]string{"lower.txt": "lower\n"})
		h.Issue("ACME-3", "ACME", 3, "0049")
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
		s.requireKept(t, "after the failed read")
		s.h.Reconcile()
		s.h.Pass()
		s.requireKept(t, "after a read that finds P queued")
	})
	t.Run("a read says the request left the queue", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Pass()
		s.requireKept(t, "after the failed read")
		s.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Queued = false })
		s.h.Reconcile()
		s.h.Pass()
		s.w.require(t, "after a read that finds P out of the queue", create(s.p, "failure", "Held by #2"))
	})
	// With no run published at P's head, the head waits the bound of a head with no run, so this
	// case keeps that bound (TestAQueuedHeadWithNoRunGetsANotJudgedRunAtTheBound has the run at it).
	t.Run("no success published at the head, before the bound", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		group := x.h.Enqueue(1)
		x.h.Approve(2, x.q)
		s := &stay{pair: x}
		s.failQueueRead(t)
		x.h.Pass()
		x.w.require(t, "the first pass, the queue unread", create(x.q, "success", freeTitle(2)), create(group, "success", mergeGroupTitle))
		if _, _, _, ok := published(t, x.h, x.p); ok {
			t.Fatal("a run was published at P's head")
		}
	})
	t.Run("the kept success lends no readiness", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		h := x.h
		r := h.Commit(x.base, "r edits s", map[string]string{"s.txt": "r\n"})
		h.Issue("ACME-3", "ACME", 3, "0040")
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
		got := x.w.require(t, "after the failed read", patch(x.p), create(r, "action_required", "Not judged: #3 waits for whether #1 holds it; the queue of #1"))
		for _, p := range got {
			if p.Head == x.p && p.ID != s.run.ID {
				t.Fatalf("patched run %d at P's head, want %d", p.ID, s.run.ID)
			}
		}
	})
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run("a refused patch: "+http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			s := newStay(t, false)
			s.failQueueRead(t)
			attempts := s.h.GitHub.Attempts()
			s.h.GitHub.RefuseWrites(http.MethodPatch, status, 1)
			s.h.Pass()
			s.w.require(t, "the refused queue-stay patch")
			if n := s.h.GitHub.Attempts() - attempts; n != 1 {
				t.Fatalf("%d writes reached GitHub, want P's refused patch alone", n)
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
	t.Run("control: a signed dequeue after the failed read", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Dequeue(1)
		s.h.Pass()
		s.w.require(t, "after the dequeue", create(s.p, "failure", "Held by #2"))
	})
	t.Run("control: a push to the queued request", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		p2 := s.h.Commit(s.p, "p edits s again", map[string]string{"s.txt": "p2\n"})
		s.h.Push(1, p2)
		s.h.Settle(1, p2)
		s.h.Pass()
		s.w.require(t, "after the push", create(p2, "failure", "Held by #2"))
	})
	t.Run("control: a retarget of the queued request", func(t *testing.T) {
		t.Parallel()
		s := newStay(t, false)
		s.failQueueRead(t)
		s.h.Retarget(1, "feature")
		s.h.Pass()
		s.w.require(t, "after the retarget", create(s.p, "action_required", "Not judged: #1 waits for its stack"))
	})
}

func TestAQueueStayReplacesALegacyUnreadSuccessUntilTheQueueIsRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPairWith(t, "p.txt", true)
	h := x.h
	h.Evaluator.FactWait = -1
	h.Enqueue(1)
	h.Pass()
	old := requireLatestPublication(t, h, x.p, "success", queuedTitle(1))
	old.Method = http.MethodPatch
	old.Title = "Could not judge, holds nothing: GitHub not read since " + h.Clock.Now().UTC().Format(time.RFC3339)
	h.GitHub.LandLatePatch(old)
	h.Exec(`update merge_window_verdicts set title = $3 where repo = $1 and head_sha = $2`, mergewindowtest.Repo, x.p, old.Title)

	s := &stay{pair: x}
	s.failQueueRead(t)
	h.Pass()
	unread := requireUnreadPublication(t, h, x.p, "queue")
	if unread.ID <= old.ID {
		t.Fatalf("queue stay kept legacy run %d, want a new run after %d", unread.ID, old.ID)
	}

	h.Reconcile()
	h.Pass()
	queued := requireLatestPublication(t, h, x.p, "success", queuedTitle(1))
	if queued.ID <= unread.ID {
		t.Fatalf("a complete queue read kept run %d, want a new run after %d", queued.ID, unread.ID)
	}
}

func TestAQueueStayReplacesALegacyUnreadSuccessAfterALostTitleResponse(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, tc := range []struct {
		name, file, conclusion string
	}{
		{name: "the queue is the only unread fact", file: "p.txt", conclusion: "action_required"},
		{name: "the other pull request is a confirmed holder", file: "s.txt", conclusion: "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newPairWith(t, tc.file, true)
			h := x.h
			h.Evaluator.FactWait = -1
			h.Enqueue(1)
			h.Approve(2, x.q)
			h.Pass()
			old := requireLatestPublication(t, h, x.p, "success", queuedTitle(1))
			landLegacyUnreadPatch(t, h, old)
			if conclusion, title, id, ok := published(t, h, x.p); !ok || conclusion != "success" || title != queuedTitle(1) || id != old.ID {
				t.Fatalf("after the lost response the journal holds %s %q run %d (present %t), want the earlier queued publication", conclusion, title, id, ok)
			}
			(&stay{pair: x}).failQueueRead(t)
			reads := h.GitHub.PublicationReads()
			h.Pass()
			if h.GitHub.PublicationReads() <= reads {
				t.Fatal("the replacement publisher did not observe the lost patch")
			}
			var replacement mergewindowtest.PostedCheckRun
			if tc.conclusion == "action_required" {
				replacement = requireUnreadPublication(t, h, x.p, "queue")
			} else {
				replacement = requireLatestPublication(t, h, x.p, "failure", "Held by #2")
			}
			if replacement.ID <= old.ID {
				t.Fatalf("queue stay kept legacy run %d, want a new %s after %d", replacement.ID, tc.conclusion, old.ID)
			}
		})
	}
}

func landLegacyUnreadPatch(t *testing.T, h *mergewindowtest.Harness, run mergewindowtest.PostedCheckRun) {
	t.Helper()
	run.Method = http.MethodPatch
	run.Title = "Could not judge, holds nothing: GitHub not read since " + h.Clock.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	h.GitHub.LandLatePatch(run)
	requireLatestPublication(t, h, run.Head, "success", run.Title)
	tag := h.Exec(`insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved)
		values ('installation:1', $1, $2, $3, true)`, h.Clock.Now().Add(-time.Minute), mergewindowtest.Repo, run.Head)
	if tag.RowsAffected() != 1 {
		t.Fatalf("the lost output patch left %d outstanding intents, want one", tag.RowsAffected())
	}
}

func TestAnUnreadPublicationCannotSettleALowerLayerUnderTheQueueCap(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, tc := range []struct {
		name        string
		conclusion  string
		title       string
		lost        bool
		unconfirmed bool
	}{
		{name: "genuine queued success"},
		{name: "unconfirmed queued success", unconfirmed: true},
		{name: "recorded legacy unread failure", conclusion: "failure", title: "Not judged: the checks of #1"},
		{name: "recorded confirmed hold", conclusion: "failure", title: "Held by #7"},
		{name: "recorded legacy unread success", conclusion: "success", title: "Could not judge, holds nothing: GitHub not read since 2026-12-20T10:29:59Z"},
		{name: "legacy unread success after a lost patch response", lost: true},
		{name: "recorded unread settlement", conclusion: "action_required", title: "Not judged: the checks of #1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Evaluator.FactWait = -1
			h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
			var err error
			h.Evaluator.QueueCaps, err = mergewindow.ParseQueueCaps("o/r=2", []string{mergewindowtest.Repo})
			if err != nil {
				t.Fatal(err)
			}
			base := h.Origin.SHA("main")
			lower := h.Commit(base, "lower adds a file", map[string]string{"lower.txt": "lower\n"})
			upper := h.Commit(lower, "upper adds another file", map[string]string{"upper.txt": "upper\n"})
			h.Issue("ACME-1", "ACME", 1, "0020")
			h.Issue("ACME-2", "ACME", 1, "0010")
			h.Open(1, "ACME-1", lower, "b1", "main")
			h.Stack(1, 7, "main")
			h.Approve(1, lower)
			h.Settle(1, lower)
			h.Enqueue(1)
			h.Pass()
			queued := requireLatestPublication(t, h, lower, "success", queuedTitle(1))
			if tc.lost {
				landLegacyUnreadPatch(t, h, queued)
			} else if tc.title != "" {
				old := queued
				old.Method = http.MethodPatch
				old.Conclusion, old.Title = tc.conclusion, tc.title
				h.GitHub.LandLatePatch(old)
				requireLatestPublication(t, h, lower, tc.conclusion, tc.title)
				if n := h.Exec(`update merge_window_verdicts set conclusion = $3, title = $4
					where repo = $1 and head_sha = $2`,
					mergewindowtest.Repo, lower, tc.conclusion, tc.title).RowsAffected(); n != 1 {
					t.Fatalf("seeded %d previous settlements, want one", n)
				}
			}

			if tc.unconfirmed {
				if n := h.Exec(`update merge_window_verdicts set confirmed = false where repo = $1 and head_sha = $2`,
					mergewindowtest.Repo, lower).RowsAffected(); n != 1 {
					t.Fatalf("marked %d prior successful publications unconfirmed, want one", n)
				}
			}

			h.Open(2, "ACME-2", upper, "b2", "b1")
			h.Stack(2, 7, "main")
			h.Approve(2, upper)
			h.Settle(2, upper)
			h.MoveUnread(1, false)
			var snapshot mergewindow.Snapshot
			h.Evaluator.OnEvaluation = func(_ context.Context, _ string, input mergewindow.Snapshot, _ mergewindow.Evaluation) {
				snapshot = input
			}
			h.Pass()
			if snapshot.QueueCap != 2 || snapshot.QueueUnread != "" || len(snapshot.Queue) != 1 || snapshot.Queue[0].Number != 1 ||
				!slices.ContainsFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool {
					return p.Number == 1 && p.Head == lower && mergewindow.QueuePlaceUnread(p)
				}) {
				t.Fatalf("expected one free queue place and #1 awaiting a read of its move, got cap %d, queue %+v, queue unread %q, pull requests %+v",
					snapshot.QueueCap, snapshot.Queue, snapshot.QueueUnread, snapshot.PullRequests)
			}
			upperRun, ok := h.GitHub.LatestCheckRun(upper)
			if !ok || upperRun.Status != "completed" {
				t.Fatalf("the upper layer's latest publication = %+v (present %t), want a completed settlement", upperRun, ok)
			}
			if tc.title != "" || tc.lost || tc.unconfirmed {
				if upperRun.Conclusion != "failure" && upperRun.Conclusion != "action_required" {
					t.Fatalf("the upper layer did not wait with one free queue place and no confirmed pass below it: %+v", upperRun)
				}
				lowerRun, present := h.GitHub.LatestCheckRun(lower)
				if !present || lowerRun.Conclusion == "success" && strings.HasPrefix(lowerRun.Title, "Could not judge, holds nothing:") {
					t.Fatalf("the lower layer still shows the prior unread success: %+v (present %t)", lowerRun, present)
				}
			} else {
				if upperRun.Conclusion != "success" {
					t.Fatalf("the upper layer's settled lower layer should leave it the free queue place: %+v", upperRun)
				}
				if latest := requireLatestPublication(t, h, lower, "success", queuedTitle(1)); latest.ID != queued.ID {
					t.Fatalf("the genuine queued success was replaced: old=%+v latest=%+v", queued, latest)
				}
			}
		})
	}
}
