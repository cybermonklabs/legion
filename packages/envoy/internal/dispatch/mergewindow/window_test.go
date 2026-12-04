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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// asks is whether Needed asks of s whether landing head, on any layer below it, adds a conflict
// to protected.
func asks(s mergewindow.Snapshot, head, protected string) bool {
	return slices.ContainsFunc(mergewindow.Needed(s), func(q conflicts.Question) bool { return q.Head == head && q.Protected == protected })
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
	p := pull(1, issueRank(2, "ACME", "M"))
	for _, row := range []struct {
		name  string
		other mergewindow.PullRequest
		kind  mergewindow.VerdictKind
		held  []int
	}{
		{"a ready P1 holds it", pull(2, issueRank(1, "ACME", "Z")), mergewindow.Held, []int{2}},
		{"a ready P3 does not", pull(2, issueRank(3, "ACME", "A")), mergewindow.Free, nil},
		{"a ready P2 below it on the board does not", pull(2, issueRank(2, "ACME", "N")), mergewindow.Free, nil},
		{"a P1 approved only at an older head does not", pull(2, issueRank(1, "ACME", "Z"), approvedEarlier), mergewindow.Free, nil},
		{"a ready P2 of another project does not", pull(2, issueRank(2, "OTHER", "A")), mergewindow.Free, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(p, row.other)
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...))
			title := freeTitle(1)
			if row.kind == mergewindow.Held {
				title = "Held by #2"
			}
			requireKind(t, verdicts, 1, row.kind, title, row.held...)
		})
	}
	t.Run("the lower one of one project is held by it", func(t *testing.T) {
		s := window(p, pull(2, issueRank(2, "ACME", "N")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #1", 1)
	})
	t.Run("ranked below everything, it conflicts with nothing", func(t *testing.T) {
		s := window(pull(1, noIssue), pull(2, issueRank(0, "ACME", "A")), pull(3, issueRank(1, "OTHER", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s))
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
	})
}

func TestWindowHoldsBehindAConflictingQueueEntry(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	t.Run("a lower-ranked queued entry holds a conflicting ready pull request", func(t *testing.T) {
		for _, row := range []struct {
			name string
			p, q mergewindow.PullRequest
		}{
			{"lower priority", pull(1, issueRank(1, "ACME", "A")), pull(2, issueRank(3, "ACME", "A"), queued)},
			{"lower board rank", pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(2, "ACME", "N"), queued)},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.p, row.q)
				verdicts := mergewindow.Evaluate(s, answer(s, conflicting...))
				requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
				requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
			})
		}
	})
	t.Run("an equal-ranked queued entry holds a conflicting ready pull request", func(t *testing.T) {
		for _, row := range []struct {
			name string
			p, q mergewindow.PullRequest
		}{
			{"same priority in another project", pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(2, "OTHER", "M"), queued)},
			{"equal board rank", pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(2, "ACME", "M"), queued)},
			{"no issue", pull(1, noIssue), pull(2, noIssue, queued)},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.p, row.q)
				verdicts := mergewindow.Evaluate(s, answer(s, conflicting...))
				requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
			})
		}
	})
	t.Run("a non-conflicting pull request is not held by a queued entry", func(t *testing.T) {
		s := window(pull(1, issueRank(1, "ACME", "A")), pull(2, issueRank(3, "ACME", "A"), queued))
		verdicts := mergewindow.Evaluate(s, answer(s))
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("the hold ends when the entry leaves the queue", func(t *testing.T) {
		queuedApproved := func(p *mergewindow.PullRequest) { p.Queued = true }
		q := pull(2, issueRank(3, "ACME", "A"), queuedApproved)
		s := window(pull(1, issueRank(1, "ACME", "A")), q)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)

		dequeued := q
		dequeued.Queued = false
		s = window(pull(1, issueRank(1, "ACME", "A")), dequeued)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Free, freeTitle(1))

		// Still held if the dequeued entry outranks it by another rule.
		higher := pull(2, issueRank(1, "ACME", "A"), queuedApproved)
		s = window(pull(1, issueRank(2, "ACME", "M")), higher)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
		higher.Queued = false
		s = window(pull(1, issueRank(2, "ACME", "M")), higher)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)

		// Still held if another higher-ranked ready pull request also conflicts with it.
		other := pull(3, issueRank(0, "ACME", "A"))
		edges := slices.Concat(conflicting, conflictEdges(headOf(1), headOf(3)))
		s = window(pull(1, issueRank(2, "ACME", "M")), dequeued, other)
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)), 1, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a queued entry with an unread rank still holds a conflicting pull request", func(t *testing.T) {
		unreadRank := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}
		s := window(pull(1, issueRank(1, "ACME", "A")), pull(2, unreadRank, queued))
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("an entry whose queue place is unread gives no new success when conflicting", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"queued true, unapproved", func(p *mergewindow.PullRequest) {
				queued(p)
				p.Unread = []string{mergewindow.UnreadQueue}
			}},
			{"queued false, unapproved", func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.Unread = []string{mergewindow.UnreadQueue}
			}},
			{"queued false, approved and ready at lower rank", func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadQueue}
			}},
			{"queued true, unread trunk", func(p *mergewindow.PullRequest) {
				queued(p)
				p.BaseRef, p.StackKnown = "feature", false
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(pull(1, issueRank(1, "ACME", "A")), pull(2, issueRank(3, "ACME", "A"), row.change))
				requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.NotJudged, "Not judged: the state of #2")
				requireKind(t, mergewindow.Evaluate(s, answer(s)), 1, mergewindow.Free, freeTitle(1))
			})
		}
	})
	t.Run("a queued or queue-unread entry with an empty head gives no new success and emits no empty protected head", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"queued with empty head", func(p *mergewindow.PullRequest) {
				queued(p)
				p.Head, p.FactsHead, p.ChecksHead = "", "", ""
			}},
			{"queue place unread with empty head", func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.Unread = []string{mergewindow.UnreadQueue}
				p.Head, p.FactsHead, p.ChecksHead = "", "", ""
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(pull(1, issueRank(1, "ACME", "A")), pull(2, issueRank(3, "ACME", "A"), row.change))
				above := window(pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(1, "ACME", "A"), row.change))
				for _, snap := range []mergewindow.Snapshot{s, above} {
					if needed := mergewindow.Needed(snap); slices.ContainsFunc(needed, func(q conflicts.Question) bool { return q.Protected == "" }) {
						t.Fatalf("Needed = %+v; want no question with an empty protected head", needed)
					}
					requireKind(t, mergewindow.Evaluate(snap, answer(snap)), 1, mergewindow.NotJudged, "Not judged: the state of #2")
				}
			})
		}
	})
	t.Run("a queued entry whose state was read at an older head still holds by its queue place", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"stale facts head", func(p *mergewindow.PullRequest) {
				queued(p)
				p.FactsHead = "older"
			}},
			{"unread state", func(p *mergewindow.PullRequest) {
				queued(p)
				p.Unread = []string{mergewindow.UnreadState}
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(pull(1, issueRank(1, "ACME", "A")), pull(2, issueRank(3, "ACME", "A"), row.change))
				requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
				requireKind(t, mergewindow.Evaluate(s, answer(s)), 1, mergewindow.Free, freeTitle(1))

				above := window(pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(1, "ACME", "A"), row.change))
				requireKind(t, mergewindow.Evaluate(above, answer(above, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
			})
		}
	})
	t.Run("a queued stack layer holds an unrelated stack through its lower layer and not its own stack", func(t *testing.T) {
		s := window(
			pull(1, issueRank(3, "ACME", "A"), layerOf(7, "main"), queued),
			pull(2, issueRank(3, "ACME", "A"), layerOf(7, "b1")),
			pull(3, issueRank(1, "ACME", "A"), layerOf(8, "main")),
			pull(4, issueRank(1, "ACME", "A"), layerOf(8, "b3")),
		)
		edges := slices.Concat([]edge{{headOf(3), headOf(1)}}, conflictEdges(headOf(2), headOf(1)))
		verdicts := mergewindow.Evaluate(s, answer(s, edges...))
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #1", 1)
		requireKind(t, verdicts, 4, mergewindow.Held, "Held by #1", 1)
		_, v4 := verdictOf(t, verdicts, 4)
		if len(v4.Holders) != 1 || v4.Holders[0].Number != 1 || v4.Holders[0].Layer != 3 {
			t.Fatalf("#4 holders = %+v; want holder #1 via layer #3", v4.Holders)
		}
	})
	t.Run("a shared head is held when its top ready pull request conflicts with a lower-ranked queued entry", func(t *testing.T) {
		const shared = "shared"
		s := window(
			pull(1, issueRank(1, "ACME", "A"), atHead(shared)),
			pull(2, issueRank(2, "ACME", "A"), atHead(shared)),
			pull(3, issueRank(3, "ACME", "A"), queued),
		)
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a queued pull request stays queued when another queued pull request conflicts with it", func(t *testing.T) {
		s := window(pull(1, issueRank(1, "ACME", "A"), queued), pull(2, issueRank(3, "ACME", "A"), queued))
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...))
		requireKind(t, verdicts, 1, mergewindow.Queued, queuedTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
}

func TestQueuedPullRequestLands(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	t.Run("a queued pull request keeps its success when a conflicting higher one turns ready", func(t *testing.T) {
		p := pull(1, issueRank(2, "ACME", "M"), queued)
		before := window(p, pull(2, issueRank(0, "ACME", "A"), approvedEarlier))
		requireKind(t, mergewindow.Evaluate(before, answer(before, conflicting...)), 1, mergewindow.Queued, queuedTitle(1))
		after := window(p, pull(2, issueRank(0, "ACME", "A")))
		requireKind(t, mergewindow.Evaluate(after, answer(after, conflicting...)), 1, mergewindow.Queued, queuedTitle(1))
	})
	t.Run("a queued pull request holds a lower one", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(1, "ACME", "A"), queued))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("a queue place not read is no queue place", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M"), queued, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }), pull(2, issueRank(0, "ACME", "A")))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)), 1, mergewindow.Held, "Held by #2", 2)
	})
}

func TestStackJudgedByWhatItLands(t *testing.T) {
	t.Parallel()
	l1Head, l2Head, qHead := headOf(1), headOf(2), headOf(3)
	q := pull(3, issueRank(2, "ACME", "M"))
	t.Run("the upper layer's own change", func(t *testing.T) {
		s := window(pull(1, issueRank(3, "ACME", "A"), layerOf(7, "main")), pull(2, issueRank(3, "ACME", "A"), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l2Head, qHead}))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Free, "")
	})
	t.Run("a lower layer the merge lands", func(t *testing.T) {
		s := window(pull(1, issueRank(3, "ACME", "A"), layerOf(7, "main")), pull(2, issueRank(3, "ACME", "A"), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead}))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	t.Run("two layers of one stack hold nothing against each other", func(t *testing.T) {
		s := window(pull(1, issueRank(1, "ACME", "A"), layerOf(7, "main")), pull(2, issueRank(3, "ACME", "A"), layerOf(7, "b1")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(l1Head, l2Head)...))
		requireKind(t, verdicts, 1, mergewindow.Free, "")
		requireKind(t, verdicts, 2, mergewindow.Free, "")
	})
	t.Run("a bottom layer with no stack fact", func(t *testing.T) {
		l1 := pull(1, issueRank(3, "ACME", "A"), func(p *mergewindow.PullRequest) { p.StackKnown = false })
		l2 := pull(2, issueRank(3, "ACME", "B"), layerOf(7, "b1"))
		s := window(l1, l2, q)
		verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(l1Head, l2Head), edge{l1Head, qHead})...))
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprintf("P1 top on P3 base approved %t", approved), func(t *testing.T) {
			l1 := pull(1, issueRank(3, "ACME", "A"), layerOf(7, "main"))
			if !approved {
				l1.Approvals = nil
			}
			s := window(l1, pull(2, issueRank(1, "ACME", "A"), layerOf(7, "b1")), q)
			v := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead}, edge{qHead, l2Head}))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
			if approved {
				// A request of the lower layer alone is judged at the top layer's P1 too: GitHub
				// reads this one check for it and for the whole stack.
				requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			}
		})
	}
	// Ready P1 B stands on ready P3 A, and ready P2 C conflicts with A both ways.
	// GitHub reads A's check for a request of A alone and for B's whole stack.
	// While B is ready and needs A, A takes B's P1 for both.
	// Judged at its own P3, A was held by C, and with it the run B lands, while C waited for B.
	t.Run("a ready upper layer lends its rank to the lower layer it needs", func(t *testing.T) {
		a, b, c, d := headOf(1), headOf(2), headOf(3), headOf(4)
		lower := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(1, r, append([]func(*mergewindow.PullRequest){layerOf(7, "main")}, change...)...)
		}
		upper := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(2, r, append([]func(*mergewindow.PullRequest){layerOf(7, "b1")}, change...)...)
		}
		p1, p2, p3 := issueRank(1, "ACME", "A"), issueRank(2, "ACME", "M"), issueRank(3, "ACME", "A")
		// C's change would add a conflict to A's head and to B's, which holds A's change; A's
		// change would add one to C's head.
		edges := append(conflictEdges(a, c), edge{c, b})
		t.Run("the lower layer alone and the whole stack", func(t *testing.T) {
			s := window(lower(p3), upper(p1), pull(3, p2))
			v := mergewindow.Evaluate(s, answer(s, edges...))
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			// A holds C at the rank it takes: C's merge would add a conflict to a ready P1.
			requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
			if asks(s, a, c) {
				t.Fatalf("Needed asks whether A adds a conflict to C, which ranks below A's P1 from B: %+v", mergewindow.Needed(s))
			}
			_, av := verdictOf(t, v, 1)
			_, cv := verdictOf(t, v, 3)
			if !strings.Contains(av.Line, "at the rank of #2") || !strings.Contains(cv.Line, "at the rank of #2") {
				t.Fatalf("lines %q and %q; want each to say #1 is at the rank of #2", av.Line, cv.Line)
			}
		})
		t.Run("the lower layer approved only at an older head", func(t *testing.T) {
			s := window(lower(p3, approvedEarlier), upper(p1), pull(3, p2))
			v := mergewindow.Evaluate(s, answer(s, edges...))
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
		})
		// In production a bottom layer often holds only the read of no stack its opening gave, or a
		// read at an older head: the reconcile reads a pull request's stack only while it is
		// approved or queued. A's place in the stack follows from B's own: B's stack read now at its
		// head and base, and B's chain of in-repository layers down to that stack's trunk.
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"the lower layer read in no stack at its opening", func(p *mergewindow.PullRequest) { p.Stack = nil }},
			{"the lower layer's stack read at an older head", func(p *mergewindow.PullRequest) { p.StackKnown = false }},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(lower(p3, row.change), upper(p1), pull(3, p2))
				v := mergewindow.Evaluate(s, answer(s, edges...))
				requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
				requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
				requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
				if asks(s, a, c) {
					t.Fatalf("Needed asks whether A adds a conflict to C, which ranks below A's P1 from B: %+v", mergewindow.Needed(s))
				}
			})
		}
		// A recomputed snapshot takes the rank back when B is no longer a ready layer that needs
		// A, and no guessed membership lends it: A read now in another stack, a fork's branch of
		// A's name, a chain that is broken, or B's stack read failed or read at an older head. A
		// then waits for C.
		for _, row := range []struct {
			name         string
			lower, upper mergewindow.PullRequest
			c            mergewindow.VerdictKind
			cTitle       string
			cHeld        []int
		}{
			{"the upper layer not ready", lower(p3), upper(p1, approvedEarlier), mergewindow.Free, freeTitle(3), nil},
			{"the upper layer no longer on it", lower(p3), pull(2, p1), mergewindow.Held, "Held by #2", []int{2}},
			{"the upper layer's stack read failed", lower(p3), upper(p1, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), mergewindow.NotJudged, "Not judged: the state of #2", nil},
			{"the upper layer's stack read at an older head", lower(p3), upper(p1, func(p *mergewindow.PullRequest) { p.StackKnown = false }), mergewindow.NotJudged, "Not judged: the state of #2", nil},
			{"the upper layer's chain broken", lower(p3), upper(p1, func(p *mergewindow.PullRequest) { p.BaseRef = "gone" }), mergewindow.Held, "Held by #2", []int{2}},
			{"the lower layer read now in another stack", lower(p3, layerOf(8, "main")), upper(p1), mergewindow.Held, "Held by #2", []int{2}},
			// LoadWindowSnapshot keeps no HeadRef for a fork's pull request (windowPullRequest).
			{"a fork's branch of the lower layer's name", pull(1, p3, func(p *mergewindow.PullRequest) { p.HeadRef = "" }), upper(p1), mergewindow.Held, "Held by #2", []int{2}},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.lower, row.upper, pull(3, p2))
				v := mergewindow.Evaluate(s, answer(s, edges...))
				requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
				requireKind(t, v, 3, row.c, row.cTitle, row.cHeld...)
				if !asks(s, a, c) {
					t.Fatalf("Needed does not ask whether A adds a conflict to C: %+v", mergewindow.Needed(s))
				}
			})
		}
		// Two pull requests name the branch B stands on: the chain is ambiguous, so B lends
		// nothing, and B's own run is not judged.
		t.Run("two pull requests on the branch the upper layer stands on", func(t *testing.T) {
			s := window(lower(p3), upper(p1), pull(3, p2), pull(5, p3, func(p *mergewindow.PullRequest) { p.HeadRef = "b1" }))
			v := mergewindow.Evaluate(s, answer(s, edges...))
			requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
			requireKind(t, v, 2, mergewindow.NotJudged, "Not judged: the stack of #2")
		})
		t.Run("an unrelated pull request above the lent rank", func(t *testing.T) {
			s := window(lower(p3), upper(p1), pull(3, p2), pull(4, issueRank(0, "ACME", "Z")))
			v := mergewindow.Evaluate(s, answer(s, slices.Concat(edges, []edge{{a, d}})...))
			requireKind(t, v, 1, mergewindow.Held, "Held by #4", 4)
			requireKind(t, v, 2, mergewindow.Held, "Held by #4", 4)
			requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
			if _, bv := verdictOf(t, v, 2); bv.Holders[0].Layer != 1 {
				t.Fatalf("#2's hold = %+v; want it through the layer #1", bv.Holders)
			}
		})
		t.Run("the lower layer's own rank above the upper's", func(t *testing.T) {
			s := window(lower(p1), upper(p3), pull(3, p2))
			v := mergewindow.Evaluate(s, answer(s, edges...))
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
		})
		// A is the project ACME's P1 at board B, B the project OTHER's P1 at board U, and C
		// ACME's P1 at board M. A's own rank is above C's and B's is equal to it, so C holds
		// nothing of A, and A still holds C: no one of the two equal projects is chosen.
		t.Run("two projects at one priority", func(t *testing.T) {
			s := window(lower(issueRank(1, "ACME", "B")), upper(issueRank(1, "OTHER", "U")), pull(3, issueRank(1, "ACME", "M")))
			v := mergewindow.Evaluate(s, answer(s, conflictEdges(a, c)...))
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
		})
	})
	// #3 is the layer under ready #2, and ready #4 shares #3's head. Judged at #4's rank, the head
	// would be held by #2, which is in #3's stack and lands #3's head with it, so #3's check would
	// fail and the stack could not merge.
	// A pull request at a layer's head imports no holder from that layer's stack; a holder outside
	// the stack still holds the head, and a stack whose facts were not read frees nothing.
	t.Run("a pull request at a layer's head imports no holder from its stack", func(t *testing.T) {
		const shared = "shared"
		upper := func(change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(2, issueRank(1, "ACME", "U"), append([]func(*mergewindow.PullRequest){layerOf(7, "b3")}, change...)...)
		}
		layer := pull(3, issueRank(1, "OTHER", "U"), atHead(shared), approvedEarlier)
		alias := pull(4, issueRank(-1, "ACME", "V"), atHead(shared))
		toUpper := edge{shared, headOf(2)}
		t.Run("the layer's own stack", func(t *testing.T) {
			s := window(upper(), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper))
			requireKind(t, v, 3, mergewindow.Free, freeTitle(4))
			requireKind(t, v, 4, mergewindow.Free, freeTitle(4))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			if asks(s, shared, headOf(2)) {
				t.Fatalf("Needed asks whether the shared head adds a conflict to #2: %+v", mergewindow.Needed(s))
			}
		})
		t.Run("a holder outside the stack", func(t *testing.T) {
			s := window(upper(), layer, alias, pull(5, issueRank(0, "ACME", "A")))
			v := mergewindow.Evaluate(s, answer(s, toUpper, edge{shared, headOf(5)}))
			requireKind(t, v, 3, mergewindow.Held, "Held by #5", 5)
			requireKind(t, v, 4, mergewindow.Held, "Held by #5", 5)
		})
		t.Run("the upper layer's stack not read", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.StackKnown = false }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper))
			requireKind(t, v, 3, mergewindow.NotJudged, "Not judged: the state of #2")
			requireKind(t, v, 4, mergewindow.NotJudged, "Not judged: the state of #2")
		})
		// A failed read leaves #2's older stack in place, but it is not evidence
		// that #2 is a current holder or that it belongs to #3's stack.
		t.Run("the upper layer's stack read failed", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper))
			requireKind(t, v, 3, mergewindow.NotJudged, "Not judged: the state of #2")
			requireKind(t, v, 4, mergewindow.NotJudged, "Not judged: the state of #2")
		})
	})
	t.Run("a chain that reaches no open pull request is broken", func(t *testing.T) {
		s := window(pull(2, issueRank(1, "ACME", "A"), layerOf(7, "gone")), q)
		requireKind(t, mergewindow.Evaluate(s, answer(s)), 2, mergewindow.NotJudged, "Not judged: the stack of #2")
	})
	// The ready top layer lands the unapproved lower layer at P1, above the conflicting P2.
	t.Run("through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		h.Open(1, "ACME-3", l1, "l1", "main")
		h.Settle(1, l1)
		h.Open(2, "ACME-1", l2, "l2", "l1")
		h.Stack(2, 3, "main")
		h.Approve(2, l2)
		h.Settle(2, l2)
		h.Open(3, "ACME-2", q, "b3", "main")
		h.Approve(3, q)
		h.Settle(3, q)
		h.Pass()
		// Q, below L2, would add a conflict to L2's head, which holds L1's change: L2 holds Q.
		w.require(t, "the stack's top layer", create(l2, "success", freeTitle(2)), create(q, "failure", "Held by #2"))
	})
	// A request of the lower layer alone through the intake: L1 takes L2's P1 while L2 is ready
	// and stands on it, and Q, a P2 whose change conflicts with L1's, waits for both. Once L2's
	// approval is dismissed, L1 is back at its own P3 and waits for Q. L1 holds only the read of
	// no stack its opening gave (stack_read with no stack), as a bottom layer opened before its
	// stack does: its place in the stack follows from L2's stack and L2's chain.
	t.Run("the lower layer alone through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		h.Open(1, "ACME-3", l1, "l1", "main")
		h.Deliver(map[string]any{"kind": "pr", "action": "opened", "number": "1", "head_sha": l1, "head_ref": "l1", "base_ref": "main", "draft": "false",
			"issue_key": "ACME-3", "title": "feat: pull request 1", "head_repo": mergewindowtest.Repo, "stack_read": "true"})
		h.Approve(1, l1)
		h.Settle(1, l1)
		h.Open(2, "ACME-1", l2, "l2", "l1")
		h.Stack(2, 3, "main")
		h.Approve(2, l2)
		h.Settle(2, l2)
		h.Open(3, "ACME-2", q, "b3", "main")
		h.Approve(3, q)
		h.Settle(3, q)
		h.Pass()
		w.require(t, "a ready stack", create(l1, "success", freeTitle(1)), create(l2, "success", freeTitle(2)), create(q, "failure", "Held by #1, #2"))
		h.Dismiss(2)
		h.Pass()
		w.require(t, "the upper layer's approval dismissed", create(l1, "failure", "Held by #3"), create(q, "success", freeTitle(3)))
	})
	// A pull request at a layer's head, through the intake: #4 is at the head of #3, the layer
	// under #2, and #2's change edits the file #3's change edits, so landing that head alone would
	// add a conflict to #2's head. #2's stack lands that head, so only an unrelated pull request
	// holds it: #5, once it is ready. #3's own reads show no stack, and #3 takes #2's P1 through
	// #2's chain, so the head is judged at #3, above #4's P2.
	t.Run("a pull request at a layer's head through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l3 := h.Commit(base, "l3 edits s", map[string]string{"s.txt": "l3\n"})
		l2 := h.Commit(l3, "l2 edits s again", map[string]string{"s.txt": "l2\n"})
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Open(3, "ACME-3", l3, "l3", "main")
		h.Approve(3, l3)
		h.Settle(3, l3)
		h.Open(2, "ACME-1", l2, "l2", "l3")
		h.Stack(2, 5, "main")
		h.Approve(2, l2)
		h.Settle(2, l2)
		h.Open(4, "ACME-2", l3, "b4", "main")
		h.Approve(4, l3)
		h.Settle(4, l3)
		h.Pass()
		w.require(t, "a pull request at the layer's head", create(l2, "success", freeTitle(2)), create(l3, "success", freeTitle(3)))
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-0", "ACME", 0, "A")
		h.Open(5, "ACME-0", q, "b5", "main")
		h.Approve(5, q)
		h.Settle(5, q)
		h.Pass()
		w.require(t, "an unrelated holder", create(l2, "failure", "Held by #5"), create(l3, "failure", "Held by #5"), create(q, "success", freeTitle(5)))
	})
	// A fork with the same branch name is not a layer of the landing run.
	t.Run("a fork's branch of a layer's name is no layer", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		f := h.Commit(base, "a fork adds a file", map[string]string{"f.txt": "f\n"})
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "A")
		h.Issue("ACME-4", "ACME", 3, "B")
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		h.OpenFrom(1, "ACME-3", f, "l1", "main", "someone/r")
		h.Approve(1, f)
		h.Settle(1, f)
		h.Open(2, "ACME-4", l1, "l1", "main")
		h.Settle(2, l1)
		h.Open(3, "ACME-1", l2, "l2", "l1")
		h.Stack(3, 3, "main")
		h.Approve(3, l2)
		h.Settle(3, l2)
		h.Open(4, "ACME-2", q, "b4", "main")
		h.Approve(4, q)
		h.Settle(4, q)
		h.Pass()
		w.require(t, "a fork beside a stack", create(f, "success", freeTitle(1)), create(l2, "success", freeTitle(3)), create(q, "failure", "Held by #3"))
	})
}

// snapshotOf builds a snapshot of acme/widgets read at readAt, through BuildSnapshot at now, of
// prs, with the issues ACME-1 (P1) and ACME-2 (P2) and ACME-3 (P3).
func snapshotOf(readAt, now time.Time, prs ...mergewindow.SnapshotPullRequest) mergewindow.Snapshot {
	p := func(n int) *int { return &n }
	return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{
		Repo: "acme/widgets", ReadAt: &readAt, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"},
		PullRequests: prs,
		Issues: map[string]mergewindow.IssueFacts{
			"ACME-1": {Project: "ACME", Rank: "A", Priority: p(1)},
			"ACME-2": {Project: "ACME", Rank: "B", Priority: p(2)},
			"ACME-3": {Project: "ACME", Rank: "C", Priority: p(3)},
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
		{"its issue unread", fresh, linked(1, "", nil), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1"},
		{"its issue read as none", fresh, linked(1, "", &read), linked(2, "ACME-3", &read), conflicting, mergewindow.Held, "Held by #2"},
		{"its issue unread and nothing it conflicts with", fresh, linked(1, "", nil), linked(2, "ACME-1", &read), nil, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1"},
		{"the holder's issue unread", fresh, linked(1, "ACME-2", &read), linked(2, "", nil), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #2"},
		{"an issue Dispatch does not hold", fresh, linked(1, "ACME-404", &read), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1"},
		{"GitHub not read for 16 minutes", now.Add(-16 * time.Minute), linked(1, "ACME-2", &read), linked(2, "ACME-1", &read), nil, mergewindow.NotJudged, "Not judged: GitHub not read since 2026-11-29T11:44:00Z"},
		{"the holder's checks unread", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), conflicting, mergewindow.NotJudged, "Not judged: the state of #2"},
		{"the holder's checks unread and no conflict", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), nil, mergewindow.Free, freeTitle(1)},
		{"its stack unread", fresh, linked(1, "ACME-2", &read, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the stack of #1"},
		{"its stack unread and queued", fresh, linked(1, "ACME-2", &read, queued, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.Queued, queuedTitle(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := snapshotOf(row.readAt, now, row.p, row.q)
			requireKind(t, mergewindow.Evaluate(s, answer(s, row.edges...)), 1, row.kind, row.title, map[bool][]int{true: {2}}[row.kind == mergewindow.Held]...)
		})
	}
	t.Run("an unread issue without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1")
	})
	t.Run("expired repository facts without another request", func(t *testing.T) {
		s := snapshotOf(now.Add(-16*time.Minute), now, linked(1, "ACME-2", &read))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: GitHub not read since 2026-11-29T11:44:00Z")
	})
	t.Run("its own checks unread without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read, func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadChecks}
		}))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: the checks of #1 at h1")
	})
	t.Run("an unread issue at a shared head", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil), linked(2, "ACME-1", &read, atHead(headOf(1))))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1")
		s.PullRequests[1].Queued = true
		h, _ := verdictOf(t, mergewindow.Evaluate(s, nil), 1)
		if h.Conclusion != "success" || h.Title != queuedTitle(2) {
			t.Fatalf("already queued alias: conclusion=%s title=%q", h.Conclusion, h.Title)
		}
	})
	t.Run("a failed stack read cannot replace a hold with success", func(t *testing.T) {
		lower := linked(1, "ACME-3", &read)
		upper := linked(2, "ACME-2", &read, layerOf(7, "b1"))
		higher := linked(3, "ACME-1", &read)
		edges := conflictEdges(headOf(2), headOf(3))
		s := snapshotOf(fresh, now, lower, upper, higher)
		_, held := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)), 2)
		if held.Kind != mergewindow.Held || !slices.Equal(holders(held), []int{3}) {
			t.Fatalf("before the failed read, layer #2 must wait for #3: %+v", held)
		}

		// A refused read leaves the old stack and its head in the store.
		upper.Unread = []string{mergewindow.UnreadStack}
		higher.Approvals = nil
		s = snapshotOf(fresh, now, lower, upper, higher)
		h, unread := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)), 2)
		if unread.Kind != mergewindow.NotJudged || h.Conclusion != "failure" {
			t.Fatalf("layer #2 after the failed read: verdict=%+v, conclusion=%s", unread, h.Conclusion)
		}
	})
	t.Run("a missing answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
		requireKind(t, mergewindow.Evaluate(s, nil), 1, mergewindow.NotJudged, "Not judged: the conflict of #1 with #2")
	})
	t.Run("an error answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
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
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: x.p, HeadRef: "b1", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: x.p, WriteAccess: true}}})
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: x.q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "bob", Commit: x.q, WriteAccess: true}}})
			return x
		}
		notJudged := "Not judged: the state of #2"
		notJudgedChecks := func(head string) string { return "Not judged: the checks of #2 at " + head[:7] }
		t.Run("a record that cannot be read, then one, then one gone, then a settlement", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Refuse(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "a refused read", create(x.p, "failure", notJudged), create(x.q, "failure", notJudgedChecks(x.q)))
			x.h.CI.Failed(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "a record with nothing failed", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "the record expired", create(x.p, "failure", notJudged), create(x.q, "failure", notJudgedChecks(x.q)))
			x.h.Settle(2, x.q)
			x.h.Pass()
			x.w.require(t, "a settlement", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
		})
		t.Run("no record yet", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no record", create(x.p, "failure", notJudged), create(x.q, "failure", notJudgedChecks(x.q)))
		})
		t.Run("a record that cannot be read beside a clean answer", func(t *testing.T) {
			x := reconciled(t, "other.txt")
			x.h.CI.Refuse(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no conflict", create(x.p, "success", freeTitle(1)), create(x.q, "failure", notJudgedChecks(x.q)))
		})
	})
}

func TestStatusNamesItsHolderAndItsPullRequest(t *testing.T) {
	t.Parallel()
	const shared = "shared"
	t.Run("two pull requests at one head, neither ready, one held", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M"), atHead(shared), approvedEarlier), pull(2, issueRank(0, "ACME", "M"), atHead(shared), approvedEarlier), pull(3, issueRank(1, "ACME", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Free, "Held by #3")
		head, _ := verdictOf(t, verdicts, 1)
		if len(head.PullRequests) != 2 || !strings.Contains(head.Summary, "#1 (") || !strings.Contains(head.Summary, "#2 (") || !strings.Contains(head.Summary, "#3 (") {
			t.Fatalf("the shared head's summary = %q; want a line for #1 and #2, naming #3", head.Summary)
		}
	})
	t.Run("two holders", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(1, "ACME", "A")), pull(3, issueRank(0, "OTHER", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)}, edge{headOf(1), headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2, #3", 2, 3)
	})
	t.Run("an unqueued alias cannot fail a queued request's shared check", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M"), atHead(shared), queued), pull(2, issueRank(1, "ACME", "M"), atHead(shared)), pull(3, issueRank(0, "ACME", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		head, queued := verdictOf(t, verdicts, 1)
		_, alias := verdictOf(t, verdicts, 2)
		if head.Conclusion != "success" || head.Title != queuedTitle(1) || queued.Kind != mergewindow.Queued {
			t.Fatalf("the shared check is %s %q with #1 verdict %d; want queued success", head.Conclusion, head.Title, queued.Kind)
		}
		if alias.Kind != mergewindow.Held || !slices.Equal(holders(alias), []int{3}) {
			t.Fatalf("#2 has verdict %d with holders %v; want Held by #3", alias.Kind, holders(alias))
		}
		if !strings.Contains(head.Summary, "cannot hold #2 while #1 is queued") {
			t.Fatalf("the summary does not disclose the limit of the shared check: %s", head.Summary)
		}
		head, alias = verdictOf(t, mergewindow.Evaluate(s, nil), 2)
		if head.Conclusion != "success" || alias.Kind != mergewindow.NotJudged || !strings.Contains(alias.Line, "cannot hold #2 while #1 is queued") {
			t.Fatalf("an unread conflict during the queued stay gave %s, verdict %d and line %q; want success with the alias still Not judged", head.Conclusion, alias.Kind, alias.Line)
		}
		s.PullRequests[0].Queued = false
		requireKind(t, mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})), 2, mergewindow.Held, "Held by #3", 3)
	})
	// A deadlock case: ready #2 ranks highest and shares its head with ready #4; #3 ranks between
	// them and the head would add a conflict to it. Judged at #4's rank the head would be held by
	// #3, which #2 holds, and nothing would ever merge.
	t.Run("a shared head is judged at its top ready pull request's rank", func(t *testing.T) {
		s := window(pull(2, issueRank(0, "ACME", "A"), atHead(shared)), pull(3, issueRank(1, "ACME", "A")), pull(4, issueRank(2, "ACME", "A"), atHead(shared)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}, edge{headOf(3), shared}))
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, verdicts, 4, mergewindow.Free, "")
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #2", 2)
	})
	// A layer at a shared head takes the rank of the ready layer above it that needs it, and the
	// head is judged at that rank: #4 ranks above the layer #3 by their own ranks, but not above
	// the P0 #3 takes from #2. So #5, a P1 that conflicts with the head both ways, cannot hold the
	// head, and #3 holds #5 at that P0.
	t.Run("a layer at a shared head is judged at the rank it takes", func(t *testing.T) {
		s := window(pull(2, issueRank(0, "ACME", "A"), layerOf(7, "b3")), pull(3, issueRank(3, "ACME", "A"), atHead(shared), layerOf(7, "main")),
			pull(4, issueRank(2, "ACME", "A"), atHead(shared)), pull(5, issueRank(1, "ACME", "A")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(5))...))
		requireKind(t, verdicts, 3, mergewindow.Free, freeTitle(3))
		requireKind(t, verdicts, 4, mergewindow.Free, freeTitle(3))
		requireKind(t, verdicts, 5, mergewindow.Held, "Held by #3", 3)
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
		tops := []mergewindow.PullRequest{pull(1, issueRank(1, "ACME", "M"), atHead(shared)), pull(2, issueRank(1, "OTHER", "M"), atHead(shared))}
		s := window(append(tops, pull(3, issueRank(1, "ACME", "A")))...)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Free, "")
		s = window(append(tops, pull(3, issueRank(0, "ACME", "A")))...)
		verdicts = mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
	})
}

func TestStaleApprovalStillGetsAVerdict(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueRank(2, "ACME", "M"), approvedEarlier), pull(2, issueRank(1, "ACME", "A")), pull(3, issueRank(3, "ACME", "A")))
	verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)...))
	requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
	requireKind(t, verdicts, 3, mergewindow.Free, freeTitle(3))
}

func TestMergeGroupNeedsNoRead(t *testing.T) {
	t.Parallel()
	t.Run("the verdict", func(t *testing.T) {
		s := window(pull(1, issueRank(2, "ACME", "M")), pull(2, issueRank(1, "ACME", "A")))
		s.Unread, s.MergeGroups = "GitHub not read since 2026-11-29T09:00:00Z", []string{"group"}
		for _, h := range mergewindow.Evaluate(s, nil) {
			if h.Head != "group" {
				continue
			}
			if h.Conclusion != "success" || h.Title != mergeGroupTitle {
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
		if g := runs[group]; g.Conclusion != "success" || g.Title != mergeGroupTitle {
			t.Fatalf("the merge group's run = %+v, want success", g)
		}
		if p := runs[x.p]; p.Conclusion != "failure" || !strings.HasPrefix(p.Title, "Not judged: GitHub not read since ") {
			t.Fatalf("P's run = %+v, want Not judged, GitHub not read", p)
		}
	})
}
