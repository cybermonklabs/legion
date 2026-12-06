package mergewindow_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The rows of the merge order in Evaluate. Each is one snapshot and its answers. Ranks are
// priorities of the project ACME unless a row says otherwise, and each issue's board rank is its
// key, so at one priority ACME-1 is above ACME-2. Each row names its negative control: the line of
// the window to break, with what the row then sees.

// orderRank is the known rank of issue key, of the project its key names, at priority p, its
// board rank the key itself.
func orderRank(key string, p int) mergewindow.DeliveryRank {
	project, _, _ := strings.Cut(key, "-")
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: project, Priority: &p, BoardRank: key}
}

// order is a snapshot's merge order: after, each dependent's merge_after list; done, the
// predecessors whose merge completed; unknown, those whose completion no read answered; reason,
// why each other predecessor is pending (mergewindow.CompletionNotMerged where it names none); and
// private, the projects Dispatch marks private.
type order struct {
	after   map[string][]string
	done    []string
	unknown []string
	reason  map[string]string
	private []string
}

// ordered is s with o as its merge order, read whole, and its coverage enforced: the issue of each
// pull request of s and of its peers, and each issue o names, has a known order, and each
// predecessor o names has its completion, but for those o leaves unknown.
func ordered(s mergewindow.Snapshot, o order) mergewindow.Snapshot {
	s.MergeOrders = map[string]mergewindow.MergeOrder{}
	s.MergeCompletions = map[string]mergewindow.MergeCompletion{}
	add := func(key string) {
		if _, ok := s.MergeOrders[key]; ok || key == "" {
			return
		}
		project, _, _ := strings.Cut(key, "-")
		s.MergeOrders[key] = mergewindow.MergeOrder{Known: true, After: slices.Sorted(slices.Values(o.after[key])), Project: project, Private: slices.Contains(o.private, project)}
	}
	for _, p := range s.PullRequests {
		add(p.Rank.IssueKey)
	}
	for _, peer := range s.Peers {
		for _, p := range peer.PullRequests {
			add(p.Rank.IssueKey)
		}
	}
	for key, after := range o.after {
		add(key)
		for _, x := range after {
			add(x)
			switch {
			case slices.Contains(o.done, x):
				s.MergeCompletions[x] = mergewindow.MergeCompletion{Known: true, Complete: true}
			case slices.Contains(o.unknown, x):
			default:
				reason := o.reason[x]
				if reason == "" {
					reason = mergewindow.CompletionNotMerged
				}
				s.MergeCompletions[x] = mergewindow.MergeCompletion{Known: true, Reason: reason}
			}
		}
	}
	s.Coverage = mergewindow.Coverage{Enforced: true}
	return s
}

// after is the merge order of one dependent and its predecessors.
func after(dependent string, predecessors ...string) map[string][]string {
	return map[string][]string{dependent: predecessors}
}

// holds is v's holders as the rows name them, in v's order: "<key> <reason>" for an order holder
// and "#<n>" for a conflict holder.
func holds(v mergewindow.PullRequestVerdict) []string {
	var named []string
	for _, h := range v.Holders {
		if h.Reason != "" {
			named = append(named, h.IssueKey+" "+h.Reason)
			continue
		}
		named = append(named, fmt.Sprintf("#%d", h.Number))
	}
	return named
}

// requireHeld fails the test unless #n is Held by exactly want (holds), its head failing with
// title (unchecked when empty).
func requireHeld(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, title string, want ...string) {
	t.Helper()
	head, v := verdictOf(t, verdicts, n)
	if v.Kind != mergewindow.Held || !slices.Equal(holds(v), want) || head.Conclusion != "failure" || title != "" && head.Title != title {
		t.Fatalf("#%d = kind %d held by %v, head %s %q; want Held by %v, failure %q\nsummary:\n%s", n, v.Kind, holds(v), head.Conclusion, head.Title, want, title, head.Summary)
	}
}

// requireNotJudged fails the test unless #n is Not judged, its head failing with title.
func requireNotJudged(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, title string) {
	t.Helper()
	head, v := verdictOf(t, verdicts, n)
	if v.Kind != mergewindow.NotJudged || head.Conclusion != "failure" || head.Title != title {
		t.Fatalf("#%d = kind %d held by %v unread %v, head %s %q; want Not judged, failure %q\nsummary:\n%s", n, v.Kind, holds(v), v.Unread, head.Conclusion, head.Title, title, head.Summary)
	}
}

// requireOrderLine fails the test unless #n's line holds each of want.
func requireOrderLine(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, want ...string) {
	t.Helper()
	_, v := verdictOf(t, verdicts, n)
	for _, w := range want {
		if !strings.Contains(v.Line, w) {
			t.Fatalf("#%d's line %q does not say %q", n, v.Line, w)
		}
	}
}

// evaluateOrder is Evaluate of s, with each pair of heads of edges conflicting each way.
func evaluateOrder(s mergewindow.Snapshot, edges ...[2]string) []mergewindow.HeadVerdict {
	var all []edge
	for _, e := range edges {
		all = append(all, conflictEdges(e[0], e[1])...)
	}
	return mergewindow.Evaluate(s, answer(s, all...)).Heads
}

// both is a conflict each way between the heads of pull requests a and b.
func both(a, b int) [2]string { return [2]string{headOf(a), headOf(b)} }

// B (P1) merges after A (P3); both are ready and each adds a conflict to the other. A takes B's P1
// and is free; B is held for A, by its issue; once A has completed its merge, B is free.
// Negative control: lend no rank along the order (order.go, readOrder: drop the append of each
// lent rank to w.sources), and A is held by B, so both wait.
func TestMergeOrderTwoPRLiveness(t *testing.T) {
	t.Parallel()
	a, b := pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1))
	t.Run("the predecessor first", func(t *testing.T) {
		s := ordered(window(a, b), order{after: after("ACME-2", "ACME-1")})
		v := evaluateOrder(s, both(1, 2))
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
		requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
		requireOrderLine(t, v, 1, "#1 (P3, ACME-1, at the rank of ACME-2, which waits for it;")
		requireOrderLine(t, v, 2, "ACME-1 (#1)", "has not merged")
		if _, bv := verdictOf(t, v, 2); bv.Holders[0].Number != 1 {
			t.Fatalf("B's order holder = %+v, want A's pull request #1 as its number", bv.Holders[0])
		}
	})
	t.Run("then the dependent", func(t *testing.T) {
		s := ordered(window(b), order{after: after("ACME-2", "ACME-1"), done: []string{"ACME-1"}})
		requireKind(t, evaluateOrder(s), 2, mergewindow.Free, freeTitle(2))
	})
}

// B (P1) merges after A (P3); merging A adds a conflict to C (P2), and merging C adds one to B. A
// is free, B is held for A, C is held by B, and no rank of the board moves. A queued B keeps its
// queued success.
// Negative controls: omit the order hold (window.go, judgeHead: skip the loop that applies
// w.orderAt), and B is free before A merges; lend no rank (as TestMergeOrderTwoPRLiveness), and A,
// B and C all wait; apply the order to a queued request as to any other (judgeHead: queuedHere
// false, and no w.queued(i) test in that loop), and queued B is held.
func TestMergeOrderThreePRCycle(t *testing.T) {
	t.Parallel()
	o := order{after: after("ACME-2", "ACME-1")}
	a, c := pull(1, orderRank("ACME-1", 3)), pull(3, orderRank("ACME-3", 2))
	edges := []edge{{headOf(1), headOf(3)}, {headOf(3), headOf(2)}}
	t.Run("the order and the conflicts", func(t *testing.T) {
		s := ordered(window(a, pull(2, orderRank("ACME-2", 1)), c), o)
		v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
		requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
		requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
		requireOrderLine(t, v, 1, "#1 (P3, ACME-1, at the rank of ACME-2")
		requireOrderLine(t, v, 3, "#3 (P2, ACME-3;", "#2 (P1, ACME-2;")
		for _, p := range s.PullRequests {
			if p.Rank.BoardRank != p.Rank.IssueKey {
				t.Fatalf("Evaluate moved #%d's board rank to %q", p.Number, p.Rank.BoardRank)
			}
		}
	})
	t.Run("a queued B keeps its success", func(t *testing.T) {
		s := ordered(window(a, pull(2, orderRank("ACME-2", 1), queued), c), o)
		v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
		requireKind(t, v, 2, mergewindow.Queued, queuedTitle(2))
	})
}

// Ready D (P0) merges after B (P2, not ready), and B after A (P3); A and C (P1) are ready and each
// adds a conflict to the other. A takes D's P0 through B and is free, and C is held by A.
// Negative control: pass no rank along an issue's own links (order.go, receive: drop the pass of
// recv(Y) to each pending X among Y's links and its units' orders), so only a ready direct
// dependent lends, and A is held by C.
func TestMergeOrderChainInheritance(t *testing.T) {
	t.Parallel()
	s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 2), approvedEarlier), pull(3, orderRank("ACME-3", 1)), pull(4, orderRank("ACME-4", 0))),
		order{after: map[string][]string{"ACME-4": {"ACME-2"}, "ACME-2": {"ACME-1"}}})
	v := evaluateOrder(s, both(1, 3))
	requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
	requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
	requireHeld(t, v, 4, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldOrderPending)
	requireOrderLine(t, v, 1, "at the rank of ACME-4, which waits for it")
}

// Ready U (P1) merges after Y; Y is not ready and shares its head with ready Z (P3), which merges
// after X; ready X (P3) and U each add a conflict to the other. X takes U's P1 through Y's shared
// check and is free, the Y/Z head is held for X, and U is held for Y. In the stack form, Y is a
// lower layer that is not ready, and ready top layer T, which merges after X, lands Y: X takes T's
// rank but not U's, since Y's own shorter run does not carry T's order.
// Negative controls: pass recv(Y) only along Y's own links (order.go, receive: drop the orders of
// the units Y's requests use), and X is held by U in the shared-head form; pass recv(Y) to each
// longer run above Y's requests too (receive: the units of every head whose run lands Y), and X
// takes U's P1 and is free in the stack form.
func TestMergeOrderChainThroughSharedCheck(t *testing.T) {
	t.Parallel()
	o := order{after: map[string][]string{"ACME-1": {"ACME-2"}, "ACME-3": {"ACME-4"}}}
	u, x := pull(1, orderRank("ACME-1", 1)), pull(4, orderRank("ACME-4", 3))
	t.Run("a shared head", func(t *testing.T) {
		s := ordered(window(u, pull(2, orderRank("ACME-2", 2), atHead("yz"), approvedEarlier), pull(3, orderRank("ACME-3", 3), atHead("yz")), x), o)
		v := evaluateOrder(s, both(1, 4))
		requireKind(t, v, 4, mergewindow.Free, freeTitle(4))
		requireHeld(t, v, 2, "Held by ACME-4 (merge order) #4", "ACME-4 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 3, "Held by ACME-4 (merge order) #4", "ACME-4 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 1, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldOrderPending)
		requireOrderLine(t, v, 4, "at the rank of ACME-1")
	})
	t.Run("a stack", func(t *testing.T) {
		y := pull(2, orderRank("ACME-2", 2), layerOf(7, "main"), approvedEarlier)
		top := pull(3, orderRank("ACME-3", 3), layerOf(7, "b2"))
		s := ordered(window(u, y, top, x), o)
		v := evaluateOrder(s, both(1, 4))
		requireKind(t, v, 4, mergewindow.Held, "Held by #1", 1)
		requireOrderLine(t, v, 4, "at the rank of ACME-3, which waits for it")
		requireHeld(t, v, 3, "Held by ACME-4 (merge order) #4", "ACME-4 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 1, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldOrderPending)
		requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
	})
}

// A predecessor closed without a merge, parked, still merging, or open and no longer ready stays
// pending, and keeps its dependent held, naming why.
// Negative control: read a predecessor closed unmerged as complete (order.go, orderAt: skip a
// completion whose Reason is CompletionClosedUnmerged as finished), and the closed row is free.
func TestMergeOrderClosedUnmergedPredecessor(t *testing.T) {
	t.Parallel()
	b := pull(2, orderRank("ACME-2", 1))
	for _, row := range []struct {
		name, reason, says string
		open               bool
	}{
		{"closed unmerged", mergewindow.CompletionClosedUnmerged, "closed without a merge", false},
		{"parked", mergewindow.CompletionParked, "is parked", false},
		{"still merging", mergewindow.CompletionStillMerging, "merge work is not finished", true},
		{"no longer ready", mergewindow.CompletionNotMerged, "has not merged", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(b)
			title := "Held by ACME-1 (merge order)"
			if row.open {
				s = window(pull(1, orderRank("ACME-1", 3), approvedEarlier), b)
				title += " #1"
			}
			s = ordered(s, order{after: after("ACME-2", "ACME-1"), reason: map[string]string{"ACME-1": row.reason}})
			v := evaluateOrder(s)
			requireHeld(t, v, 2, title, "ACME-1 "+mergewindow.HoldOrderPending)
			requireOrderLine(t, v, 2, row.says)
		})
	}
}

// A queued request Q shares its head with unqueued P, whose predecessor A has not completed its
// merge. The head stays successful for Q's stay, P's verdict lists A in Unenforced, and P's line
// names A and says the order cannot be enforced while Q is queued.
// Negative control: apply the order hold at a head a queued request stays at (order.go,
// orderHold.apply: drop the queuedHere branch), and P is held for A with no Unenforced entry.
func TestMergeOrderQueuedAlias(t *testing.T) {
	t.Parallel()
	s := ordered(window(pull(1, orderRank("ACME-1", 2), atHead("s"), queued), pull(2, orderRank("ACME-2", 1), atHead("s"))), order{after: after("ACME-2", "ACME-3")})
	head, p := verdictOf(t, evaluateOrder(s), 2)
	if head.Conclusion != "success" || head.Title != queuedTitle(1) {
		t.Fatalf("the shared head is %s %q; want the queued success %q", head.Conclusion, head.Title, queuedTitle(1))
	}
	if p.Kind == mergewindow.Held || len(p.Holders) != 0 || !slices.Equal(p.Unenforced, []string{"ACME-3"}) {
		t.Fatalf("P = kind %d held by %v, unenforced %v; want ACME-3 unenforced and no holder", p.Kind, holds(p), p.Unenforced)
	}
	if !strings.Contains(p.Line, "ACME-3") || !strings.Contains(p.Line, "cannot enforce it while #1 is queued") {
		t.Fatalf("P's line %q does not name ACME-3 as not enforced while #1 is queued", p.Line)
	}
}

// One check, several requests: the orders of every request at a head apply to the head, and the
// head lends its combined ready rank.
func TestMergeOrderSharedHead(t *testing.T) {
	t.Parallel()
	const shared = "s"
	// P (P1) and Q (P3) share a head and only Q merges after A (P3); A and C (P2) each add a
	// conflict to the other.
	alias := func() mergewindow.Snapshot {
		return ordered(window(pull(1, orderRank("ACME-1", 1), atHead(shared)), pull(2, orderRank("ACME-2", 3), atHead(shared)), pull(3, orderRank("ACME-3", 3)), pull(4, orderRank("ACME-4", 2))),
			order{after: after("ACME-2", "ACME-3")})
	}
	// Negative control: take a unit's orders from its first member alone (order.go, unit: range
	// over u.members[:1]), and the head is free.
	t.Run("one_order", func(t *testing.T) {
		v := evaluateOrder(alias(), both(3, 4))
		requireHeld(t, v, 1, "Held by ACME-3 (merge order) #3", "ACME-3 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 2, "Held by ACME-3 (merge order) #3", "ACME-3 "+mergewindow.HoldOrderPending)
	})
	// Negative control: lend only the ready members whose own issue names a predecessor (order.go,
	// receive: skip a member whose issue's merge_after list is empty), and A is held by C.
	t.Run("lends_combined_rank", func(t *testing.T) {
		v := evaluateOrder(alias(), both(3, 4))
		requireKind(t, v, 3, mergewindow.Free, freeTitle(3))
		requireKind(t, v, 4, mergewindow.Held, "Held by #3", 3)
		requireOrderLine(t, v, 3, "at the rank of ACME-1, which waits for it")
	})
	// Two orders at one head: each must be complete.
	// Negative control: take a unit's orders from its first member alone (as one_order), and the
	// head is free while ACME-4 is pending.
	t.Run("different_orders", func(t *testing.T) {
		prs := []mergewindow.PullRequest{pull(1, orderRank("ACME-1", 1), atHead(shared)), pull(2, orderRank("ACME-2", 3), atHead(shared))}
		orders := map[string][]string{"ACME-1": {"ACME-3"}, "ACME-2": {"ACME-4"}}
		v := evaluateOrder(ordered(window(prs...), order{after: orders, done: []string{"ACME-3"}}))
		requireHeld(t, v, 1, "Held by ACME-4 (merge order)", "ACME-4 "+mergewindow.HoldOrderPending)
		v = evaluateOrder(ordered(window(prs...), order{after: orders, done: []string{"ACME-3", "ACME-4"}}))
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, v, 2, mergewindow.Free, freeTitle(1))
	})
	// Negative control: read an unknown completion as finished (as TestMergeOrderUnreadPredecessor),
	// and the head is free.
	t.Run("unread", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 1), atHead(shared)), pull(2, orderRank("ACME-2", 3), atHead(shared))), order{after: after("ACME-1", "ACME-3"), unknown: []string{"ACME-3"}})
		v := evaluateOrder(s)
		requireNotJudged(t, v, 1, "Not judged: the merge of ACME-3")
		requireNotJudged(t, v, 2, "Not judged: the merge of ACME-3")
	})
	// The top ready request P (P0) names no order, and Q, not ready, merges after A: the head is
	// held for A, P too, whatever P's rank.
	// Negative control: apply the order hold before the top request's verdict replaces the others
	// (window.go, judgeHead: move the order loop above the loop over members after tops), and the
	// replacement turns the hold into Free.
	t.Run("top_request_held", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 0), atHead(shared)), pull(2, orderRank("ACME-2", 3), atHead(shared), approvedEarlier)), order{after: after("ACME-2", "ACME-3")})
		v := evaluateOrder(s)
		requireHeld(t, v, 1, "Held by ACME-3 (merge order)", "ACME-3 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 2, "Held by ACME-3 (merge order)", "ACME-3 "+mergewindow.HoldOrderPending)
	})
	// P merges after A, and A's pull request is at P's head: one entry lands both, so the order
	// cannot be met there.
	// Negative control: drop the same-head test (order.go, holdReason), and the reason is
	// separate_entry.
	t.Run("unsatisfiable", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 1), atHead(shared)), pull(2, orderRank("ACME-2", 3), atHead(shared))), order{after: after("ACME-1", "ACME-2")})
		v := evaluateOrder(s)
		requireHeld(t, v, 1, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldUnenforceable)
		requireHeld(t, v, 2, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldUnenforceable)
		requireOrderLine(t, v, 1, "cannot enter the merge queue apart")
	})
}

// A's completion is unknown. B, which merges after A, is Not judged naming A; A's rank, which
// takes B's P1 only if the link is pending, is unread, so neither A nor C, which conflict, gets a
// new success. A failed read of the order relation, or a waiting unit whose order no read
// answered, makes every verdict not queued Not judged, whatever holds it: a conflict hold rests on
// ranks the order may raise, and a shared head a queued request keeps successful is no exception.
// Negative controls: read an unknown completion as finished (order.go: orderAt adds no fact for
// it, and link treats it as complete in both runs of receive), and B is free; let a hold stand or
// a queued head's subject keep its verdict where the order is not read (order.go,
// orderHold.apply: drop the h.notRead case), and the conflict rows' A is Held by #2 and the queued
// head's P is free.
func TestMergeOrderUnreadPredecessor(t *testing.T) {
	t.Parallel()
	t.Run("an unknown completion", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1)), pull(3, orderRank("ACME-3", 2))),
			order{after: after("ACME-2", "ACME-1"), unknown: []string{"ACME-1"}})
		v := evaluateOrder(s, both(1, 3))
		requireNotJudged(t, v, 2, "Not judged: the merge of ACME-1")
		requireNotJudged(t, v, 1, "Not judged: the merge of ACME-1")
		requireNotJudged(t, v, 3, "Not judged: the merge of ACME-1")
	})
	t.Run("the order relation not read", func(t *testing.T) {
		s := window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1), queued))
		s.OrderUnread = mergewindow.MergeOrderNotRead
		v := evaluateOrder(s)
		requireNotJudged(t, v, 1, "Not judged: merge order not read")
		requireKind(t, v, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("a waiting unit whose order no read answered", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1)), pull(3, orderRank("ACME-3", 2))), order{after: after("ACME-3", "ACME-9"), done: []string{"ACME-9"}})
		delete(s.MergeOrders, "ACME-2")
		v := evaluateOrder(s)
		requireNotJudged(t, v, 1, "Not judged: merge order not read")
		requireNotJudged(t, v, 3, "Not judged: merge order not read")
	})
	// A (P3) and B (P1) are ready and each adds a conflict to the other: read whole, B's order could
	// lend A its P1 (TestMergeOrderTwoPRLiveness), so B holds A only by a rank A may have lost.
	t.Run("a conflict holder with the order relation not read", func(t *testing.T) {
		s := window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1)))
		s.OrderUnread = mergewindow.MergeOrderNotRead
		v := evaluateOrder(s, both(1, 2))
		requireNotJudged(t, v, 1, "Not judged: merge order not read")
		requireNotJudged(t, v, 2, "Not judged: merge order not read")
		requireOrderLine(t, v, 1, "is not judged. Not read: merge order not read")
	})
	t.Run("a conflict holder with a waiting unit's order not read", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1))), order{})
		delete(s.MergeOrders, "ACME-2")
		v := evaluateOrder(s, both(1, 2))
		requireNotJudged(t, v, 1, "Not judged: merge order not read")
		requireNotJudged(t, v, 2, "Not judged: merge order not read")
	})
	// Queued Q and P share a head: the head keeps Q's success for its stay, and P, not queued, is
	// Not judged.
	t.Run("a subject at a queued head with the order relation not read", func(t *testing.T) {
		s := window(pull(1, orderRank("ACME-1", 2), atHead("s"), queued), pull(2, orderRank("ACME-2", 1), atHead("s")))
		s.OrderUnread = mergewindow.MergeOrderNotRead
		v := evaluateOrder(s)
		_, q := verdictOf(t, v, 1)
		head, p := verdictOf(t, v, 2)
		if q.Kind != mergewindow.Queued || p.Kind != mergewindow.NotJudged || head.Conclusion != "success" || head.Title != queuedTitle(1) {
			t.Fatalf("Q = kind %d, P = kind %d held by %v, head %s %q; want Q queued and P Not judged under the queued success %q", q.Kind, p.Kind, holds(p), head.Conclusion, head.Title, queuedTitle(1))
		}
		requireOrderLine(t, v, 2, "Not read: merge order not read", "cannot hold #2 while #1 is queued")
	})
}

// An ordered B whose head conflicts with an entry already in the merge queue is held by that
// entry and by its predecessor, both named; once the predecessor completes, the entry still holds
// it.
// Negative control: let the order hold replace the conflict holders (order.go, orderHold.apply:
// keep j's holders out of holders), and the queue entry is no longer named.
func TestMergeOrderWithQueueAhead(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{pull(2, orderRank("ACME-2", 1)), pull(3, orderRank("ACME-3", 3), queued)}
	conflicting := edge{headOf(2), headOf(3)}
	s := ordered(window(prs...), order{after: after("ACME-2", "ACME-1")})
	v := mergewindow.Evaluate(s, answer(s, conflicting)).Heads
	requireHeld(t, v, 2, "Held by ACME-1 (merge order), #3", "ACME-1 "+mergewindow.HoldOrderPending, "#3")
	requireKind(t, v, 3, mergewindow.Queued, queuedTitle(3))
	s = ordered(window(prs...), order{after: after("ACME-2", "ACME-1"), done: []string{"ACME-1"}})
	requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting)).Heads, 2, mergewindow.Held, "Held by #3", 3)
}

// An order added after B entered the queue does not remove or judge B again: B keeps its queued
// success and a merge group lands.
// Negative control: apply the order to a queued request as to any other (window.go, judgeHead:
// queuedHere false, and no w.queued(i) test in the order loop), and B is held.
func TestLateMergeOrderPreservesQueuedAndGroupSuccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		o    order
	}{
		{"before the order", order{}},
		{"after the order", order{after: after("ACME-2", "ACME-1")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := ordered(window(pull(2, orderRank("ACME-2", 1), queued)), row.o)
			s.MergeGroups = []string{"group"}
			v := evaluateOrder(s)
			requireKind(t, v, 2, mergewindow.Queued, queuedTitle(2))
			group := v[slices.IndexFunc(v, func(h mergewindow.HeadVerdict) bool { return h.Head == "group" })]
			if group.Conclusion != "success" || group.Title != mergeGroupTitle {
				t.Fatalf("the merge group = %+v, want it to land", group)
			}
		})
	}
}

// A stack run applies the orders of every layer it lands; a shorter run does not take a longer
// run's orders; a predecessor inside the run must enter apart.
func TestMergeOrderStackRun(t *testing.T) {
	t.Parallel()
	// L1, L2 and T are a stack, bottom first, and L2 merges after ACME-9: T's run and L2's run
	// wait for it, and L1's run, without L2, keeps its own verdict.
	// Negative control: take a unit's orders from the requests at its head alone (order.go, unit:
	// a request's run is the request alone), and T is free.
	t.Run("lower_layer_order", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 2), layerOf(7, "main")), pull(2, orderRank("ACME-2", 2), layerOf(7, "b1")), pull(3, orderRank("ACME-3", 2), layerOf(7, "b2"))),
			order{after: after("ACME-2", "ACME-9")})
		v := evaluateOrder(s)
		requireHeld(t, v, 3, "Held by ACME-9 (merge order)", "ACME-9 "+mergewindow.HoldOrderPending)
		requireHeld(t, v, 2, "Held by ACME-9 (merge order)", "ACME-9 "+mergewindow.HoldOrderPending)
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	})
	// T, on L, merges after ACME-9: L's shorter run is free.
	// Negative control: take a unit's members from the whole stack (order.go, unit: add every pull
	// request of a request's GitHub stack), and L is held.
	t.Run("shorter_run", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 2), layerOf(7, "main")), pull(2, orderRank("ACME-2", 2), layerOf(7, "b1"))), order{after: after("ACME-2", "ACME-9")})
		v := evaluateOrder(s)
		requireHeld(t, v, 2, "Held by ACME-9 (merge order)", "ACME-9 "+mergewindow.HoldOrderPending)
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	})
	// T merges after L's issue, and L is the lower layer T's run lands: L's shorter run enters
	// first, and T is held until it has.
	// Negative control: drop the lower-layer test (order.go, holdReason), and the reason is
	// order_pending.
	t.Run("inside_run", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 2), layerOf(7, "main")), pull(2, orderRank("ACME-2", 2), layerOf(7, "b1"))), order{after: after("ACME-2", "ACME-1")})
		v := evaluateOrder(s)
		requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldSeparateEntry)
		requireOrderLine(t, v, 2, "lower layer")
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	})
}

// Before B enters the merge queue its check fails while its predecessor is unfinished; once B
// is in the queue, it keeps its success.
// Negative control: omit the order hold (window.go, judgeHead: skip the order loop), and B is free
// before entry.
func TestMergeOrderBeforeQueueEntry(t *testing.T) {
	t.Parallel()
	o := order{after: after("ACME-2", "ACME-1")}
	requireHeld(t, evaluateOrder(ordered(window(pull(2, orderRank("ACME-2", 1))), o)), 2, "Held by ACME-1 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending)
	requireKind(t, evaluateOrder(ordered(window(pull(2, orderRank("ACME-2", 1), queued)), o)), 2, mergewindow.Queued, queuedTitle(2))
}

// B merges after two predecessors: held naming each one unfinished, and free once both are
// complete.
// Negative control: read only the first predecessor of a unit's orders (order.go, orderAt: break
// after the first), and B is free while ACME-2 is pending.
func TestMergeOrderEachPredecessor(t *testing.T) {
	t.Parallel()
	b := pull(3, orderRank("ACME-3", 1))
	o := func(done ...string) mergewindow.Snapshot {
		return ordered(window(b), order{after: after("ACME-3", "ACME-1", "ACME-2"), done: done})
	}
	requireHeld(t, evaluateOrder(o()), 3, "Held by ACME-1 (merge order), ACME-2 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending, "ACME-2 "+mergewindow.HoldOrderPending)
	requireHeld(t, evaluateOrder(o("ACME-1")), 3, "Held by ACME-2 (merge order)", "ACME-2 "+mergewindow.HoldOrderPending)
	requireKind(t, evaluateOrder(o("ACME-1", "ACME-2")), 3, mergewindow.Free, freeTitle(3))
}

// orderSnapshots is a snapshot of each kind of order verdict: pending with and without a pull
// request here, unread, at the same head, inside a stack run, on a stored cycle, of a private
// project, with coverage not enforced, and with the relation not read.
func orderSnapshots() map[string]mergewindow.Snapshot {
	notEnforced := ordered(window(pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")})
	notEnforced.Coverage = mergewindow.Coverage{Reason: mergewindow.CoverageStale}
	notRead := window(pull(2, orderRank("ACME-2", 1)))
	notRead.OrderUnread = mergewindow.MergeOrderNotRead
	return map[string]mergewindow.Snapshot{
		"pending":        ordered(window(pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")}),
		"pending here":   ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")}),
		"unread":         ordered(window(pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1"), unknown: []string{"ACME-1"}}),
		"same head":      ordered(window(pull(1, orderRank("ACME-1", 3), atHead("s")), pull(2, orderRank("ACME-2", 1), atHead("s"))), order{after: after("ACME-2", "ACME-1")}),
		"inside a run":   ordered(window(pull(1, orderRank("ACME-1", 2), layerOf(7, "main")), pull(2, orderRank("ACME-2", 2), layerOf(7, "b1"))), order{after: after("ACME-2", "ACME-1")}),
		"cycle":          ordered(window(pull(1, orderRank("ACME-1", 2)), pull(2, orderRank("ACME-2", 2))), order{after: map[string][]string{"ACME-1": {"ACME-2"}, "ACME-2": {"ACME-1"}}}),
		"private":        ordered(window(pull(1, orderRank("ACME-1", 1))), order{after: after("ACME-1", "PRIV-1"), private: []string{"PRIV"}}),
		"queued alias":   ordered(window(pull(1, orderRank("ACME-1", 2), atHead("s"), queued), pull(2, orderRank("ACME-2", 1), atHead("s"))), order{after: after("ACME-2", "ACME-3")}),
		"not enforced":   notEnforced,
		"not read":       notRead,
		"private unread": ordered(window(pull(1, orderRank("ACME-1", 1))), order{after: after("ACME-1", "PRIV-1"), unknown: []string{"PRIV-1"}, private: []string{"PRIV"}}),
	}
}

// Every check the order fails keeps a title prefix merger.md step 1 reads as a wait ("Held by "
// or "Not judged: "), and no title or summary prints "#0" for an order holder with no pull
// request here.
// Negative control: print an order holder's number whatever it is (checkrun.go, holderName: drop
// the h.Number > 0 test), and "#0" shows.
func TestMergeOrderTitleKeepsTheMergersPrefixes(t *testing.T) {
	t.Parallel()
	for name, s := range orderSnapshots() {
		t.Run(name, func(t *testing.T) {
			failed := false
			for _, h := range evaluateOrder(s) {
				if h.Conclusion == "failure" {
					failed = true
					if !strings.HasPrefix(h.Title, "Held by ") && !strings.HasPrefix(h.Title, "Not judged: ") {
						t.Errorf("head %s fails with title %q, which merger.md does not read as a wait", h.Head, h.Title)
					}
				}
				if strings.Contains(h.Title, "#0") || strings.Contains(h.Summary, "#0") {
					t.Errorf("head %s prints #0: title %q, summary %q", h.Head, h.Title, h.Summary)
				}
			}
			if !failed && name != "queued alias" {
				t.Fatalf("no head of %s fails", name)
			}
		})
	}
}

// A check run's title and summary are public. A predecessor or a lender of a project Dispatch
// marks private, other than the dependent's own, is named "an issue of another project", with its
// pull request number where it has one here; one of the dependent's own project, or of a project
// not private, is named by its key.
// Negative control: name every issue by its key (order.go, issueName and lenderName: ignore
// Private), and PRIV-1 shows.
func TestMergeOrderNamesNoPrivateKey(t *testing.T) {
	t.Parallel()
	secret := func(t *testing.T, h mergewindow.HeadVerdict, key string) {
		t.Helper()
		if strings.Contains(h.Title, key) || strings.Contains(h.Summary, key) {
			t.Fatalf("head %s names %s: title %q, summary %q", h.Head, key, h.Title, h.Summary)
		}
	}
	private := []string{"PRIV"}
	t.Run("a predecessor with no pull request here", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 1))), order{after: after("ACME-1", "PRIV-1"), private: private}))
		requireHeld(t, v, 1, "Held by an issue of another project (merge order)", "PRIV-1 "+mergewindow.HoldOrderPending)
		head, _ := verdictOf(t, v, 1)
		secret(t, head, "PRIV-1")
	})
	t.Run("a predecessor with a pull request here", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 1)), pull(2, orderRank("PRIV-1", 3))), order{after: after("ACME-1", "PRIV-1"), private: private}))
		requireHeld(t, v, 1, "Held by an issue of another project (merge order) #2", "PRIV-1 "+mergewindow.HoldOrderPending)
		head, _ := verdictOf(t, v, 1)
		secret(t, head, "PRIV-1")
		requireOrderLine(t, v, 1, "an issue of another project (#2)")
	})
	t.Run("an unread predecessor", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 1))), order{after: after("ACME-1", "PRIV-1"), unknown: []string{"PRIV-1"}, private: private}))
		requireNotJudged(t, v, 1, "Not judged: the merge of an issue of another project")
		head, _ := verdictOf(t, v, 1)
		secret(t, head, "PRIV-1")
	})
	t.Run("a lender", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("PRIV-2", 1))), order{after: after("PRIV-2", "ACME-1"), private: private}))
		requireOrderLine(t, v, 1, "at the rank of an issue of another project #2, which waits for it")
		head, _ := verdictOf(t, v, 1)
		secret(t, head, "PRIV-2")
	})
	t.Run("a private issue of the dependent's own project", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("PRIV-2", 1))), order{after: after("PRIV-2", "PRIV-1"), private: private}))
		requireHeld(t, v, 1, "Held by PRIV-1 (merge order)", "PRIV-1 "+mergewindow.HoldOrderPending)
	})
	t.Run("an issue of another project that is not private", func(t *testing.T) {
		v := evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 1))), order{after: after("ACME-1", "OPEN-1"), private: private}))
		requireHeld(t, v, 1, "Held by OPEN-1 (merge order)", "OPEN-1 "+mergewindow.HoldOrderPending)
	})
}

// peerOf is a snapshot of the other repository acme/other, whose rules require ci-ok, holding prs.
func peerOf(prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	return mergewindow.Snapshot{Repo: "acme/other", DefaultBranch: "main", BaseSHA: "other-base", RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
}

// A ready dependent in another repository named to the window lends its rank through
// Snapshot.Peers, its approval carried across a forward merge of the base alone as the current
// repository's is, by the rule a pull request holds by: only one landing on its repository's
// default branch lends, so one on another trunk lends nothing, and one whose trunk was not read
// makes the lent rank unread. A peer not read makes the lent rank unread, and so does a peer whose
// load failed.
// Negative controls: leave Peers out of the order (order.go, readOrder: no peer window), and A is
// held by C; read a peer's readiness without its approval carry (window.go, newBaseWindow: clear
// CarriedFrom before Ready), and the carried row is held; drop the trunk test (order.go, readyIn:
// the return for a trunk read that is not the default branch), and the other trunk's row is free.
func TestMergeOrderPeerRepository(t *testing.T) {
	t.Parallel()
	o := order{after: after("ACME-4", "ACME-1")}
	here := func(peer mergewindow.Snapshot) mergewindow.Snapshot {
		s := window(pull(1, orderRank("ACME-1", 3)), pull(3, orderRank("ACME-3", 2)))
		s.Peers = []mergewindow.Snapshot{peer}
		return ordered(s, o)
	}
	lends := func(t *testing.T, peer mergewindow.Snapshot) {
		t.Helper()
		v := evaluateOrder(here(peer), both(1, 3))
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
		requireOrderLine(t, v, 1, "at the rank of ACME-4, which waits for it")
	}
	t.Run("a ready dependent there", func(t *testing.T) {
		lends(t, peerOf(pull(10, orderRank("ACME-4", 1))))
	})
	t.Run("its approval carried across a forward merge of the base", func(t *testing.T) {
		lends(t, peerOf(pull(10, orderRank("ACME-4", 1), func(p *mergewindow.PullRequest) {
			p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: "d0"}}
			p.CarriedFrom = map[string]bool{"d0": true}
		})))
	})
	t.Run("its approval not carried", func(t *testing.T) {
		v := evaluateOrder(here(peerOf(pull(10, orderRank("ACME-4", 1), approvedEarlier))), both(1, 3))
		requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a ready dependent there on a trunk that is not the default branch", func(t *testing.T) {
		v := evaluateOrder(here(peerOf(pull(10, orderRank("ACME-4", 1), func(p *mergewindow.PullRequest) { p.BaseRef = "release" }))), both(1, 3))
		requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a ready dependent there whose trunk was not read", func(t *testing.T) {
		v := evaluateOrder(here(peerOf(pull(10, orderRank("ACME-4", 1), func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }))), both(1, 3))
		requireNotJudged(t, v, 1, "Not judged: the pull requests of another repository")
	})
	t.Run("a peer not read", func(t *testing.T) {
		peer := peerOf(pull(10, orderRank("ACME-4", 1)))
		peer.Unread = "GitHub not read since 2026-12-05T08:00:00Z"
		v := evaluateOrder(here(peer), both(1, 3))
		requireNotJudged(t, v, 1, "Not judged: the pull requests of another repository")
		requireNotJudged(t, v, 3, "Not judged: the pull requests of another repository")
	})
	t.Run("a peer whose load failed", func(t *testing.T) {
		v := evaluateOrder(here(mergewindow.Snapshot{Repo: "acme/other", Unread: "Dispatch's facts of the repository not read"}), both(1, 3))
		requireNotJudged(t, v, 1, "Not judged: the pull requests of another repository")
	})
}

// No rank falls: A (P1) keeps its own rank while D (P3) waits for it, so A still holds C (P2), its
// line names no lender ranked below it, and its head is posted at its own rank.
// Negative control: take a lent rank in place of A's own (order.go, readOrder: replace a pull
// request's ranks by its first lent rank), and A is held by C.
func TestMergeOrderNoRankFalls(t *testing.T) {
	t.Parallel()
	s := ordered(window(pull(1, orderRank("ACME-1", 1)), pull(3, orderRank("ACME-3", 2)), pull(4, orderRank("ACME-4", 3))), order{after: after("ACME-4", "ACME-1")})
	v := evaluateOrder(s, both(1, 3))
	requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
	head, a := verdictOf(t, v, 1)
	if !strings.HasPrefix(a.Line, "#1 (P1, ACME-1; ") || strings.Contains(a.Line, "ACME-4") {
		t.Fatalf("A's line %q; want its own P1 and no lender below it", a.Line)
	}
	if head.Rank.IssueKey != "ACME-1" || *head.Rank.Priority != 1 {
		t.Fatalf("A's head is posted at %+v, want A's own P1", head.Rank)
	}
}

// B (P1, project OTHER) merges after A (P3, project ACME); A and C (P1, ACME) each add a conflict
// to the other. A counts at B's P1 of another board, which is equal to C's, so neither holds the
// other.
// Negative control: compare board ranks across projects (rank.go, CompareRank: drop the
// a.Project != b.Project case), and C holds A.
func TestMergeOrderSeparateBoards(t *testing.T) {
	t.Parallel()
	s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("OTHER-1", 1)), pull(3, orderRank("ACME-3", 1))), order{after: after("OTHER-1", "ACME-1")})
	v := evaluateOrder(s, both(1, 3))
	requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
	requireKind(t, v, 3, mergewindow.Free, freeTitle(3))
	requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
	requireOrderLine(t, v, 1, "at the rank of OTHER-1")
}

// A cycle read from storage ends, and every unit on it is held as unenforceable, naming the
// cycle; a cycle through an issue with no pull request here too.
// Negative control: find no cycle (order.go, cycles: return before the search), and the reason is
// order_pending.
func TestMergeOrderStoredCycle(t *testing.T) {
	t.Parallel()
	t.Run("two issues", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 2)), pull(2, orderRank("ACME-2", 2))), order{after: map[string][]string{"ACME-1": {"ACME-2"}, "ACME-2": {"ACME-1"}}})
		v := evaluateOrder(s)
		requireHeld(t, v, 1, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldUnenforceable)
		requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldUnenforceable)
		requireOrderLine(t, v, 1, "is a cycle: ACME-1 merges after ACME-2, which merges after ACME-1")
	})
	t.Run("through an issue with no pull request here", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 2)), pull(2, orderRank("ACME-2", 2))), order{after: map[string][]string{"ACME-1": {"ACME-2"}, "ACME-2": {"ACME-3"}, "ACME-3": {"ACME-1"}}})
		v := evaluateOrder(s)
		requireHeld(t, v, 1, "Held by ACME-2 (merge order) #2", "ACME-2 "+mergewindow.HoldUnenforceable)
		requireHeld(t, v, 2, "Held by ACME-3 (merge order)", "ACME-3 "+mergewindow.HoldUnenforceable)
	})
}

// coverageTrunk is the window trunk of the rows of TestMergeOrderCoverageInput.
const coverageTrunk = "refs/heads/main"

// enforcedObservation is a rules observation that enforces merge-window at now.
func enforcedObservation(now time.Time) mergewindow.RulesObservation {
	return mergewindow.RulesObservation{Repo: "acme/widgets", Trunk: coverageTrunk, Known: true, RequiredCheck: true, IntegrationID: 7,
		WriterAppID: 7, WriterRevision: "0123456789abcdef0123456789abcdef01234567", ObservedAt: now.Add(-time.Minute)}
}

// coverageRows are the table rows of TestMergeOrderCoverageInput: each changes an enforced
// observation, and the coverage CoverageOf judges of it at the row's now gives reason ("" for
// enforced). TestMergeOrderCoverageReasonsEachHaveARow reads them.
var coverageRows = []struct {
	name   string
	change func(o *mergewindow.RulesObservation, now time.Time)
	reason string
}{
	{"enforced", func(*mergewindow.RulesObservation, time.Time) {}, ""},
	{"unread", func(o *mergewindow.RulesObservation, _ time.Time) {
		*o = mergewindow.RulesObservation{Unread: "the rules read failed"}
	}, mergewindow.CoverageUnread},
	{"stale", func(o *mergewindow.RulesObservation, now time.Time) {
		o.ObservedAt = now.Add(-mergewindow.CoverageFresh - time.Second)
	}, mergewindow.CoverageStale},
	{"not_required", func(o *mergewindow.RulesObservation, _ time.Time) { o.RequiredCheck = false }, mergewindow.CoverageNotRequired},
	{"wrong_app", func(o *mergewindow.RulesObservation, _ time.Time) { o.IntegrationID = 9 }, mergewindow.CoverageWrongApp},
	{"wrong_trunk", func(o *mergewindow.RulesObservation, _ time.Time) { o.Trunk = "refs/heads/old" }, mergewindow.CoverageWrongTrunk},
	{"no_writer", func(o *mergewindow.RulesObservation, _ time.Time) { o.WriterRevision = "" }, mergewindow.CoverageNoWriter},
	{"no_writer_half", func(o *mergewindow.RulesObservation, _ time.Time) { o.WriterAppID, o.WriterRevision = 0, "" }, mergewindow.CoverageWrongApp},
}

// Each order judgement is enforced only while the repository's coverage is: an ordered subject
// whose coverage is not enforced is Not judged naming CoverageOf's reason, also when every
// predecessor is complete, and a subject with no order is judged as with none. Coverage lost
// after an enforced pass is Not judged at the next.
// Negative control: read a stale observation as enforced (order.go, orderAt: the coverage gate
// skips CoverageStale), and the stale row is held.
func TestMergeOrderCoverageInput(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	snapshot := func(coverage mergewindow.Coverage, done ...string) mergewindow.Snapshot {
		s := ordered(window(pull(2, orderRank("ACME-2", 1)), pull(3, orderRank("ACME-3", 2))), order{after: after("ACME-2", "ACME-1"), done: done})
		s.Coverage = coverage
		return s
	}
	judge := func(t *testing.T, coverage mergewindow.Coverage, reason string, done ...string) {
		t.Helper()
		v := evaluateOrder(snapshot(coverage, done...))
		requireKind(t, v, 3, mergewindow.Free, freeTitle(3))
		if reason == "" {
			requireHeld(t, v, 2, "Held by ACME-1 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending)
			return
		}
		requireNotJudged(t, v, 2, "Not judged: merge order not enforced ("+reason+")")
	}
	for _, row := range coverageRows {
		t.Run(row.name, func(t *testing.T) {
			o := enforcedObservation(now)
			row.change(&o, now)
			judge(t, mergewindow.CoverageOf(o, coverageTrunk, now), row.reason)
		})
	}
	t.Run("lost_after_enforced", func(t *testing.T) {
		o := enforcedObservation(now)
		judge(t, mergewindow.CoverageOf(o, coverageTrunk, now), "")
		o.RequiredCheck = false
		judge(t, mergewindow.CoverageOf(o, coverageTrunk, now.Add(5*time.Minute)), mergewindow.CoverageNotRequired)
	})
	t.Run("all_complete_not_enforced", func(t *testing.T) {
		o := enforcedObservation(now)
		o.RequiredCheck = false
		judge(t, mergewindow.CoverageOf(o, coverageTrunk, now), mergewindow.CoverageNotRequired, "ACME-1")
	})
}

// constValues is the value of each string constant of file whose name has prefix.
func constValues(t *testing.T, file, prefix string) map[string]string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, decl := range parsed.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for k, name := range v.Names {
				if !strings.HasPrefix(name.Name, prefix) || k >= len(v.Values) {
					continue
				}
				if lit, ok := v.Values[k].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					values[name.Name], _ = strconv.Unquote(lit.Value)
				}
			}
		}
	}
	if len(values) == 0 {
		t.Fatalf("%s holds no constant %s*", file, prefix)
	}
	return values
}

// Every reason CoverageOf gives (rules.go's Coverage* constants) has a row of
// TestMergeOrderCoverageInput, and each row's observation is judged with the row's reason.
// Negative control: delete the stale row of coverageRows, and this test names stale.
func TestMergeOrderCoverageReasonsEachHaveARow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	var rows []string
	for _, row := range coverageRows {
		rows = append(rows, row.reason)
		o := enforcedObservation(now)
		row.change(&o, now)
		if got := mergewindow.CoverageOf(o, coverageTrunk, now); got.Reason != row.reason || got.Enforced != (row.reason == "") {
			t.Errorf("row %s: CoverageOf = %+v, want reason %q", row.name, got, row.reason)
		}
	}
	for name, reason := range constValues(t, "rules.go", "Coverage") {
		if !slices.Contains(rows, reason) {
			t.Errorf("CoverageOf's reason %s (%q) has no row in TestMergeOrderCoverageInput", name, reason)
		}
	}
}

// reasonPost is a post whose one subject, #2 of ACME-2 (merge_after ACME-1), the window gave
// reason of kind for its predecessor ACME-1: a hold reason ("Hold") as the order holder of a Held
// verdict under enforced coverage, "Unenforced" as the Unenforced list of a verdict whose head
// keeps a queued pull request's success, and a completion reason ("Completion") as the reason
// ACME-1 has not completed its merge where the coverage gate leaves the order Not judged.
func reasonPost(kind, reason string) mergewindow.OrderPost {
	pending := mergewindow.MergeCompletion{Known: true, Reason: mergewindow.CompletionNotMerged}
	s := mergewindow.OrderSubject{IssueKey: "ACME-2", Order: mergewindow.MergeOrder{Known: true, After: []string{"ACME-1"}, Project: "ACME"},
		Verdict: mergewindow.PullRequestVerdict{Number: 2}}
	post := mergewindow.OrderPost{Repo: "o/r", Head: strings.Repeat("2", 40), CheckRunID: 7, Coverage: mergewindow.Coverage{Enforced: true}, Judged: true,
		Predecessors: []mergewindow.OrderPredecessor{{IssueKey: "ACME-1", Completion: pending}}}
	switch kind {
	case "Hold":
		s.Verdict.Kind, s.Verdict.Holders = mergewindow.Held, []mergewindow.Holder{{Number: 1, IssueKey: "ACME-1", Reason: reason}}
	case "Unenforced":
		s.Verdict.Kind, s.Verdict.Unenforced = mergewindow.Free, []string{"ACME-1"}
	case "Completion":
		s.Verdict.Kind, post.Coverage = mergewindow.NotJudged, mergewindow.Coverage{Reason: mergewindow.CoverageStale}
		post.Predecessors[0].Completion.Reason = reason
	}
	post.Subjects = []mergewindow.OrderSubject{s}
	return post
}

// Every hold reason (model.go's Hold* constants), the Unenforced list of PullRequestVerdict, and
// every reason a predecessor has not completed its merge (model.go's Completion* constants) maps,
// through the receipts of a post (delivery.MergeOrderReceipts, which the evaluator's post records
// through Evaluator.Receipts), to one of the receipts' five merge wait reasons for that
// predecessor, or to a notice of merge_order_attention on it (closed_unmerged or parked;
// coverage_lost is the coverage gate's own, whatever the reason). Each reason found in model.go is
// driven through the mapping itself, so a reason added there that the mapping does not know fails
// here by name.
// Negative control: delete the separate_entry entry of delivery's mergeOrderHoldWaits, and this
// test names separate_entry.
func TestMergeOrderReasonsMapToReceipts(t *testing.T) {
	t.Parallel()
	waits := []string{delivery.MergeWaitOrderPending, delivery.MergeWaitOrderUnknown, delivery.MergeWaitSeparateEntry,
		delivery.MergeWaitUnenforceable, delivery.MergeWaitQueuedAlias}
	notices := []string{delivery.MergeAttentionClosedUnmerged, delivery.MergeAttentionParked}
	if field, ok := reflect.TypeFor[mergewindow.PullRequestVerdict]().FieldByName("Unenforced"); !ok || field.Type != reflect.TypeFor[[]string]() {
		t.Fatalf("PullRequestVerdict has no Unenforced []string")
	}
	reasons := map[string][]string{"Unenforced": {"Unenforced"}}
	for _, kind := range []string{"Hold", "Completion"} {
		for _, reason := range constValues(t, "model.go", kind) {
			reasons[kind] = append(reasons[kind], reason)
		}
	}
	for kind, listed := range reasons {
		for _, reason := range listed {
			receipts, reserved, err := delivery.MergeOrderReceipts(reasonPost(kind, reason))
			if err != nil {
				t.Errorf("%s %q maps to no receipt: %v", kind, reason, err)
				continue
			}
			var mapped []string
			for _, receipt := range receipts {
				for _, wait := range receipt.Waits {
					if receipt.IssueKey == "ACME-2" && wait.Predecessor == "ACME-1" && slices.Contains(waits, wait.Reason) {
						mapped = append(mapped, "wait "+wait.Reason)
					}
				}
			}
			for _, notice := range reserved {
				if notice.Dependent == "ACME-2" && notice.Predecessor == "ACME-1" && slices.Contains(notices, notice.Reason) {
					mapped = append(mapped, "notice "+notice.Reason)
				}
			}
			if len(mapped) == 0 {
				t.Errorf("%s %q maps to no merge wait of #6373's receipts and no notice of its outbox: receipts %+v, notices %+v", kind, reason, receipts, reserved)
				continue
			}
			t.Logf("%s %q maps to %s", kind, reason, strings.Join(mapped, " and "))
		}
	}
}

// In a read gap (Snapshot.GiveWay) the order hold gives way like every other hold: the ordered
// subject gets the give-way success. When reads return, it is held for its predecessor again.
// Negative control: keep the order hold in a read gap (window.go, judgeHead: drop the
// !w.s.GiveWay test of the order loop), and the gap's row is held.
func TestMergeOrderInReadGap(t *testing.T) {
	t.Parallel()
	const why = "GitHub not read since 2026-12-05T11:44:00Z"
	s := ordered(window(pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")})
	t.Run("gives_way", func(t *testing.T) {
		gap := s
		gap.Unread, gap.GiveWay = why, true
		head, v := verdictOf(t, evaluateOrder(gap), 2)
		if head.Conclusion != "success" || head.Title != gaveWayPrefix+why || v.Kind != mergewindow.GivesWay || len(v.Holders) != 0 {
			t.Fatalf("B in the gap = kind %d held by %v, head %s %q; want the give-way success", v.Kind, holds(v), head.Conclusion, head.Title)
		}
	})
	t.Run("held_again", func(t *testing.T) {
		requireHeld(t, evaluateOrder(s), 2, "Held by ACME-1 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending)
	})
}

// rootRequirements is every requirement id of the merge window's specification.
var rootRequirements = []string{
	"r-rank", "r-ready", "r-window", "r-entry", "r-explicit-order", "r-rank-inheritance", "r-order-grouping", "r-fresh", "r-names",
	"r-stacks", "r-unknown", "r-no-signal", "r-repos", "r-forks", "r-merger-waits", "r-stays", "r-no-holds", "r-board", "r-one-rank",
	"r-merge-order", "r-model", "r-after-review", "r-rate-first", "r-replay", "r-queue-ahead",
}

// compositionRow is one snapshot where an order and another rule of the window both apply.
type compositionRow struct {
	name string
	run  func(t *testing.T)
}

// composition is, for each requirement of rootRequirements, its rows with an order present, or the
// reason the order does not reach it ("" where it has rows).
var composition = map[string]struct {
	rows   []compositionRow
	reason string
}{
	"r-rank": {rows: []compositionRow{{"a predecessor ranks at its inherited rank, and a higher rank still holds it", func(t *testing.T) {
		// B (P1) waits for A (P3); C (P2) and D (P0) each conflict with A, both ways. A, at B's
		// P1, holds C, and D's P0 still holds A.
		s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1)), pull(3, orderRank("ACME-3", 2)), pull(4, orderRank("ACME-4", 0))), order{after: after("ACME-2", "ACME-1")})
		v := evaluateOrder(s, both(1, 3), both(1, 4))
		requireKind(t, v, 1, mergewindow.Held, "Held by #4", 4)
		requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
		requireKind(t, v, 4, mergewindow.Free, freeTitle(4))
	}}}},
	"r-ready": {rows: []compositionRow{{"a dependent that is not ready lends nothing, and is held", func(t *testing.T) {
		s := ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1), approvedEarlier), pull(3, orderRank("ACME-3", 2))), order{after: after("ACME-2", "ACME-1")})
		v := evaluateOrder(s, both(1, 3))
		requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
		requireHeld(t, v, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
	}}}},
	"r-window": {rows: []compositionRow{{"an ordered subject is held by a conflict above it too", func(t *testing.T) {
		s := ordered(window(pull(2, orderRank("ACME-2", 1)), pull(4, orderRank("ACME-4", 0))), order{after: after("ACME-2", "ACME-1")})
		requireHeld(t, evaluateOrder(s, both(2, 4)), 2, "Held by ACME-1 (merge order), #4", "ACME-1 "+mergewindow.HoldOrderPending, "#4")
	}}}},
	"r-entry": {rows: []compositionRow{{"a queued subject lands whatever its order", func(t *testing.T) {
		requireKind(t, evaluateOrder(ordered(window(pull(2, orderRank("ACME-2", 1), queued)), order{after: after("ACME-2", "ACME-1")})), 2, mergewindow.Queued, queuedTitle(2))
	}}}},
	"r-explicit-order":   {rows: []compositionRow{{"held until its predecessor completes", TestMergeOrderBeforeQueueEntry}}},
	"r-rank-inheritance": {rows: []compositionRow{{"through every unfinished link", TestMergeOrderChainInheritance}}},
	"r-order-grouping":   {rows: []compositionRow{{"a shared head", TestMergeOrderSharedHead}}},
	"r-fresh":            {reason: "the events that wake the window are outside Evaluate: api's TestAMergeOrderWriteWakesTheMergeWindow holds that a merge_after write wakes it, and legion's TestAPhaseObservationWakesTheMergeWindow that a predecessor's phase does"},
	"r-names": {rows: []compositionRow{{"the check names its predecessor", func(t *testing.T) {
		requireHeld(t, evaluateOrder(ordered(window(pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")})), 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
	}}}},
	"r-stacks": {rows: []compositionRow{{"a stack run", TestMergeOrderStackRun}}},
	"r-unknown": {rows: []compositionRow{
		{"an unread predecessor", TestMergeOrderUnreadPredecessor},
		{"give-way in a read gap", TestMergeOrderInReadGap},
	}},
	"r-no-signal": {rows: []compositionRow{{"no branch name lets an ordered subject pass", func(t *testing.T) {
		s := ordered(window(pull(2, orderRank("ACME-2", 1), func(p *mergewindow.PullRequest) { p.HeadRef = "merge-order-done" })), order{after: after("ACME-2", "ACME-1")})
		requireHeld(t, evaluateOrder(s), 2, "Held by ACME-1 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending)
	}}}},
	"r-repos": {reason: "which repositories require the check is their rulesets' configuration, which no verdict changes"},
	"r-forks": {rows: []compositionRow{{"a fork's pull request is held for its predecessor", func(t *testing.T) {
		// LoadWindowSnapshot keeps no HeadRef for a fork's pull request (windowPullRequest).
		s := ordered(window(pull(2, orderRank("ACME-2", 1), func(p *mergewindow.PullRequest) { p.HeadRef = "" })), order{after: after("ACME-2", "ACME-1")})
		requireHeld(t, evaluateOrder(s), 2, "Held by ACME-1 (merge order)", "ACME-1 "+mergewindow.HoldOrderPending)
	}}}},
	"r-merger-waits": {reason: "the merger's turn is outside Evaluate: the live merger-waits case of c-guidance-order holds it, on the title prefix TestMergeOrderTitleKeepsTheMergersPrefixes keeps"},
	"r-stays":        {reason: "the daemon's hold on a parent's sign-off reads no merge order"},
	"r-no-holds":     {reason: "the project merge holds are gone, and the order adds none"},
	"r-board":        {reason: "the window writes no board rank; TestMergeOrderNoRankFalls holds that no rank falls"},
	"r-one-rank":     {reason: "R19's start-prerequisite rank is INFRA-6648's, whose window part is not on main; its row joins when it is"},
	"r-merge-order": {rows: []compositionRow{{"an order the window does not enforce gives no new success", func(t *testing.T) {
		s := ordered(window(pull(2, orderRank("ACME-2", 1))), order{after: after("ACME-2", "ACME-1")})
		s.Coverage = mergewindow.Coverage{Reason: mergewindow.CoverageNotRequired}
		requireNotJudged(t, evaluateOrder(s), 2, "Not judged: merge order not enforced (not_required)")
	}}}},
	"r-model":        {reason: "INFRA-6540's M9 replays the model's traces against Evaluate, with an enforced Coverage"},
	"r-after-review": {reason: "the admission slot after review is the daemon's, and reads no merge order"},
	"r-rate-first":   {reason: "with no repository named the window reads nothing: delivery's TestRulesObservationReadsNothingWithNoRepository holds that every nonempty order is refused then"},
	"r-replay":       {reason: "INFRA-7584's replay feeds Evaluate snapshots with no merge order, whose verdicts TestMergeOrderNoOrderLeavesVerdicts keeps"},
	"r-queue-ahead":  {rows: []compositionRow{{"held behind a queue entry and its predecessor", TestMergeOrderWithQueueAhead}}},
}

// Every requirement of rootRequirements composes with the order: each has a row where both apply,
// or the reason the order does not reach it, and the give-way in a read gap has its row. (A merge
// queue cap is not in this code, so it has no row.)
// Negative control: delete the r-forks entry of composition, and this test names it.
func TestMergeOrderComposesWithEveryRule(t *testing.T) {
	t.Parallel()
	gaveWay := false
	for _, id := range rootRequirements {
		entry, ok := composition[id]
		if !ok || (len(entry.rows) == 0) == (entry.reason == "") {
			t.Errorf("%s has neither a row with an order nor a reason the order does not reach it", id)
			continue
		}
		for _, row := range entry.rows {
			gaveWay = gaveWay || strings.Contains(row.name, "give-way")
			t.Run(id+"/"+row.name, row.run)
		}
	}
	for id := range composition {
		if !slices.Contains(rootRequirements, id) {
			t.Errorf("composition names %s, which is no requirement of root v32", id)
		}
	}
	if !gaveWay {
		t.Error("no row holds the give-way in a read gap")
	}
}
