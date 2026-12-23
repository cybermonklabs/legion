package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func headOf(n int) string { return fmt.Sprintf("h%d", n) }

func pull(n int, r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
	p := mergewindow.PullRequest{
		Number: n, Head: headOf(n), FactsHead: headOf(n), HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: headOf(n)}}, ChecksHead: headOf(n),
		PassedChecks: []string{"ci-ok"}, StackKnown: true, Rank: r,
	}
	for _, c := range change {
		c(&p)
	}
	return p
}

func changesRequested(p *mergewindow.PullRequest) {
	p.ChangesRequested = []string{"bob"}
}

func queued(p *mergewindow.PullRequest) { p.Queued = true; p.Approvals = nil }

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

func layerOf(number int, base string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.BaseRef = base
		p.Stack = &mergewindow.StackPlace{Number: number, Trunk: "main"}
	}
}

func window(prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	return mergewindow.Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
}

type edge struct{ change, protected string }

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

func asks(s mergewindow.Snapshot, head, protected string) bool {
	return slices.ContainsFunc(mergewindow.Needed(s), func(q conflicts.Question) bool { return q.Head == head && q.Protected == protected })
}

func conflictEdges(a, b string) []edge { return []edge{{a, b}, {b, a}} }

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

func holders(v mergewindow.PullRequestVerdict) []int {
	var numbers []int
	for _, h := range v.Holders {
		numbers = append(numbers, h.Number)
	}
	return numbers
}

func requireKind(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, kind mergewindow.VerdictKind, title string, holding ...int) {
	t.Helper()
	head, v := verdictOf(t, verdicts, n)
	if v.Kind != kind || !slices.Equal(holders(v), holding) || title != "" && head.Title != title {
		t.Fatalf("#%d = kind %d held by %v, head %s %q; want kind %d held by %v, title %q\nsummary:\n%s", n, v.Kind, holders(v), head.Conclusion, head.Title, kind, holding, title, head.Summary)
	}
	wantConclusion := "success"
	if slices.ContainsFunc(head.PullRequests, func(p mergewindow.PullRequestVerdict) bool {
		return p.Kind == mergewindow.Held || p.Kind == mergewindow.NotJudged || p.Kind == mergewindow.WaitsForCap || p.Kind == mergewindow.WaitsForLayer
	}) {
		wantConclusion = "failure"
	}
	if head.Conclusion != wantConclusion {
		t.Fatalf("head %s conclusion %q, want %q", head.Head, head.Conclusion, wantConclusion)
	}
}

func TestWindowHoldsOnlyConflictsAboveIt(t *testing.T) {
	t.Parallel()
	p := pull(1, issueAt("ACME", 35))
	for _, row := range []struct {
		name  string
		other mergewindow.PullRequest
		kind  mergewindow.VerdictKind
		held  []int
	}{
		{"a ready issue above it holds it", pull(2, issueAt("ACME", 29)), mergewindow.Held, []int{2}},
		{"a ready issue below it does not", pull(2, issueAt("ACME", 40)), mergewindow.Free, nil},
		{"a ready issue just below it on the board does not", pull(2, issueAt("ACME", 36)), mergewindow.Free, nil},
		{"an issue above it whose changes a writer requested does not", pull(2, issueAt("ACME", 29), changesRequested), mergewindow.Free, nil},
		{"a ready issue of another project above it on the board holds it", pull(2, issueAt("OTHER", 30)), mergewindow.Held, []int{2}},
		{"a ready issue of another project below it on the board does not", pull(2, issueAt("OTHER", 36)), mergewindow.Free, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(p, row.other)
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			title := freeTitle(1)
			if row.kind == mergewindow.Held {
				title = "Held by #2"
			}
			requireKind(t, verdicts, 1, row.kind, title, row.held...)
		})
	}
	t.Run("the issue below it is held by it", func(t *testing.T) {
		s := window(p, pull(2, issueAt("ACME", 36)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #1", 1)
	})
	t.Run("ranked below everything, it conflicts with nothing", func(t *testing.T) {
		s := window(pull(1, noIssue), pull(2, issueAt("ACME", 10)), pull(3, issueAt("OTHER", 20)))
		verdicts := mergewindow.Evaluate(s, answer(s)).Heads
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		head, _ := verdictOf(t, verdicts, 1)
		const command = "dispatch issue-update --issue KEY --external-link URL"
		if !strings.Contains(head.Summary, "a repository other than acme/widgets, add #1's URL as an external link on the Dispatch issue") ||
			!strings.Contains(head.Summary, command) {
			t.Errorf("#1's check does not explain how to link an issue in another repository:\n%s", head.Summary)
		}
		ranked, _ := verdictOf(t, verdicts, 2)
		if strings.Contains(ranked.Summary, command) {
			t.Errorf("#2 already has an issue, but its check gives link advice:\n%s", ranked.Summary)
		}
	})
	checkMode := func(s mergewindow.Snapshot) mergewindow.Snapshot {
		s.RequiredChecks = append(s.RequiredChecks, "dispatch-approval")
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
		return s
	}
	checked := func(p *mergewindow.PullRequest) {
		p.Approvals = nil
		p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success"}
	}
	t.Run("in check mode a passing approval check with no review gets its own verdict", func(t *testing.T) {
		s := checkMode(window(pull(1, issueAt("ACME", 30), checked), pull(2, issueAt("ACME", 20), checked)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		if _, v := verdictOf(t, verdicts, 2); !strings.Contains(v.Line, "; approval check dispatch-approval passed at h2)") {
			t.Fatalf("#2's line does not name its approval check: %s", v.Line)
		}
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("in check mode an unread approval check with no review is unread", func(t *testing.T) {
		unread := func(p *mergewindow.PullRequest) {
			p.Approvals, p.Unread = nil, []string{mergewindow.UnreadApprovalCheck}
		}
		s := checkMode(window(pull(1, issueAt("ACME", 30), checked), pull(2, issueAt("ACME", 20), unread)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
		requireKind(t, verdicts, 1, mergewindow.NotJudged, "Not judged: the approval check of #2 at h2")
		requireKind(t, verdicts, 2, mergewindow.NotJudged, "Not judged: the approval check of #2 at h2")
	})
}

// The window ranks two projects' issues in the one board order, and a start prerequisite at the
// rank of each unfinished issue that waits on it: each row's #1 and #2 are ready and conflict both
// ways, and #1 holds #2, which holds nothing of #1.
func TestWindowRanksIssuesOfAnyProjectsInOneOrder(t *testing.T) {
	t.Parallel()
	first, later := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	made := func(key string, at time.Time) mergewindow.DeliveryRank {
		project, _, _ := strings.Cut(key, "-")
		own := deliveryrank.Base{Issue: key, Project: project, Board: "M", CreatedAt: at}
		return rankOf(own, own)
	}
	for _, row := range []struct {
		name       string
		high, low  mergewindow.DeliveryRank
		lineOfHigh string
	}{
		{"at one board rank string, the issue made first", made("OTHER-2", first), made("ACME-9", later), "OTHER-2 at board rank M"},
		{"a board place above, across projects", issueAt("OTHER", 40), issueAt("ACME", 50), "OTHER-40 at board rank 0040"},
		{"a start prerequisite at the rank of the issue that waits on it", inherits(issueAt("ACME", 90), issueAt("OTHER", 10)), issueAt("ACME", 50),
			"ACME-90 at board rank 0090, inheriting the rank of OTHER-10 at board rank 0010, which waits on it through blocked_by"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(pull(1, row.high), pull(2, row.low))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, verdicts, 2, mergewindow.Held, "Held by #1", 1)
			requireLine(t, verdicts, 2, "#1 ("+row.lineOfHigh+"; approved at h1)")
		})
	}
}

// A hold for conflict compares effective ranks alone: a pull request of equal or lower effective
// rank holds nothing, so an issue and an unfinished prerequisite that inherits its rank hold
// nothing for each other, nor do two prerequisites of one issue, in one project or two. Each row's
// #1 and #2 are ready and conflict both ways. The last row is the boundary: Z, above the rank X
// inherits, holds X, so the rule compares ranks and spares no inheritor. Negative control: counts
// and outranks comparing by CompareRank, whose own rank orders two issues of one effective rank,
// hold X by #2 in the first row.
func TestWindowHoldsNothingAtOneEffectiveRank(t *testing.T) {
	t.Parallel()
	y := issueAt("ACME", 10)
	for _, row := range []struct {
		name          string
		first, second mergewindow.DeliveryRank
		firstHeld     bool
	}{
		{"an unfinished prerequisite and the issue it blocks", inherits(issueAt("ACME", 90), y), y, false},
		{"two prerequisites of one issue", inherits(issueAt("ACME", 90), y), inherits(issueAt("ACME", 80), y), false},
		{"a prerequisite of another project's issue", inherits(issueAt("OTHER", 90), y), y, false},
		{"an issue above the rank the prerequisite inherits holds it", inherits(issueAt("ACME", 90), y), issueAt("ACME", 5), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(pull(1, row.first), pull(2, row.second))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			if row.firstHeld {
				requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
			} else {
				requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
			}
			requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		})
	}
}

func TestQueuedPullRequestLands(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	t.Run("a queued pull request keeps its success when a conflicting higher one turns ready", func(t *testing.T) {
		p := pull(1, issueAt("ACME", 35), queued)
		before := window(p, pull(2, issueAt("ACME", 10), changesRequested))
		requireKind(t, mergewindow.Evaluate(before, answer(before, conflicting...)).Heads, 1, mergewindow.Queued, queuedTitle(1))
		after := window(p, pull(2, issueAt("ACME", 10)))
		requireKind(t, mergewindow.Evaluate(after, answer(after, conflicting...)).Heads, 1, mergewindow.Queued, queuedTitle(1))
	})
	t.Run("a queued pull request holds a lower one", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20), queued))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("a queue place not read is no queue place", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35), queued, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }), pull(2, issueAt("ACME", 10)))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)
	})
}

func TestStackJudgedByWhatItLands(t *testing.T) {
	t.Parallel()
	l1Head, l2Head, qHead := headOf(1), headOf(2), headOf(3)
	q := pull(3, issueAt("ACME", 35))
	t.Run("the upper layer's own change", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 40), layerOf(7, "main")), pull(2, issueAt("ACME", 40), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l2Head, qHead})).Heads
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Free, "")
	})
	t.Run("a lower layer the merge lands", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 40), layerOf(7, "main")), pull(2, issueAt("ACME", 40), layerOf(7, "b1")), q)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead})).Heads
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	t.Run("two layers of one stack hold nothing against each other", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 20), layerOf(7, "main")), pull(2, issueAt("ACME", 40), layerOf(7, "b1")))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(l1Head, l2Head)...)).Heads
		requireKind(t, verdicts, 1, mergewindow.Free, "")
		requireKind(t, verdicts, 2, mergewindow.Free, "")
	})
	t.Run("a bottom layer with no stack fact", func(t *testing.T) {
		l1 := pull(1, issueAt("ACME", 40), func(p *mergewindow.PullRequest) { p.StackKnown = false })
		l2 := pull(2, issueAt("ACME", 41), layerOf(7, "b1"))
		s := window(l1, l2, q)
		verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(l1Head, l2Head), edge{l1Head, qHead})...)).Heads
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		_, v := verdictOf(t, verdicts, 2)
		if v.Holders[0].Layer != 1 || !strings.Contains(v.Line, "#1") {
			t.Fatalf("#2's hold = %+v, line %q; want the layer #1 named", v.Holders, v.Line)
		}
	})
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprintf("a high top on a low base approved %t", approved), func(t *testing.T) {
			l1 := pull(1, issueAt("ACME", 40), layerOf(7, "main"))
			if !approved {
				l1.Approvals = nil
			}
			s := window(l1, pull(2, issueAt("ACME", 20), layerOf(7, "b1")), q)
			v := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead}, edge{qHead, l2Head})).Heads
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
			if approved {
				requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			}
		})
	}
	t.Run("a ready upper layer lends its rank to the lower layer it needs", func(t *testing.T) {
		a, b, c, d := headOf(1), headOf(2), headOf(3), headOf(4)
		lower := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(1, r, append([]func(*mergewindow.PullRequest){layerOf(7, "main")}, change...)...)
		}
		upper := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(2, r, append([]func(*mergewindow.PullRequest){layerOf(7, "b1")}, change...)...)
		}
		high, middle, low := issueAt("ACME", 10), issueAt("ACME", 50), issueAt("ACME", 90)
		edges := append(conflictEdges(a, c), edge{c, b})
		t.Run("the lower layer alone and the whole stack", func(t *testing.T) {
			s := window(lower(low), upper(high), pull(3, middle))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
			if asks(s, a, c) {
				t.Fatalf("Needed asks whether A adds a conflict to C, which ranks below the rank A takes from B: %+v", mergewindow.Needed(s))
			}
			_, av := verdictOf(t, v, 1)
			_, cv := verdictOf(t, v, 3)
			if !strings.Contains(av.Line, "at the rank of #2") || !strings.Contains(cv.Line, "at the rank of #2") {
				t.Fatalf("lines %q and %q; want each to say #1 is at the rank of #2", av.Line, cv.Line)
			}
		})
		t.Run("the lower layer's changes requested", func(t *testing.T) {
			s := window(lower(low, changesRequested), upper(high), pull(3, middle))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
		})
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"the lower layer read in no stack at its opening", func(p *mergewindow.PullRequest) { p.Stack = nil }},
			{"the lower layer's stack read at an older head", func(p *mergewindow.PullRequest) { p.StackKnown = false }},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(lower(low, row.change), upper(high), pull(3, middle))
				v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
				requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
				requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
				requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
				if asks(s, a, c) {
					t.Fatalf("Needed asks whether A adds a conflict to C, which ranks below the rank A takes from B: %+v", mergewindow.Needed(s))
				}
			})
		}
		for _, row := range []struct {
			name         string
			lower, upper mergewindow.PullRequest
			c            mergewindow.VerdictKind
			cTitle       string
			cHeld        []int
		}{
			{"the upper layer not ready", lower(low), upper(high, changesRequested), mergewindow.Free, freeTitle(3), nil},
			{"the upper layer no longer on it", lower(low), pull(2, high), mergewindow.Held, "Held by #2", []int{2}},
			{"the upper layer's stack read failed", lower(low), upper(high, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), mergewindow.NotJudged, "Not judged: the stack of #2", nil},
			{"the upper layer's stack read at an older head", lower(low), upper(high, func(p *mergewindow.PullRequest) { p.StackKnown = false }), mergewindow.NotJudged, "Not judged: the stack of #2", nil},
			{"the upper layer's chain broken", lower(low), upper(high, func(p *mergewindow.PullRequest) { p.BaseRef = "gone" }), mergewindow.Held, "Held by #2", []int{2}},
			{"the lower layer read now in another stack", lower(low, layerOf(8, "main")), upper(high), mergewindow.NotJudged, "Not judged: the stack of #2", nil},
			{"a fork's branch of the lower layer's name", pull(1, low, func(p *mergewindow.PullRequest) { p.HeadRef = "" }), upper(high), mergewindow.Held, "Held by #2", []int{2}},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.lower, row.upper, pull(3, middle))
				v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
				requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
				requireKind(t, v, 3, row.c, row.cTitle, row.cHeld...)
				if !asks(s, a, c) {
					t.Fatalf("Needed does not ask whether A adds a conflict to C: %+v", mergewindow.Needed(s))
				}
			})
		}
		t.Run("two pull requests on the branch the upper layer stands on", func(t *testing.T) {
			s := window(lower(low), upper(high), pull(3, middle), pull(5, low, func(p *mergewindow.PullRequest) { p.HeadRef = "b1" }))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
			requireKind(t, v, 2, mergewindow.NotJudged, "Not judged: the stack of #2")
		})
		t.Run("an unrelated pull request above the lent rank", func(t *testing.T) {
			s := window(lower(low), upper(high), pull(3, middle), pull(4, issueAt("ACME", 5)))
			v := mergewindow.Evaluate(s, answer(s, slices.Concat(edges, []edge{{a, d}})...)).Heads
			requireKind(t, v, 1, mergewindow.Held, "Held by #4", 4)
			requireKind(t, v, 2, mergewindow.Held, "Held by #4", 4)
			requireKind(t, v, 3, mergewindow.Held, "Held by #1, #2", 1, 2)
			if _, bv := verdictOf(t, v, 2); bv.Holders[0].Layer != 1 {
				t.Fatalf("#2's hold = %+v; want it through the layer #1", bv.Holders)
			}
		})
		t.Run("the lower layer's own rank above the upper's", func(t *testing.T) {
			s := window(lower(high), upper(low), pull(3, middle))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
		})
		t.Run("an upper layer of another project lends its rank", func(t *testing.T) {
			s := window(lower(issueAt("ACME", 90)), upper(issueAt("OTHER", 10)), pull(3, issueAt("ACME", 50)))
			v := mergewindow.Evaluate(s, answer(s, conflictEdges(a, c)...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
			requireLine(t, v, 3, "#1 (ACME-90 at board rank 0090, at the rank of #2 above it; approved at h1)")
		})
	})
	t.Run("a pull request at a layer's head imports no holder from its stack", func(t *testing.T) {
		const shared = "shared"
		upper := func(change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(2, issueAt("ACME", 28), append([]func(*mergewindow.PullRequest){layerOf(7, "b3")}, change...)...)
		}
		layer := pull(3, issueAt("OTHER", 28), atHead(shared), changesRequested)
		alias := pull(4, issueAt("ACME", 90), atHead(shared))
		toUpper := edge{shared, headOf(2)}
		t.Run("the layer's own stack", func(t *testing.T) {
			s := window(upper(), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireKind(t, v, 3, mergewindow.Free, freeTitle(4))
			requireKind(t, v, 4, mergewindow.Free, freeTitle(4))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			if asks(s, shared, headOf(2)) {
				t.Fatalf("Needed asks whether the shared head adds a conflict to #2: %+v", mergewindow.Needed(s))
			}
		})
		t.Run("a holder outside the stack", func(t *testing.T) {
			s := window(upper(), layer, alias, pull(5, issueAt("ACME", 10)))
			v := mergewindow.Evaluate(s, answer(s, toUpper, edge{shared, headOf(5)})).Heads
			requireKind(t, v, 3, mergewindow.Held, "Held by #5", 5)
			requireKind(t, v, 4, mergewindow.Held, "Held by #5", 5)
		})
		t.Run("the upper layer's stack not read", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.StackKnown = false }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireKind(t, v, 3, mergewindow.NotJudged, "Not judged: the stack of #2")
			requireKind(t, v, 4, mergewindow.NotJudged, "Not judged: the stack of #2")
		})
		t.Run("the upper layer's stack read failed", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireKind(t, v, 3, mergewindow.NotJudged, "Not judged: the stack of #2")
			requireKind(t, v, 4, mergewindow.NotJudged, "Not judged: the stack of #2")
		})
	})
	t.Run("a chain that reaches no open pull request is broken", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 20), layerOf(7, "gone")), q)
		requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 2, mergewindow.NotJudged, "Not judged: the stack of #2")
	})
	t.Run("through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "0040")
		h.Issue("ACME-1", "ACME", 1, "0020")
		h.Issue("ACME-2", "ACME", 2, "0030")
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
		w.require(t, "the stack's top layer", create(l2, "success", freeTitle(2)), create(q, "failure", "Held by #2"))
	})
	t.Run("the lower layer alone through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "0040")
		h.Issue("ACME-1", "ACME", 1, "0020")
		h.Issue("ACME-2", "ACME", 2, "0030")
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
	t.Run("a pull request at a layer's head through the intake", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		l3 := h.Commit(base, "l3 edits s", map[string]string{"s.txt": "l3\n"})
		l2 := h.Commit(l3, "l2 edits s again", map[string]string{"s.txt": "l2\n"})
		h.Issue("ACME-1", "ACME", 1, "0020")
		h.Issue("ACME-2", "ACME", 2, "0030")
		h.Issue("ACME-3", "ACME", 3, "0040")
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
		h.Issue("ACME-0", "ACME", 0, "0010")
		h.Open(5, "ACME-0", q, "b5", "main")
		h.Approve(5, q)
		h.Settle(5, q)
		h.Pass()
		w.require(t, "an unrelated holder", create(l2, "failure", "Held by #5"), create(l3, "failure", "Held by #5"), create(q, "success", freeTitle(5)))
	})
	t.Run("a fork's branch of a layer's name is no layer", func(t *testing.T) {
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		f := h.Commit(base, "a fork adds a file", map[string]string{"f.txt": "f\n"})
		l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
		l2 := h.Commit(l1, "l2 adds a file", map[string]string{"l2.txt": "l2\n"})
		q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
		h.Issue("ACME-3", "ACME", 3, "0040")
		h.Issue("ACME-4", "ACME", 3, "0041")
		h.Issue("ACME-1", "ACME", 1, "0020")
		h.Issue("ACME-2", "ACME", 2, "0030")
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

const boundReason = "the dependency closure exceeds the delivery rank issue limit"

func snapshotIssues() map[string]mergewindow.IssueFacts {
	facts := func(key, board string) mergewindow.IssueFacts {
		own := deliveryrank.Base{Issue: key, Project: "ACME", Board: board}
		return mergewindow.IssueFacts{Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
	}
	return map[string]mergewindow.IssueFacts{
		"ACME-1": facts("ACME-1", "A"), "ACME-2": facts("ACME-2", "B"), "ACME-3": facts("ACME-3", "C"),
		"ACME-9": {Unread: boundReason},
	}
}

func snapshotOf(readAt, now time.Time, prs ...mergewindow.SnapshotPullRequest) mergewindow.Snapshot {
	return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{
		Repo: "acme/widgets", ReadAt: &readAt, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"},
		PullRequests: prs, Issues: snapshotIssues(),
	}, now)
}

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
		{"the holder's rank past its closure's bound", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-9", &read), conflicting, mergewindow.NotJudged,
			"Not judged: the delivery rank of the Dispatch issue of #2 (" + boundReason + ")"},
		{"the holder's rank past its closure's bound and no conflict", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-9", &read), nil, mergewindow.Free, freeTitle(1)},
		{"its own rank past its closure's bound", fresh, linked(1, "ACME-9", &read), linked(2, "ACME-3", &read), nil, mergewindow.NotJudged,
			"Not judged: the delivery rank of the Dispatch issue of #1 (" + boundReason + ")"},
		{"GitHub not read for 16 minutes, so the window gives way", now.Add(-16 * time.Minute), linked(1, "ACME-2", &read), linked(2, "ACME-1", &read), nil, mergewindow.GivesWay, gaveWayPrefix + "GitHub not read since 2026-11-29T11:44:00Z"},
		{"the holder's checks unread", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), conflicting, mergewindow.NotJudged, "Not judged: the checks of #2 at h2"},
		{"the holder's checks unread and no conflict", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadChecks} }), nil, mergewindow.Free, freeTitle(1)},
		{"its stack unread", fresh, linked(1, "ACME-2", &read, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: the stack of #1"},
		{"its stack unread and queued", fresh, linked(1, "ACME-2", &read, queued, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.Queued, queuedTitle(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := snapshotOf(row.readAt, now, row.p, row.q)
			requireKind(t, mergewindow.Evaluate(s, answer(s, row.edges...)).Heads, 1, row.kind, row.title, map[bool][]int{true: {2}}[row.kind == mergewindow.Held]...)
		})
	}
	t.Run("an unread issue without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1")
	})
	t.Run("expired repository facts without another request give way", func(t *testing.T) {
		s := snapshotOf(now.Add(-16*time.Minute), now, linked(1, "ACME-2", &read))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.GivesWay, gaveWayPrefix+"GitHub not read since 2026-11-29T11:44:00Z")
	})
	t.Run("its own checks unread without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read, func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadChecks}
		}))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: the checks of #1 at h1")
	})
	t.Run("an unread issue at a shared head", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil), linked(2, "ACME-1", &read, atHead(headOf(1))))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1")
		s.PullRequests[1].Queued = true
		h, _ := verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 1)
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
		_, held := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2)
		if held.Kind != mergewindow.Held || !slices.Equal(holders(held), []int{3}) {
			t.Fatalf("before the failed read, layer #2 must wait for #3: %+v", held)
		}

		upper.Unread = []string{mergewindow.UnreadStack}
		higher.Approvals = nil
		s = snapshotOf(fresh, now, lower, upper, higher)
		h, unread := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2)
		if unread.Kind != mergewindow.NotJudged || h.Conclusion != "failure" {
			t.Fatalf("layer #2 after the failed read: verdict=%+v, conclusion=%s", unread, h.Conclusion)
		}
	})
	t.Run("a missing answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: the conflict of #1 with #2")
	})
	t.Run("an error answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
		a := answer(s)
		for key, v := range a {
			v.Verdict, v.Error = conflicts.VerdictError, "the stack is not up to date"
			a[key] = v
		}
		requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.NotJudged, "Not judged: the conflict of #1 with #2")
	})
	t.Run("through the reconcile", func(t *testing.T) {
		reconciled := func(t *testing.T, pFile string) *pair {
			x := newPairWith(t, pFile, false)
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: x.p, HeadRef: "b1", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: x.p, WriteAccess: true}}})
			x.h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: x.q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "bob", Commit: x.q, WriteAccess: true}}})
			return x
		}
		notJudgedChecks := func(head string) string { return "Not judged: the checks of #2 at " + head[:7] }
		t.Run("a record that cannot be read, then one, then one gone, then a settlement", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Refuse(x.q)
			x.h.Reconcile()
			x.h.Pass()
			run, present := x.h.GitHub.LatestCheckRun(x.p)
			var stored string
			if err := x.h.Store.Pool.QueryRow(t.Context(), `select conclusion from merge_window_verdicts where head_sha = $1`, x.p).Scan(&stored); err != nil {
				t.Fatalf("read the journal of the unread head: %v", err)
			}
			if !present || stored != run.Conclusion || stored != "failure" {
				t.Fatalf("posted unread verdict = %+v, journal conclusion = %q; want a recorded failure", run, stored)
			}
			x.w.require(t, "a refused read", create(x.p, "failure", notJudgedChecks(x.q)), create(x.q, "failure", notJudgedChecks(x.q)))
			x.h.CI.Failed(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "a record with nothing failed", retitle(x.p, "Held by #2"), create(x.q, "success", freeTitle(2)))
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "the record expired", retitle(x.p, notJudgedChecks(x.q)), create(x.q, "failure", notJudgedChecks(x.q)))
			x.h.Settle(2, x.q)
			x.h.Pass()
			x.w.require(t, "a settlement", retitle(x.p, "Held by #2"), create(x.q, "success", freeTitle(2)))
		})
		t.Run("no record yet", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.CI.Absent(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no record", create(x.p, "failure", notJudgedChecks(x.q)), create(x.q, "failure", notJudgedChecks(x.q)))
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

const gaveWayPrefix = "Could not judge, holds nothing: "

// The window gives way when the last completed repository read's start time is over 15 minutes
// old (GitHubReadBound). Before any complete read, it uses persistent merge_window_passes.watched_at,
// set by the first evaluator pass (pre-existing rows use the migration's time).
// Partial reads do not renew the time. Each head it would hold gets a success whose title and
// line say it could not judge and why. No hold applies meanwhile, a queued pull request's included,
// nor the hold of a conflicting merge-queue entry of lower rank, which holds by its queue place
// alone. A queued pull request stays queued and a merge group lands. After a fresh complete read,
// every head is judged again: the head the higher pull request holds is held again, and the
// queued one is still queued. A single pull request whose rank cannot be read while the rest
// of the repository is read still gets no new success.
//
// Negative controls each fail a row. One fails the heads after the bound.
// Another keeps the hold during the read gap.
// The third still gives way after a fresh complete read, freeing the head the higher pull request holds.
// The fourth judges the queue entry's hold before the give-way, and holds the head in the gap.
func TestWindowGivesWayWhenItCannotRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stale, fresh, read := now.Add(-16*time.Minute), now.Add(-time.Minute), now.Add(-time.Hour)
	const why = "GitHub not read since 2026-11-29T11:44:00Z"
	conflicting := conflictEdges(headOf(1), headOf(2))
	p, q, queuedQ := linked(1, "ACME-2", &read), linked(2, "ACME-1", &read), linked(2, "ACME-1", &read, queued)
	evaluate := func(s mergewindow.Snapshot) []mergewindow.HeadVerdict {
		return mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
	}
	requireGaveWay := func(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, why string) {
		t.Helper()
		head, v := verdictOf(t, verdicts, n)
		if head.Conclusion != "success" || head.Title != gaveWayPrefix+why || v.Kind == mergewindow.Held || v.Kind == mergewindow.NotJudged || len(v.Holders) != 0 ||
			!strings.Contains(v.Line, "could not judge") || !strings.Contains(v.Line, why) {
			t.Fatalf("#%d = kind %d held by %v, head %s %q, line %q; want a success whose title and line say it could not judge, and why: %s",
				n, v.Kind, holders(v), head.Conclusion, head.Title, v.Line, why)
		}
	}
	t.Run("after 15 minutes with no read, the head it would hold gives way", func(t *testing.T) {
		verdicts := evaluate(snapshotOf(stale, now, p, q))
		requireGaveWay(t, verdicts, 1, why)
		requireGaveWay(t, verdicts, 2, why)
	})
	neverRead := func(watched time.Duration) mergewindow.Snapshot {
		s := snapshotOf(fresh, now, p, q)
		unread := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: s.Repo, PullRequests: []mergewindow.SnapshotPullRequest{p, q},
			Issues: snapshotIssues()}, now)
		return mergewindow.GiveWayUnreadSince(unread, now.Add(-watched), now)
	}
	t.Run("never read, under 15 minutes since the window began reading it: no give-way", func(t *testing.T) {
		requireKind(t, evaluate(neverRead(14*time.Minute)), 1, mergewindow.NotJudged, "Not judged: GitHub not read yet")
	})
	t.Run("never read, over 15 minutes since the window began reading it: the head it would hold gives way", func(t *testing.T) {
		requireGaveWay(t, evaluate(neverRead(16*time.Minute)), 1, why)
	})
	t.Run("never read, through the evaluator: no give-way until 15 minutes after its first pass", func(t *testing.T) {
		t.Parallel()
		requireDatabaseInCI(t)
		x := newPair(t)
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		x.h.Pass()
		x.w.require(t, "the first pass of a repository never read", create(x.p, "failure", "Not judged: GitHub not read yet"), create(x.q, "failure", "Not judged: GitHub not read yet"))
		x.h.Clock.Advance(14 * time.Minute)
		x.h.Pass()
		x.w.require(t, "14 minutes later, still never read")
		x.h.Clock.Advance(2 * time.Minute)
		x.h.Pass()
		since := gaveWayPrefix + "GitHub not read since " + watched.UTC().Format(time.RFC3339)
		x.w.require(t, "16 minutes after the first pass, still never read", create(x.p, "success", since), create(x.q, "success", since))
	})
	t.Run("never read, two replicas starting 10 minutes apart give way alike", func(t *testing.T) {
		t.Parallel()
		requireDatabaseInCI(t)
		x := newPair(t)
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		first, second := x.h.Evaluator, replica(x.h.Evaluator)
		first.Pass(t.Context())
		x.w.require(t, "the first replica's first pass", create(x.p, "failure", "Not judged: GitHub not read yet"), create(x.q, "failure", "Not judged: GitHub not read yet"))
		x.h.Clock.Advance(10 * time.Minute)
		second.Pass(t.Context())
		x.w.require(t, "the second replica's first pass, 10 minutes later")
		x.h.Clock.Advance(6 * time.Minute)
		first.Pass(t.Context())
		second.Pass(t.Context())
		first.Pass(t.Context())
		since := gaveWayPrefix + "GitHub not read since " + watched.UTC().Format(time.RFC3339)
		x.w.require(t, "the second replica's minute 6, 16 minutes after the stored time", create(x.p, "success", since), create(x.q, "success", since))
		x.h.Clock.Advance(10 * time.Minute)
		second.Pass(t.Context())
		first.Pass(t.Context())
		x.w.require(t, "both replicas past 15 minutes from their own starts")
	})
	t.Run("no hold applies in the gap, a queued pull request's included, and a queued one stays queued", func(t *testing.T) {
		s := snapshotOf(stale, now, p, queuedQ)
		s.MergeGroups = []string{"group"}
		verdicts := evaluate(s)
		requireGaveWay(t, verdicts, 1, why)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
		if group := verdicts[slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == "group" })]; group.Conclusion != "success" || group.Title != mergeGroupTitle {
			t.Fatalf("the merge group in the gap = %+v, want it to land", group)
		}
	})
	t.Run("when the reads come back, every head is judged again and no queued entry leaves", func(t *testing.T) {
		requireKind(t, evaluate(snapshotOf(fresh, now, p, q)), 1, mergewindow.Held, "Held by #2", 2)
		verdicts := evaluate(snapshotOf(fresh, now, p, queuedQ))
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("a single pull request whose rank cannot be read gets no new success while the rest is read", func(t *testing.T) {
		requireKind(t, evaluate(snapshotOf(fresh, now, linked(1, "", nil), q)), 1, mergewindow.NotJudged, "Not judged: the Dispatch issue of #1")
	})
	t.Run("a head a conflicting queue entry of lower rank holds gives way in the gap", func(t *testing.T) {
		above, entry := linked(1, "ACME-1", &read), linked(2, "ACME-2", &read, queued)
		requireKind(t, evaluate(snapshotOf(fresh, now, above, entry)), 1, mergewindow.Held, "Held by #2", 2)
		verdicts := evaluate(snapshotOf(stale, now, above, entry))
		requireGaveWay(t, verdicts, 1, why)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("a pull request whose reviews were not read gives way too", func(t *testing.T) {
		reviewsUnread := func(p *mergewindow.PullRequest) { p.Approvals, p.Unread = nil, []string{mergewindow.UnreadReviews} }
		unreadQ := linked(2, "ACME-1", &read, reviewsUnread)
		verdicts := evaluate(snapshotOf(stale, now, p, unreadQ))
		requireGaveWay(t, verdicts, 2, why)
		requireGaveWay(t, verdicts, 1, why)
		requireKind(t, evaluate(snapshotOf(fresh, now, p, unreadQ)), 2, mergewindow.NotJudged, "Not judged: the reviews of #2")
	})
}

// No event marks the moment a repository gives way, so the evaluator's pass is due then: a pass
// before that moment answers it as its next pass, the first moment past GitHubReadBound after the
// start of the last complete read or, before any complete read, after watched_at, whether the pass
// judged the repository or skipped its unchanged input; and the pass at that moment posts the
// give-way. A complete read before it wakes the evaluator itself (dispatch_merge_window).
// Negative control: answering PassInterval alone, the pass at minute 14 answers minute 19, four
// minutes after the window should have given way, and the first two rows fail; dropping the wake of
// a repository once its judgement in the pass fails answers a later moment, and the third row
// fails.
func TestEvaluatorGivesWayAtTheBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	requireNext := func(t *testing.T, step string, next, bound time.Time) {
		t.Helper()
		if next.After(bound) {
			t.Fatalf("%s answers its next pass at %s, after %s, the first moment past GitHubReadBound",
				step, next.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
		}
	}
	t.Run("after the last complete read", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Approve(2, x.q)
		read := time.Now().UTC().Truncate(time.Second)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = $1`, read); err != nil {
			t.Fatalf("set the start of the last complete read: %v", err)
		}
		x.h.Clock = clocktest.New(read.Add(14 * time.Minute))
		x.h.Evaluator.Clock = x.h.Clock
		bound := read.Add(mergewindow.GitHubReadBound + time.Nanosecond)
		next := x.h.Pass()
		x.w.require(t, "the pass 14 minutes after the read began", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
		requireNext(t, "the pass 14 minutes after the read began", next, bound)
		x.h.Clock.Advance(30 * time.Second)
		next = x.h.Pass()
		x.w.require(t, "the pass of the unchanged input 30 seconds later")
		requireNext(t, "the pass of the unchanged input 30 seconds later", next, bound)
		x.h.Clock.Set(next)
		x.h.Pass()
		since := gaveWayPrefix + "GitHub not read since " + read.Format(time.RFC3339)
		x.w.require(t, "the pass at the moment the last one answered", create(x.p, "success", since), retitle(x.q, since))
	})
	t.Run("before any complete read", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		bound := watched.Add(mergewindow.GitHubReadBound + time.Nanosecond)
		x.h.Pass()
		x.w.require(t, "the first pass of a repository never read", create(x.p, "failure", "Not judged: GitHub not read yet"), create(x.q, "failure", "Not judged: GitHub not read yet"))
		x.h.Clock.Advance(14 * time.Minute)
		next := x.h.Pass()
		x.w.require(t, "the pass of the unchanged input 14 minutes later")
		requireNext(t, "the pass of the unchanged input 14 minutes later", next, bound)
		x.h.Clock.Set(next)
		x.h.Pass()
		since := gaveWayPrefix + "GitHub not read since " + watched.Format(time.RFC3339)
		x.w.require(t, "the pass at the moment the last one answered", create(x.p, "success", since), create(x.q, "success", since))
	})
	t.Run("a repository whose judgement fails", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		start := time.Now().UTC().Truncate(time.Second)
		h.Clock = clocktest.New(start)
		h.Evaluator.Clock = h.Clock
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		read := start.Add(3*time.Second - mergewindow.GitHubReadBound)
		bound := read.Add(mergewindow.GitHubReadBound + time.Nanosecond)
		held, free, changed := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
		failed := func(p *mergewindow.PullRequest) { p.FailedChecks = []string{"ci-ok"} }
		prs := map[string][]mergewindow.SnapshotPullRequest{
			"o/r": {{PullRequest: pull(1, mergewindow.DeliveryRank{}, atHead(held), failed)}},
		}
		h.Evaluator.Repos = []string{"o/r", "o/q"}
		h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			readAt := start
			if repo == "o/r" {
				readAt = read
			}
			return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: repo, ReadAt: &readAt, DefaultBranch: "main", BaseSHA: base,
				RequiredChecks: []string{"ci-ok"}, PullRequests: prs[repo]}, now), nil
		}
		h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
		h.Pass()
		w.require(t, "the pass whose post of o/r's failure GitHub answered 502")
		prs["o/q"] = []mergewindow.SnapshotPullRequest{{PullRequest: pull(1, mergewindow.DeliveryRank{}, atHead(free), failed), CheckedAt: &start}}
		prs["o/r"] = append(prs["o/r"], mergewindow.SnapshotPullRequest{PullRequest: pull(2, mergewindow.DeliveryRank{}, atHead(changed), failed)})
		release := refuseVerdictReads(t, h, "o/r")
		h.Clock.Advance(time.Second)
		next := h.Pass()
		step := fmt.Sprintf("the pass at %s, which could not read the changed o/r's posted verdicts", h.Clock.Now().Format(time.RFC3339Nano))
		w.require(t, step, create(free, "success", freeTitle(1)))
		requireNext(t, step, next, bound)
		release()
		h.Clock.Set(next)
		h.Pass()
		since := gaveWayPrefix + "GitHub not read since " + read.Format(time.RFC3339)
		w.require(t, "the pass at the moment the last one answered", create(held, "success", since), create(changed, "success", since))
	})
}

func TestStatusNamesItsHolderAndItsPullRequest(t *testing.T) {
	t.Parallel()
	const shared = "shared"
	t.Run("two pull requests at one head, neither ready, one held", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35), atHead(shared), changesRequested), pull(2, issueAt("ACME", 15), atHead(shared), changesRequested), pull(3, issueAt("ACME", 20)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...)).Heads
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Free, "Held by #3")
		head, _ := verdictOf(t, verdicts, 1)
		if len(head.PullRequests) != 2 || !strings.Contains(head.Summary, "#1 (") || !strings.Contains(head.Summary, "#2 (") || !strings.Contains(head.Summary, "#3 (") {
			t.Fatalf("the shared head's summary = %q; want a line for #1 and #2, naming #3", head.Summary)
		}
	})
	t.Run("two holders", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20)), pull(3, issueAt("OTHER", 10)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)}, edge{headOf(1), headOf(3)})).Heads
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2, #3", 2, 3)
	})
	t.Run("an unqueued alias cannot fail a queued request's shared check", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35), atHead(shared), queued), pull(2, issueAt("ACME", 25), atHead(shared)), pull(3, issueAt("ACME", 10)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads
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
		head, alias = verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 2)
		if head.Conclusion != "success" || alias.Kind != mergewindow.NotJudged || !strings.Contains(alias.Line, "cannot hold #2 while #1 is queued") {
			t.Fatalf("an unread conflict during the queued stay gave %s, verdict %d and line %q; want success with the alias still Not judged", head.Conclusion, alias.Kind, alias.Line)
		}
		s.PullRequests[0].Queued = false
		requireKind(t, mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads, 2, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a shared head is judged at its top ready pull request's rank", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 10), atHead(shared)), pull(3, issueAt("ACME", 20)), pull(4, issueAt("ACME", 30), atHead(shared)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}, edge{headOf(3), shared})).Heads
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, verdicts, 4, mergewindow.Free, "")
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("a layer at a shared head is judged at the rank it takes", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 10), layerOf(7, "b3")), pull(3, issueAt("ACME", 40), atHead(shared), layerOf(7, "main")),
			pull(4, issueAt("ACME", 30), atHead(shared)), pull(5, issueAt("ACME", 20)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(5))...)).Heads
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
		head, _ := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 1)
		if lines := strings.Count(head.Summary, "\n\n") + 1; len(head.Summary) > mergewindow.MaxSummaryBytes || lines >= len(prs) || lines < 2 {
			t.Fatalf("the summary of 1500 pull requests at one head is %d bytes in %d lines; want at most %d bytes, and fewer lines than pull requests",
				len(head.Summary), lines, mergewindow.MaxSummaryBytes)
		}
	})
	t.Run("tied tops: held only when every top is held", func(t *testing.T) {
		tops := []mergewindow.PullRequest{pull(1, issueAt("ACME", 25), atHead(shared)), pull(2, issueAt("ACME", 25), atHead(shared))}
		s := window(append(tops, pull(3, issueAt("ACME", 30)))...)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Free, "")
		s = window(append(tops, pull(3, issueAt("ACME", 10)))...)
		verdicts = mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #3", 3)
		requireKind(t, verdicts, 2, mergewindow.Held, "Held by #3", 3)
	})
}

func TestAPullRequestNotReadyByItsReviewsStillGetsAVerdict(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 35), changesRequested), pull(2, issueAt("ACME", 20)), pull(3, issueAt("ACME", 40)))
	verdicts := mergewindow.Evaluate(s, answer(s, append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)...)).Heads
	requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
	requireKind(t, verdicts, 3, mergewindow.Free, freeTitle(3))
}

// A pull request whose reviews were not read may hold an approval no read has returned yet, as
// when a writer's later review event overwrote the approval a writers-only read returned: it gets
// a verdict, Not judged, so the head it shares with #2 posts no success on #2's verdict alone.
// Negative control: a subject rule that asks for an approval read gives #1 no verdict, and the
// shared head succeeds on #2.
func TestAPullRequestWhoseReviewsAreUnreadIsNotJudged(t *testing.T) {
	t.Parallel()
	reviewsUnread := func(p *mergewindow.PullRequest) { p.Approvals, p.Unread = nil, []string{mergewindow.UnreadReviews} }
	s := window(pull(1, issueAt("ACME", 10), reviewsUnread), pull(2, issueAt("ACME", 20), atHead(headOf(1))))
	verdicts := mergewindow.Evaluate(s, answer(s)).Heads
	requireKind(t, verdicts, 1, mergewindow.NotJudged, "")
	requireKind(t, verdicts, 2, mergewindow.Free, "")
}

// A status that waits on a fact of another pull request names that pull request, the fact and the
// answer of the read that left the fact unread, as the pull request's own status does, and shows
// no answer against another fact. #2 (P1) is approved, and its change conflicts with #1's (P2), so
// #1's verdict waits on #2's. Each row leaves facts of #2 unread with their answers: the lines of
// #1 and, where #2 is a subject of the window, of #2 name the fact that decides #2's readiness and
// that fact's answer alone, cut at 200 characters, and the titles name the fact alone. Negative
// control: a judge that names "the state of #2", or shows the answer of one fact of #2 beside
// another, fails its row.
func TestWindowNamesTheUnreadFactAndItsCause(t *testing.T) {
	t.Parallel()
	const (
		reviews = "GitHub answered no pull request for page 2 of its reviews"
		checks  = "no CI record of the head"
		stack   = "GitHub answered FORBIDDEN: Resource not accessible by integration"
		queue   = "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query."
	)
	long := strings.Repeat("a", 199) + "bcd"
	for _, row := range []struct {
		name   string
		unread []string
		causes map[string]string
		change func(*mergewindow.PullRequest)
		fact   string
		shown  string
		hidden string
		judged []int
	}{
		{"its reviews", []string{mergewindow.UnreadReviews}, map[string]string{mergewindow.UnreadReviews: reviews}, nil,
			"the reviews of #2", reviews, "", []int{1, 2}},
		{"its checks", []string{mergewindow.UnreadChecks}, map[string]string{mergewindow.UnreadChecks: checks}, nil,
			"the checks of #2 at h2", checks, "", []int{1, 2}},
		{"its reviews and its checks, for two answers", []string{mergewindow.UnreadChecks, mergewindow.UnreadReviews},
			map[string]string{mergewindow.UnreadReviews: reviews, mergewindow.UnreadChecks: checks}, nil,
			"the reviews of #2", reviews, checks, []int{1, 2}},
		{"its checks, beside an answer of its reviews alone", []string{mergewindow.UnreadChecks},
			map[string]string{mergewindow.UnreadReviews: reviews}, nil,
			"the checks of #2 at h2", "", reviews, []int{1, 2}},
		{"its stack, off the default branch", []string{mergewindow.UnreadStack}, map[string]string{mergewindow.UnreadStack: stack},
			func(p *mergewindow.PullRequest) { p.BaseRef = "feature" }, "the stack of #2", stack, "", []int{1, 2}},
		{"its queue place", []string{mergewindow.UnreadQueue}, map[string]string{mergewindow.UnreadQueue: queue},
			func(p *mergewindow.PullRequest) { p.Approvals = nil }, "the queue of #2", queue, "", []int{1}},
		{"an answer past 200 characters", []string{mergewindow.UnreadReviews}, map[string]string{mergewindow.UnreadReviews: long}, nil,
			"the reviews of #2", strings.Repeat("a", 199) + "b…", "bc", []int{1, 2}},
		{"no answer recorded", []string{mergewindow.UnreadReviews}, nil, nil, "the reviews of #2", "", "(", []int{1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
				p.Unread, p.UnreadCauses = row.unread, row.causes
				if row.change != nil {
					row.change(p)
				}
			}))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			named := row.fact + "."
			if row.shown != "" {
				named = row.fact + " (" + row.shown + ")."
			}
			for _, n := range row.judged {
				requireKind(t, verdicts, n, mergewindow.NotJudged, "Not judged: "+row.fact)
				_, v := verdictOf(t, verdicts, n)
				if !strings.Contains(v.Line, "Not read: "+named) {
					t.Errorf("#%d's line = %q, want it to read %q", n, v.Line, "Not read: "+named)
				}
				if row.hidden != "" && strings.Contains(strings.TrimPrefix(v.Line, fmt.Sprintf("#%d (", n)), row.hidden) {
					t.Errorf("#%d's line = %q, want no %q in it", n, v.Line, row.hidden)
				}
			}
		})
	}
	t.Run("give-way keeps each unread fact and its cause after the unread-since text", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30), func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadChecks}
				p.UnreadCauses = map[string]string{mergewindow.UnreadChecks: checks}
			}),
			pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadReviews}
				p.UnreadCauses = map[string]string{mergewindow.UnreadReviews: long}
			}),
			pull(3, issueAt("ACME", 40), func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.Unread = []string{mergewindow.UnreadQueue}
				p.UnreadCauses = map[string]string{mergewindow.UnreadQueue: queue}
			}),
			pull(4, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				p.BaseRef = "feature"
				p.Unread = []string{mergewindow.UnreadStack}
				p.UnreadCauses = map[string]string{mergewindow.UnreadStack: stack}
			}),
		)
		s.Unread, s.GiveWay = "GitHub not read since 2026-11-29T11:44:00Z", true
		verdicts := mergewindow.Evaluate(s, nil).Heads
		requireKind(t, verdicts, 1, mergewindow.GivesWay, "Could not judge, holds nothing: GitHub not read since 2026-11-29T11:44:00Z")
		head, _ := verdictOf(t, verdicts, 1)
		want := "Not read: GitHub not read since 2026-11-29T11:44:00Z; " +
			"the checks of #1 at h1 (" + checks + "); " +
			"the reviews of #2 (" + strings.Repeat("a", 199) + "b…); " +
			"the queue of #3 (" + queue + "); " +
			"the stack of #4 (" + stack + ")."
		if !strings.Contains(head.Summary, want) {
			t.Fatalf("the give-way summary = %q, want %q", head.Summary, want)
		}
	})
}

// A holder that a fact it read already keeps from ready holds nothing, whatever the fact it did not
// read turns out to say, so a lower pull request whose change conflicts with it is judged as though
// it were not there, and the window asks nothing of their changes; the holder's own verdict still
// names its own unread fact. In each row #2 outranks #1, their changes conflict, and one fact of
// #2's was not read: its reviews, its state (also as facts read at an older head), its code owners,
// a rule of its base, or in check mode its approval check. In the "free" rows a required check at
// #2's head, read there, failed, still runs, has no run, or, with the merge bot's strict head
// checks, did not succeed. In the control rows #2 may still become ready, so #1 stays Not judged on
// it: its checks passed, its checks were read at an older head only, its queue place was not read
// (a queued pull request is ready whatever its checks say), or its checks are the fact not read. A
// member of the merge bot's group in flight holds #1 at any rank, so #1 is held, not freed.
// Negative control: a window that lets every holder with an unread fact make lower pull requests
// Not judged, as before this rule, fails each "free" row.
func TestAHolderSettledNotReadyByAReadFactHoldsNothing(t *testing.T) {
	t.Parallel()
	checkMode := func(s *mergewindow.Snapshot) {
		s.RequiredChecks = append(s.RequiredChecks, "dispatch-approval")
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
	}
	strict := func(s *mergewindow.Snapshot) { s.BotHeadChecks = true }
	unread := func(facts ...string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, facts...) }
	}
	ciOK := func(passed, failed, running []string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			p.PassedChecks, p.FailedChecks, p.RunningChecks = passed, failed, running
		}
	}
	failed := ciOK(nil, []string{"ci-ok"}, nil)
	for _, row := range []struct {
		name     string
		snapshot func(*mergewindow.Snapshot)
		lower    []func(*mergewindow.PullRequest)
		holder   []func(*mergewindow.PullRequest)
		own      string
		free     bool
		heldBy   int
	}{
		{name: "its reviews unread, ci-ok failed at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), failed},
			own: "Not judged: the reviews of #2", free: true},
		{name: "its reviews unread, ci-ok still running at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), ciOK(nil, nil, []string{"ci-ok"})},
			own: "Not judged: the reviews of #2", free: true},
		{name: "its reviews unread, ci-ok with no run at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), ciOK(nil, nil, nil)},
			own: "Not judged: the reviews of #2", free: true},
		{name: "its state unread, ci-ok failed at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadState), failed},
			own: "Not judged: the state of #2 at h2", free: true},
		{name: "its facts read at an older head, ci-ok failed at its head", holder: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.FactsHead = "h0" }, failed},
			own: "Not judged: the state of #2 at h2", free: true},
		{name: "in check mode its approval check unread, ci-ok failed at its head", snapshot: checkMode,
			lower: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success"}
			}},
			holder: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.Approvals = nil }, unread(mergewindow.UnreadApprovalCheck), failed},
			own:    "Not judged: the approval check of #2 at h2", free: true},
		{name: "with strict head checks, its reviews unread, ci-ok passed but not successful at its head", snapshot: strict,
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews)},
			own:    "Not judged: the reviews of #2", free: true},
		{name: "control: its reviews unread, ci-ok passed at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews)},
			own: "Not judged: the reviews of #2"},
		{name: "control: with strict head checks, its reviews unread, ci-ok successful at its head", snapshot: strict,
			lower:  []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{"ci-ok"} }},
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{"ci-ok"} }},
			own:    "Not judged: the reviews of #2"},
		{name: "control: its reviews unread, ci-ok failed at an older head only", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), failed, func(p *mergewindow.PullRequest) { p.ChecksHead = "h0" }},
			own: "Not judged: the reviews of #2"},
		{name: "control: its reviews and its queue place unread, ci-ok failed at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews, mergewindow.UnreadQueue), failed},
			own: "Not judged: the reviews of #2"},
		{name: "control: its checks unread, ci-ok failed at its head", holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadChecks), failed},
			own: "Not judged: the checks of #2 at h2"},
		{name: "its base turns on require_last_push_approval, ci-ok failed at its head",
			holder: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.ReviewRules.LastPushApproval = true }, failed},
			own:    "Not judged: the rule require_last_push_approval of #2's base", free: true},
		{name: "control: its base turns on require_last_push_approval, ci-ok passed at its head",
			holder: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.ReviewRules.LastPushApproval = true }},
			own:    "Not judged: the rule require_last_push_approval of #2's base"},
		{name: "with strict head checks, its code owners unread, ci-ok passed but not successful at its head", snapshot: strict,
			lower:  []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) { p.SuccessfulChecks = []string{"ci-ok"} }},
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadCodeOwners)},
			own:    "Not judged: the code owners of #2", free: true},
		{name: "control: a member of the merge bot's group in flight at its head, its reviews unread, ci-ok failed at its head",
			snapshot: func(s *mergewindow.Snapshot) {
				s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 2, Head: "h2"}}, Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}}
			},
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviews), failed},
			own:    "Not judged: the reviews of #2", heldBy: 2},
		{name: "with strict head checks in check mode, its approval check unread, ci-ok successful but its approval check not",
			snapshot: func(s *mergewindow.Snapshot) { checkMode(s); strict(s) },
			lower: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success"}
				p.SuccessfulChecks = []string{"ci-ok", "dispatch-approval"}
			}},
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadApprovalCheck), func(p *mergewindow.PullRequest) {
				p.Approvals, p.SuccessfulChecks = nil, []string{"ci-ok"}
			}},
			own: "Not judged: the approval check of #2 at h2", free: true},
		{name: "control: with strict head checks in check mode, its approval check unread, ci-ok and its approval check successful",
			snapshot: func(s *mergewindow.Snapshot) { checkMode(s); strict(s) },
			lower: []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success"}
				p.SuccessfulChecks = []string{"ci-ok", "dispatch-approval"}
			}},
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadApprovalCheck), func(p *mergewindow.PullRequest) {
				p.Approvals, p.SuccessfulChecks = nil, []string{"ci-ok", "dispatch-approval"}
			}},
			own: "Not judged: the approval check of #2 at h2"},
		{name: "with strict head checks, its review rules unread, ci-ok passed but not successful at its head", snapshot: strict,
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviewRules)},
			own:    "Not judged: the review rules of #2's base", free: true},
		{name: "control: its review rules unread, ci-ok passed at its head",
			holder: []func(*mergewindow.PullRequest){unread(mergewindow.UnreadReviewRules)},
			own:    "Not judged: the review rules of #2's base"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 30), row.lower...), pull(2, issueAt("ACME", 20), row.holder...))
			if row.snapshot != nil {
				row.snapshot(&s)
			}
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 2, mergewindow.NotJudged, row.own)
			if row.free {
				requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
				if asks(s, headOf(1), headOf(2)) {
					t.Fatalf("the window asks whether #1's change conflicts with #2's, which holds nothing")
				}
				return
			}
			if row.heldBy != 0 {
				requireKind(t, verdicts, 1, mergewindow.Held, "", row.heldBy)
				return
			}
			requireKind(t, verdicts, 1, mergewindow.NotJudged, row.own)
		})
	}
}

func TestMergeGroupNeedsNoRead(t *testing.T) {
	t.Parallel()
	t.Run("the verdict", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20)))
		s.Unread, s.MergeGroups = "GitHub not read since 2026-11-29T09:00:00Z", []string{"group"}
		for _, h := range mergewindow.Evaluate(s, nil).Heads {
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
		if p := runs[x.p]; p.Conclusion != "success" || !strings.HasPrefix(p.Title, gaveWayPrefix+"GitHub not read since ") {
			t.Fatalf("P's run = %+v, want the window's give-way, GitHub not read", p)
		}
	})
}
