package mergewindow_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// headOf is pull request #n's head in these tests' snapshots.
func headOf(n int) string { return fmt.Sprintf("h%d", n) }

// pull is open pull request #n at rank r: head h<n> on branch b<n>, based on main in no stack,
// approved at its head, its facts and its checks read there with nothing failed; change edits it.
func pull(n int, r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
	p := mergewindow.PullRequest{
		Number: n, Head: headOf(n), FactsHead: headOf(n), HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: headOf(n)}}, ChecksHead: headOf(n),
		StackKnown: true, Rank: r,
	}
	for _, c := range change {
		c(&p)
	}
	return p
}

// approvedEarlier moves a pull request's approval to an older commit no forward merge carries.
func approvedEarlier(p *mergewindow.PullRequest) {
	p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: "older"}}
}

// queued puts a pull request in the merge queue with no approval.
func queued(p *mergewindow.PullRequest) { p.Queued = true; p.Approvals = nil }

// atHead moves a pull request to head, its facts and its checks with it.
func atHead(head string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		for i := range p.Approvals {
			if p.Approvals[i].Commit == p.Head {
				p.Approvals[i].Commit = head
			}
		}
		p.Head, p.FactsHead, p.ChecksHead = head, head, head
	}
}

// layerOf makes a pull request a layer of stack number based on branch base, with trunk main.
func layerOf(number int, base string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.BaseRef = base
		p.Stack = &mergewindow.StackPlace{Number: number, Trunk: "main"}
	}
}

// window is a snapshot of acme/widgets, whose rules require ci-ok, holding prs.
func window(prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	return mergewindow.Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
}

// edge says landing the head change adds a conflict to the head protected.
type edge struct{ change, protected string }

// answer is the conflict worker's answer to every question Needed asks of s: a conflict in
// s.txt for each question an edge names, by its head and its protected head, and clean
// otherwise. A question Needed does not ask gets no answer, so a verdict that needs one it
// did not ask is Not judged.
func answer(s mergewindow.Snapshot, edges ...edge) mergewindow.Answers {
	a := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		verdict, files := conflicts.VerdictClean, []string{}
		if slices.Contains(edges, edge{q.Head, q.Protected}) {
			verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	return a
}

// conflictEdges is an edge each way between a and b.
func conflictEdges(a, b string) []edge { return []edge{{a, b}, {b, a}} }

// verdictOf is pull request #n's verdict and its head's, failing the test where n has none.
func verdictOf(t *testing.T, verdicts []mergewindow.HeadVerdict, n int) (mergewindow.HeadVerdict, mergewindow.PullRequestVerdict) {
	t.Helper()
	for _, h := range verdicts {
		for _, p := range h.PullRequests {
			if p.Number == n && p.Kind != mergewindow.MergeGroup {
				return h, p
			}
		}
	}
	t.Fatalf("no verdict of #%d among %+v", n, verdicts)
	return mergewindow.HeadVerdict{}, mergewindow.PullRequestVerdict{}
}

// holders is the numbers of v's holders.
func holders(v mergewindow.PullRequestVerdict) []int {
	var numbers []int
	for _, h := range v.Holders {
		numbers = append(numbers, h.Number)
	}
	return numbers
}

// requireKind fails the test unless #n's verdict is kind, held by exactly holding where it is
// held, and its head's title is title (unchecked when empty).
func requireKind(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, kind mergewindow.VerdictKind, title string, holding ...int) {
	t.Helper()
	head, v := verdictOf(t, verdicts, n)
	if v.Kind != kind || !slices.Equal(holders(v), holding) || title != "" && head.Title != title {
		t.Fatalf("#%d = kind %d held by %v, head %s %q; want kind %d held by %v, title %q\nsummary:\n%s", n, v.Kind, holders(v), head.Conclusion, head.Title, kind, holding, title, head.Summary)
	}
	wantConclusion := "success"
	if slices.ContainsFunc(head.PullRequests, func(p mergewindow.PullRequestVerdict) bool {
		return p.Kind == mergewindow.Held || p.Kind == mergewindow.NotJudged
	}) {
		wantConclusion = "failure"
	}
	if head.Conclusion != wantConclusion {
		t.Fatalf("head %s conclusion %q, want %q", head.Head, head.Conclusion, wantConclusion)
	}
}

func TestWindowHoldsOnlyConflictsAboveIt(t *testing.T) {
	t.Parallel()
	p := pull(1, issueRank(2, "INFRA", "M"))
	for _, row := range []struct {
		name  string
		other mergewindow.PullRequest
		kind  mergewindow.VerdictKind
		held  []int
	}{
		{"a ready P1 holds it", pull(2, issueRank(1, "INFRA", "Z")), mergewindow.Held, []int{2}},
		{"a ready P3 does not", pull(2, issueRank(3, "INFRA", "A")), mergewindow.Free, nil},
		{"a ready P2 below it on the board does not", pull(2, issueRank(2, "INFRA", "N")), mergewindow.Free, nil},
		{"a P1 approved only at an older head does not", pull(2, issueRank(1, "INFRA", "Z"), approvedEarlier), mergewindow.Free, nil},
		{"a ready P2 of another project does not", pull(2, issueRank(2, "LINUX", "A")), mergewindow.Free, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(p, row.other)
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...))
			title := "No ready pull request of higher delivery rank conflicts with #1"
			if row.kind == mergewindow.Held {
				title = "Held by #2"
			}
			requireKind(t, verdicts, 1, row.kind, title, row.held...)
		})
	}
	t.Run("the lower one of one project is held by it", func(t *testing.T) {
		s := window(p, pull(2, issueRank(2, "INFRA", "N")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #1", 1)
	})
	t.Run("ranked below everything, it conflicts with nothing", func(t *testing.T) {
		s := window(pull(1, noIssue), pull(2, issueRank(0, "INFRA", "A")), pull(3, issueRank(1, "LINUX", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s))
		requireKind(t, verdicts, 1, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #1")
	})
}

func TestQueuedPullRequestLands(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	t.Run("a queued pull request keeps its success when a conflicting higher one turns ready", func(t *testing.T) {
		p := pull(1, issueRank(2, "INFRA", "M"), queued)
		before := window(p, pull(2, issueRank(0, "INFRA", "A"), approvedEarlier))
		requireKind(t, mergewindow.Evaluate(before, answer(before, conflicting...)), 1, mergewindow.Queued, "In the merge queue: #1 lands")
		after := window(p, pull(2, issueRank(0, "INFRA", "A")))
		requireKind(t, mergewindow.Evaluate(after, answer(after, conflicting...)), 1, mergewindow.Queued, "In the merge queue: #1 lands")
	})
	t.Run("a queued pull request holds a lower one", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M")), pull(2, issueRank(1, "INFRA", "A"), queued))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("a queue place not read is no queue place", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M"), queued, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }), pull(2, issueRank(0, "INFRA", "A")))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
	})
}

func TestStackJudgedByWhatItLands(t *testing.T) {
	t.Parallel()
	l1Head, l2Head, qHead := headOf(1), headOf(2), headOf(3)
	q := pull(3, issueRank(2, "INFRA", "M"))
	t.Run("the upper layer's own change", func(t *testing.T) {
		s := window(pull(1, issueRank(1, "INFRA", "A"), layerOf(7, "main")), pull(2, issueRank(3, "INFRA", "A"), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l2Head, qHead}))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Free, "")
	})
	t.Run("a lower layer the merge lands", func(t *testing.T) {
		s := window(pull(1, issueRank(3, "INFRA", "A"), layerOf(7, "main")), pull(2, issueRank(1, "INFRA", "A"), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead}))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	t.Run("two layers of one stack hold nothing against each other", func(t *testing.T) {
		s := window(pull(1, issueRank(1, "INFRA", "A"), layerOf(7, "main")), pull(2, issueRank(3, "INFRA", "A"), layerOf(7, "b1")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(l1Head, l2Head)...))
		requireKind(t, verdicts, 1, mergewindow.Free, "")
		requireKind(t, verdicts, 2, mergewindow.Free, "")
	})
	t.Run("a bottom layer with no stack fact", func(t *testing.T) {
		l1 := pull(1, issueRank(3, "INFRA", "A"), func(p *mergewindow.PullRequest) { p.StackKnown = false })
		l2 := pull(2, issueRank(1, "INFRA", "A"), layerOf(7, "b1"))
		s := window(l1, l2, q)
		verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(l1Head, l2Head), edge{l1Head, qHead})...))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	t.Run("a chain that reaches no open pull request is broken", func(t *testing.T) {
		s := window(pull(2, issueRank(1, "INFRA", "A"), layerOf(7, "gone")), q)
		requireKind(t, mergewindow.Evaluate(s, answer(s)), 2, mergewindow.NotJudged, "Not judged: the stack of #2")
	})
	// L2 is a layer of stack 3 on L1's branch, and L1's events carry no stack: the evaluator
	// learns the landing run from L2's base branch alone, and L1's change, which L2's merge
	// lands, holds L2.
	t.Run("through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t)
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("INFRA-3", "INFRA", 3, "A")
		h.Issue("INFRA-1", "INFRA", 1, "A")
		h.Issue("INFRA-2", "INFRA", 2, "A")
		h.Open(1, "INFRA-3", l1, "l1", "main")
		h.Settle(1, l1)
		h.Open(2, "INFRA-1", l2, "l2", "l1")
		h.Stack(2, 3, "main")
		h.Approve(2, l2)
		h.Settle(2, l2)
		h.Open(3, "INFRA-2", q, "b3", "main")
		h.Approve(3, q)
		h.Settle(3, q)
		h.Pass()
		// Q, below L2, would add a conflict to L2's head, which holds L1's change: L2 holds Q.
		got := w.require(t, "the stack's top layer", create(l2, "failure", "Held by #3"), create(q, "failure", "Held by #2"))
		for _, p := range got {
			if p.Head == l2 && !strings.Contains(p.Summary, "lands #1") {
				t.Fatalf("L2's summary %q names no layer #1", p.Summary)
			}
		}
	})
	// A fork's pull request #1 has a head branch named as L1's, and a lower number: the chain of
	// L2 steps onto L1, never onto the fork, so L1's change, which L2's merge lands, holds L2.
	t.Run("a fork's branch of a layer's name is no layer", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t)
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		f := h.Commit(base, "a fork adds a file", map[string]string{"f.txt": "f\n"})
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("INFRA-3", "INFRA", 3, "A")
		h.Issue("INFRA-4", "INFRA", 3, "B")
		h.Issue("INFRA-1", "INFRA", 1, "A")
		h.Issue("INFRA-2", "INFRA", 2, "A")
		h.OpenFrom(1, "INFRA-3", f, "l1", "main", "someone/r")
		h.Approve(1, f)
		h.Settle(1, f)
		h.Open(2, "INFRA-4", l1, "l1", "main")
		h.Settle(2, l1)
		h.Open(3, "INFRA-1", l2, "l2", "l1")
		h.Stack(3, 3, "main")
		h.Approve(3, l2)
		h.Settle(3, l2)
		h.Open(4, "INFRA-2", q, "b4", "main")
		h.Approve(4, q)
		h.Settle(4, q)
		h.Pass()
		got := w.require(t, "a fork beside a stack", create(f, "success", freeTitle(1)), create(l2, "failure", "Held by #4"), create(q, "failure", "Held by #3"))
		for _, p := range got {
			if p.Head == l2 && !strings.Contains(p.Summary, "lands #2") {
				t.Fatalf("L2's summary %q names no layer #2", p.Summary)
			}
		}
	})
}

// snapshotOf builds a snapshot of acme/widgets read at readAt, through BuildSnapshot at now, of
// prs, with the issues INFRA-1 (P1) and INFRA-2 (P2) and INFRA-3 (P3).
func snapshotOf(readAt, now time.Time, prs ...mergewindow.SnapshotPullRequest) mergewindow.Snapshot {
	p := func(n int) *int { return &n }
	return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{
		Repo: "acme/widgets", ReadAt: &readAt, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"},
		PullRequests: prs,
		Issues: map[string]mergewindow.IssueFacts{
			"INFRA-1": {Project: "INFRA", Rank: "A", Priority: p(1)},
			"INFRA-2": {Project: "INFRA", Rank: "B", Priority: p(2)},
			"INFRA-3": {Project: "INFRA", Rank: "C", Priority: p(3)},
		},
	}, now)
}

// linked is pull request #n as the snapshot input holds it, linked to issue ("" for none), with
// the link read at checked (nil for never).
func linked(n int, issue string, checked *time.Time, change ...func(*mergewindow.PullRequest)) mergewindow.SnapshotPullRequest {
	return mergewindow.SnapshotPullRequest{PullRequest: pull(n, mergewindow.DeliveryRank{}, change...), IssueKey: issue, CheckedAt: checked}
}

func TestUnreadRankPostsNoSuccess(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	fresh, read := now.Add(-time.Minute), now.Add(-time.Hour)
	conflicting := conflictEdges(headOf(1), headOf(2))
	for _, row := range []struct {
		name   string
		readAt time.Time
		p, q   mergewindow.SnapshotPullRequest
		edges  []edge
		kind   mergewindow.VerdictKind
		title  string
	}{
		{"its issue unread", fresh, linked(1, "", nil), linked(2, "INFRA-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1"},
		{"its issue read as none", fresh, linked(1, "", &read), linked(2, "INFRA-3", &read), conflicting, mergewindow.Held, "Held by #2"},
		{"its issue unread and nothing it conflicts with", fresh, linked(1, "", nil), linked(2, "INFRA-1", &read), nil, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #1"},
		{"the holder's issue unread", fresh, linked(1, "INFRA-2", &read), linked(2, "", nil), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #2"},
		{"an issue Dispatch does not hold", fresh, linked(1, "INFRA-404", &read), linked(2, "INFRA-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1"},
		{"GitHub not read for 16 minutes", now.Add(-16 * time.Minute), linked(1, "INFRA-2", &read), linked(2, "INFRA-1", &read), nil, mergewindow.NotJudged, "Not judged: GitHub not read since 2026-11-29T11:44:00Z"},
		{"the holder's checks unread", fresh, linked(1, "INFRA-2", &read), linked(2, "INFRA-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), conflicting, mergewindow.NotJudged, "Not judged: the state of #2"},
		{"the holder's checks unread and no conflict", fresh, linked(1, "INFRA-2", &read), linked(2, "INFRA-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), nil, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #1"},
		{"its stack unread", fresh, linked(1, "INFRA-2", &read, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "INFRA-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the stack of #1"},
		{"its stack unread and queued", fresh, linked(1, "INFRA-2", &read, queued, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "INFRA-1", &read), conflicting, mergewindow.Queued, "In the merge queue: #1 lands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := snapshotOf(row.readAt, now, row.p, row.q)
			requireKind(t, mergewindow.Evaluate(s, answer(s, row.edges...)), 1, row.kind, row.title, map[bool][]int{true: {2}}[row.kind == mergewindow.Held]...)
		})
	}
	t.Run("a missing answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "INFRA-2", &read), linked(2, "INFRA-1", &read))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: the conflict of #1 with #2")
	})
	t.Run("an error answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "INFRA-2", &read), linked(2, "INFRA-1", &read))
		a := answer(s)
		for key, v := range a {
			v.Verdict, v.Error = conflicts.VerdictError, "the stack is not up to date"
			a[key] = v
		}
		requireKind(t, mergewindow.Evaluate(s, a), 1, mergewindow.NotJudged, "Not judged: the conflict of #1 with #2")
	})
	// Q is approved at its head and no settlement of it arrives: its failed checks come from the
	// CI record alone, and a record that cannot be read, or is absent, is no clean record.
	t.Run("through the reconcile", func(t *testing.T) {
		reconciled := func(t *testing.T, pFile string) *pair {
			x := newPairWith(t, pFile, false)
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: x.p, HeadRef: "b1", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: x.p}}})
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: x.q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "bob", Commit: x.q}}})
			return x
		}
		notJudged := "Not judged: the state of #2"
		t.Run("a record that cannot be read, then one, then one gone, then a settlement", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Refuse(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "a refused read", create(x.p, "failure", notJudged), create(x.q, "success", freeTitle(2)))
			x.h.CI.Failed(x.q)
			x.h.Reconcile()
			x.h.Pass()
			// Q's own run is patched at each step: its summary names its readiness, read or not.
			x.w.require(t, "a record with nothing failed", create(x.p, "failure", "Held by #2"), patch(x.q))
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "the record expired", create(x.p, "failure", notJudged), patch(x.q))
			x.h.Settle(2, x.q)
			x.h.Pass()
			x.w.require(t, "a settlement", create(x.p, "failure", "Held by #2"), patch(x.q))
		})
		t.Run("no record yet", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no record", create(x.p, "failure", notJudged), create(x.q, "success", freeTitle(2)))
		})
		t.Run("a record that cannot be read beside a clean answer", func(t *testing.T) {
			x := reconciled(t, "other.txt")
			x.h.CI.Refuse(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no conflict", create(x.p, "success", freeTitle(1)), create(x.q, "success", freeTitle(2)))
		})
	})
}

func TestStatusNamesItsHolderAndItsPullRequest(t *testing.T) {
	t.Parallel()
	const shared = "shared"
	t.Run("two pull requests at one head, neither ready, one held", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M"), atHead(shared), approvedEarlier), pull(2, issueRank(0, "INFRA", "M"), atHead(shared), approvedEarlier), pull(3, issueRank(1, "INFRA", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Free, "Held by #3")
		head, _ := verdictOf(t, verdicts, 1)
		if len(head.PullRequests) != 2 || !strings.Contains(head.Summary, "#1 (") || !strings.Contains(head.Summary, "#2 (") || !strings.Contains(head.Summary, "#3 (") {
			t.Fatalf("the shared head's summary = %q; want a line for #1 and #2, naming #3", head.Summary)
		}
	})
	t.Run("two holders", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M")), pull(2, issueRank(1, "INFRA", "A")), pull(3, issueRank(0, "LINUX", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)}, edge{headOf(1), headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2, #3", 2, 3)
	})
	t.Run("a queued and a held pull request at one head", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M"), atHead(shared), queued), pull(2, issueRank(1, "INFRA", "M"), atHead(shared)), pull(3, issueRank(0, "INFRA", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Queued, "Held by #3")
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
	})
	// The merge-window model's deadlock trace: ready #2 ranks highest and shares its head with
	// ready #4; #3 ranks between them and the head would add a conflict to it. Judged at #4's rank
	// the head would be held by #3, which #2 holds, and nothing would ever merge.
	t.Run("a shared head is judged at its top ready pull request's rank", func(t *testing.T) {
		s := window(pull(2, issueRank(0, "INFRA", "A"), atHead(shared)), pull(3, issueRank(1, "INFRA", "A")), pull(4, issueRank(2, "INFRA", "A"), atHead(shared)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}, edge{headOf(3), shared}))
		requireKind(t, verdicts, 2, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #2")
		requireKind(t, verdicts, 4, mergewindow.Free, "")
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("a summary past its bound", func(t *testing.T) {
		var prs []mergewindow.PullRequest
		for n := 1; n <= 1500; n++ {
			prs = append(prs, pull(n, noIssue, atHead(shared)))
		}
		s := window(prs...)
		head, _ := verdictOf(t, mergewindow.Evaluate(s, answer(s)), 1)
		if lines := strings.Count(head.Summary, "\n\n") + 1; len(head.Summary) > mergewindow.MaxSummaryBytes || lines >= len(prs) || lines < 2 {
			t.Fatalf("the summary of 1500 pull requests at one head is %d bytes in %d lines; want at most %d bytes, and fewer lines than pull requests",
				len(head.Summary), lines, mergewindow.MaxSummaryBytes)
		}
	})
	t.Run("tied tops: held only when every top is held", func(t *testing.T) {
		tops := []mergewindow.PullRequest{pull(1, issueRank(1, "INFRA", "M"), atHead(shared)), pull(2, issueRank(1, "LINUX", "M"), atHead(shared))}
		s := window(append(tops, pull(3, issueRank(1, "INFRA", "A")))...)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #1")
		requireKind(t, verdicts, 2, mergewindow.Free, "")
		s = window(append(tops, pull(3, issueRank(0, "INFRA", "A")))...)
		verdicts = mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
	})
}

func TestStaleApprovalStillGetsAVerdict(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueRank(2, "INFRA", "M"), approvedEarlier), pull(2, issueRank(1, "INFRA", "A")), pull(3, issueRank(3, "INFRA", "A")))
	verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)...))
	requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
	requireKind(t, verdicts, 3, mergewindow.Free, "No ready pull request of higher delivery rank conflicts with #3")
}

func TestMergeGroupNeedsNoRead(t *testing.T) {
	t.Parallel()
	t.Run("the verdict", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "INFRA", "M")), pull(2, issueRank(1, "INFRA", "A")))
		s.Unread, s.MergeGroups = "GitHub not read since 2026-11-29T09:00:00Z", []string{"group"}
		for _, h := range mergewindow.Evaluate(s, nil) {
			if h.Head != "group" {
				continue
			}
			if h.Conclusion != "success" || h.Title != "Merge group: the queued pull requests land" {
				t.Fatalf("the merge group's verdict = %+v, want success", h)
			}
			return
		}
		t.Fatal("the merge group got no verdict")
	})
	// The evaluator posts a merge group's success with GitHub unread for 16 minutes and no
	// conflict worker at all, while the pull request that needs both is Not judged.
	t.Run("through the evaluator", func(t *testing.T) {
		x := newPair(t)
		x.h.Approve(2, x.q)
		x.h.Evaluator.Worker = nil
		if _, err := x.h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = now() - interval '16 minutes'`); err != nil {
			t.Fatal(err)
		}
		group := x.h.Commit(x.base, "a merge group", map[string]string{"g.txt": "g\n"})
		x.h.MergeGroup(group)
		x.h.Pass()
		runs := map[string]mergewindowtest.PostedCheckRun{}
		for _, p := range x.w.since() {
			runs[p.Head] = p
		}
		if g := runs[group]; g.Conclusion != "success" || g.Title != "Merge group: the queued pull requests land" {
			t.Fatalf("the merge group's run = %+v, want success", g)
		}
		if p := runs[x.p]; p.Conclusion != "failure" || !strings.HasPrefix(p.Title, "Not judged: GitHub not read since ") {
			t.Fatalf("P's run = %+v, want Not judged, GitHub not read", p)
		}
	})
}
