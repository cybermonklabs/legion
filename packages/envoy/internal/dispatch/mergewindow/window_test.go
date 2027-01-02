package mergewindow_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// headOf is pull request #n's head in these tests' snapshots.
func headOf(n int) string { return fmt.Sprintf("h%d", n) }

func pull(n int, r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
	head := headOf(n)
	p := mergewindow.PullRequest{
		Number: n, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main",
		ChecksHead: head, PassedChecks: []string{"ci-ok"}, StackKnown: true, Rank: r,
	}
	mergewindowtest.SetGitHubInputs(&p, "base")
	for _, c := range change {
		c(&p)
	}
	return p
}

func changesRequested(p *mergewindow.PullRequest) {
	p.GitHubReadiness.Review = "CHANGES_REQUESTED"
}

func reviewRequired(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "REVIEW_REQUIRED" }

func unreadReview(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "" }

func unreadChecks(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks = nil }

func restoreChecks(p *mergewindow.PullRequest) {
	p.GitHubReadiness.HeadChecks = &mergewindow.GitHubReadinessChecks{
		Commit: p.Head, Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: mergewindowtest.RequiredCheckApp, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"},
		},
	}
}

func headCIOKPending(p *mergewindow.PullRequest) {
	o := p.GitHubReadiness
	o.MergeChecks.Contexts = append(o.MergeChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: "ci-ok", App: mergewindowtest.RequiredCheckApp, Run: 2, State: "COMPLETED", Conclusion: "SUCCESS",
	})
	o.HeadChecks.Contexts[0].State, o.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
}

func strictBot(s *mergewindow.Snapshot) {
	s.BotRoute, s.BotHeadChecks, s.Admission = true, true, mergewindow.RequireHeadCIOK
}

func queued(p *mergewindow.PullRequest) { p.Queued = true; reviewRequired(p) }

// atHead moves a pull request to head, its facts and its checks with it.
func atHead(head string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.Head, p.FactsHead, p.ChecksHead = head, head, head
		p.GitHubReadiness.Head = head
		p.GitHubReadiness.HeadChecks.Commit = head
	}
}

// layerOf makes a pull request a layer of stack number based on branch base, with trunk main.
func layerOf(number int, base string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.BaseRef = base
		p.GitHubReadiness.BaseRef = base
		if base != "main" {
			p.GitHubReadiness.Base = ""
		}
		p.Stack = &mergewindow.StackPlace{Number: number, Trunk: "main"}
	}
}

// window is a snapshot of acme/widgets, whose rules require ci-ok, holding prs.
func window(prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	return windowAt("base", prs...)
}

func windowAt(base string, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	prs = slices.Clone(prs)
	for i := range prs {
		p := &prs[i]
		o := p.GitHubReadiness
		if o == nil || o.BaseRef != p.BaseRef {
			continue
		}
		if p.BaseRef == "main" && o.Base == "base" {
			copy := *o
			copy.Base = base
			p.GitHubReadiness = &copy
		} else if o.Base == "" {
			for _, lower := range prs {
				if lower.HeadRef == p.BaseRef {
					copy := *o
					copy.Base = lower.Head
					p.GitHubReadiness = &copy
					break
				}
			}
		}
	}
	return mergewindow.Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: base, RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
}

// edge says landing the head change adds a conflict to the head protected.
type edge struct{ change, protected string }

// answer is the conflict worker's answer to every question Needed asks of s: a conflict in
// s.txt for each question an edge names, by its head and its protected head, and clean
// otherwise. A question Needed does not ask gets no answer, so a verdict that needs one it
// did not ask is Not judged.
func answer(s mergewindow.Snapshot, edges ...edge) mergewindow.Answers {
	return answerOf(s.BaseSHA, mergewindow.Needed(s), edges...)
}

// answerOf is answer of the questions needed, at base: a table that asks and evaluates one window
// (mergewindow.PassWindow) answers what that window needs.
func answerOf(base string, needed []conflicts.Question, edges ...edge) mergewindow.Answers {
	a := mergewindow.Answers{}
	for _, q := range needed {
		verdict, files := conflicts.VerdictClean, []string{}
		if slices.Contains(edges, edge{q.Head, q.Protected}) {
			verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		a[mergewindow.ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	return a
}

// asks is whether Needed asks of s whether landing head, on any layer below it, adds a conflict
// to protected.
func asks(s mergewindow.Snapshot, head, protected string) bool {
	return slices.ContainsFunc(mergewindow.Needed(s), func(q conflicts.Question) bool { return q.Head == head && q.Protected == protected })
}

func inParallel(n int, worker func() func(k int)) {
	var next atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			do := worker()
			for k := int(next.Add(1) - 1); k < n; k = int(next.Add(1) - 1) {
				do(k)
			}
		})
	}
	workers.Wait()
}

func TestStagedConflictQuestionsPrecedeTheOrdinaryBacklog(t *testing.T) {
	t.Parallel()
	const first, second = 131, 132
	var pulls []mergewindow.PullRequest
	for n := 1; n <= second; n++ {
		pulls = append(pulls, pull(n, mergewindow.DeliveryRank{Known: true}))
	}
	s := window(pulls...)
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{
		{Number: 1, Head: "a former head"},
		{Number: first, Head: headOf(first)},
		{Number: second, Head: headOf(second)},
	}}
	got := mergewindow.Needed(s)
	if len(got) <= 4*64 {
		t.Fatalf("only %d questions: fixture needs more than a wave of four worker requests", len(got))
	}
	want := []conflicts.Question{
		{Head: headOf(first), Protected: headOf(second)},
		{Head: headOf(second), Protected: headOf(first)},
	}
	if !slices.Equal(got[:2], want) {
		t.Fatalf("first questions = %+v; want the two current staged comparisons %+v", got[:2], want)
	}
	if len(got) != 2*130+2 || slices.Contains(got[2:], want[0]) || slices.Contains(got[2:], want[1]) {
		t.Fatalf("got %d questions or repeated a staged comparison; want 262 distinct questions", len(got))
	}
}

func TestTopSubjectAtAStagedMembersHeadGetsPriority(t *testing.T) {
	t.Parallel()
	const peer, staged, sibling = 130, 131, 132
	var pulls []mergewindow.PullRequest
	for n := 1; n < peer; n++ {
		pulls = append(pulls, pull(n, mergewindow.DeliveryRank{Known: true}))
	}
	pulls = append(pulls, pull(peer, issueAt("ACME", 10)),
		pull(staged, mergewindow.DeliveryRank{Known: true}),
		pull(sibling, issueAt("ACME", 35), atHead(headOf(staged))))
	s := window(pulls...)
	s.Bot = &mergewindow.BotFacts{
		InFlight: []mergewindow.HeadRef{{Number: staged, Head: headOf(staged)}},
		Takes:    map[int]mergewindow.BotTake{peer: {Take: true}},
	}
	want := conflicts.Question{Head: headOf(staged), Protected: headOf(peer)}
	got := mergewindow.Needed(s)
	if len(got) < 2 || !slices.Contains(got, want) {
		t.Fatalf("fixture has no rank-based question from the staged head's top subject: %+v", got)
	}
	if got[0] != want || slices.Contains(got[1:], want) {
		t.Fatalf("top subject's question = index %d, want first and unique", slices.Index(got, want))
	}
	_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{want.Head, want.Protected})).Heads, staged)
	if v.Kind != mergewindow.Held || !slices.Equal(holders(v), []int{peer}) {
		t.Fatalf("top subject's answer did not determine the staged member's verdict: %+v", v)
	}
}

// conflictEdges is an edge each way between a and b.
func conflictEdges(a, b string) []edge { return []edge{{a, b}, {b, a}} }

// verdictOf is pull request #n's verdict and its head's, failing the test where n has none.
func verdictOf(t *testing.T, verdicts []mergewindow.HeadVerdict, n int) (mergewindow.HeadVerdict, mergewindow.PullRequestVerdict) {
	t.Helper()
	for _, h := range verdicts {
		for _, p := range h.PullRequests {
			if p.Number == n && p.Kind != mergewindow.MergeGroup {
				requireNamed(t, p)
				return h, p
			}
		}
	}
	t.Fatalf("no verdict of #%d among %+v", n, verdicts)
	return mergewindow.HeadVerdict{}, mergewindow.PullRequestVerdict{}
}

func TestWindowLimitsOnlyRelevantReplayFacts(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{pull(10, issueAt("ACME", 30))}
	var edges []edge
	var want []string
	for n := 11; n <= 15; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n), capOwnersUnread.apply))
		edges = append(edges, edge{headOf(10), headOf(n)})
		want = append(want, fmt.Sprintf("the required checks of #%d", n))
	}
	s := window(prs...)
	requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
	h, v := verdictOf(t, evaluate(s, edges...).Heads, 10)
	if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
		t.Fatalf("#10 = kind %d with %q, title %q; want Not judged on all five relevant facts %q", v.Kind, v.Unread, h.Title, want)
	}
}

func TestUnreadRankLoanLimit(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"shared head", "queue cap"} {
		t.Run(scenario, func(t *testing.T) {
			for _, n := range []int{4, 5} {
				t.Run(fmt.Sprintf("%d lenders", n), func(t *testing.T) {
					prs := []mergewindow.PullRequest{
						pull(1, issueAt("ACME", 90), layerOf(5, "main")),
						pull(2, issueAt("ACME", 50)),
						pull(3, issueAt("ACME", 1)),
					}
					if scenario == "shared head" {
						atHead(headOf(1))(&prs[1])
					}
					var want []string
					base := "b1"
					for k := range n {
						number := 11 + k
						prs = append(prs, pull(number, issueAt("ACME", 10+k), layerOf(5, base), unreadChecks))
						base = fmt.Sprintf("b%d", number)
						want = append(want, fmt.Sprintf("the required checks of #%d", number))
					}
					s := window(prs...)
					subjects := []int{1, 2}
					stable := 1
					if scenario == "queue cap" {
						s.QueueCap = 1
						stable = 3
					}
					heads := mergewindow.Evaluate(s, answer(s)).Heads
					if scenario == "queue cap" {
						requireKind(t, heads, stable, mergewindow.Free, "")
					} else if n == 4 {
						requireHeadKind(t, heads, stable, "success", mergewindow.Free, "")
					}
					if n == 4 {
						return
					}
					for _, subject := range subjects {
						h, v := verdictOf(t, heads, subject)
						if v.Kind != mergewindow.NotJudged || h.Conclusion != "action_required" || !slices.Equal(v.Unread, want) {
							t.Errorf("#%d = kind %d, %s on %q; want Not judged, action_required, on %q", subject, v.Kind, h.Conclusion, v.Unread, want)
						}
					}
				})
			}
		})
	}
}

func TestUnreadReadinessVerdicts(t *testing.T) {
	t.Parallel()
	checksUnread := unreadChecks
	reviewsUnread := unreadReview
	t.Run("lower layer limit", func(t *testing.T) {
		stack := func(lower int, subject ...func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			var prs []mergewindow.PullRequest
			base := "main"
			for n := 11; n < 11+lower; n++ {
				prs = append(prs, pull(n, issueAt("ACME", 30+n), layerOf(5, base), checksUnread))
				base = fmt.Sprintf("b%d", n)
			}
			return window(append(prs, pull(11+lower, issueAt("ACME", 10), append([]func(*mergewindow.PullRequest){layerOf(5, base)}, subject...)...))...)
		}
		t.Run("four lower layers can agree on Free", func(t *testing.T) {
			s := stack(4)
			requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 15, mergewindow.Free, freeTitle(15))
		})
		t.Run("five lower layers exceed the limit even without a hold", func(t *testing.T) {
			s := stack(5)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 16)
			want := []string{"the required checks of #11", "the required checks of #12", "the required checks of #13", "the required checks of #14", "the required checks of #15"}
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) || h.Conclusion != "action_required" {
				t.Fatalf("got %v, %q, %s; want Not judged on %q, action_required", v.Kind, v.Unread, h.Conclusion, want)
			}
		})
		t.Run("GiveWay still gives way", func(t *testing.T) {
			s := stack(5)
			s.GiveWay, s.Unread = true, "the repository was not read"
			requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 16, mergewindow.GivesWay, "")
		})
		t.Run("queued still passes the head", func(t *testing.T) {
			s := stack(5, queued)
			heads := mergewindow.Evaluate(s, answer(s)).Heads
			requireKind(t, heads, 16, mergewindow.Queued, "In the merge queue: #16 lands")
			if h, _ := verdictOf(t, heads, 16); h.Conclusion != "success" {
				t.Fatalf("queued head = %s; want success", h.Conclusion)
			}
		})
	})
	t.Run("a holder could borrow an unread upper layer's rank", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			edit  func(*mergewindow.PullRequest)
			kind  mergewindow.VerdictKind
			title string
			holds []int
		}{
			{"read ready", func(*mergewindow.PullRequest) {}, mergewindow.Held, "", []int{21}},
			{"read not ready", changesRequested, mergewindow.Free, freeTitle(23), nil},
			{"checks unread", checksUnread, mergewindow.NotJudged, "Not judged: #23 waits for whether #21 holds it; the required checks of #22", nil},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(
					pull(21, issueAt("ACME", 40), layerOf(9, "main")),
					pull(22, issueAt("ACME", 5), layerOf(9, "b21"), row.edit),
					pull(23, issueAt("ACME", 20)),
				)
				heads := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(23), headOf(21))...)).Heads
				requireKind(t, heads, 23, row.kind, row.title, row.holds...)
			})
		}
		t.Run("ready lender with an unread mergeable answer", func(t *testing.T) {
			s := window(pull(21, issueAt("ACME", 40), layerOf(9, "main")),
				pull(22, issueAt("ACME", 5), layerOf(9, "b21")),
				pull(23, issueAt("ACME", 20)))
			const fact = "GitHub's mergeable answer of #22"
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{
				21: {Take: true}, 22: {Unread: fact}, 23: {Take: true},
			}}
			edges := conflictEdges("h23", "h21")
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.NotJudged, "Not judged: #23 waits for whether #21 holds it; "+fact)
			s.Bot.Takes[22] = mergewindow.BotTake{Take: true}
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Held, "", 21)
		})
		for _, exclusion := range []string{"backlog", "bot exclusion"} {
			t.Run("queue unread despite "+exclusion, func(t *testing.T) {
				s := window(pull(21, issueAt("ACME", 40), layerOf(9, "main")),
					pull(22, issueAt("ACME", 5), layerOf(9, "b21"), func(p *mergewindow.PullRequest) {
						reviewRequired(p)
						p.Unread = []string{mergewindow.UnreadQueue}
						p.IssueBacklog = exclusion == "backlog"
					}),
					pull(23, issueAt("ACME", 20)))
				if exclusion == "bot exclusion" {
					s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{21: {Take: true}, 23: {Take: true}},
						Excluded: []mergewindow.HeadRef{{Number: 22, Head: "h22"}}}
				}
				edges := conflictEdges("h23", "h21")
				requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.NotJudged, "Not judged: #23 waits for whether #21 holds it; the queue of #22")
				s.PullRequests[1].Unread, s.PullRequests[1].Queued = nil, true
				requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Held, "", 21)
			})
		}
		t.Run("the merge bot leaves out the layer below the holder", func(t *testing.T) {
			s := window(pull(21, issueAt("ACME", 4), layerOf(9, "main")),
				pull(22, issueAt("ACME", 5), layerOf(9, "b21")),
				pull(23, issueAt("ACME", 20)))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{21: {Take: true}, 22: {Take: true}, 23: {Take: true}}}
			edges := conflictEdges("h23", "h22")
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Held, "", 22)
			s.Bot.Excluded = []mergewindow.HeadRef{{Number: 21, Head: "h21"}}
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Free, freeTitle(23))
		})
		t.Run("the merge bot leaves out the layer below a holder whose check runs", func(t *testing.T) {
			s := window(pull(21, issueAt("ACME", 4), layerOf(9, "main")),
				pull(22, issueAt("ACME", 5), layerOf(9, "b21"), func(p *mergewindow.PullRequest) {
					p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
					p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
				}),
				pull(23, issueAt("ACME", 20)))
			s.RunningHolderLimit = 90 * time.Minute
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{21: {Take: true}, 22: {Running: true}, 23: {Take: true}}}
			edges := conflictEdges("h23", "h22")
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Held, "", 22)
			s.Bot.Excluded = []mergewindow.HeadRef{{Number: 21, Head: "h21"}}
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 23, mergewindow.Free, freeTitle(23))
		})
		for _, row := range []struct {
			name     string
			stacks   int
			answered bool
		}{
			{"one stack, its conflict answer still out", 1, false},
			{"four stacks, every conflict answered", 4, true},
			{"five stacks, every conflict answered", 5, true},
		} {
			t.Run("the merge bot leaves out the layer below holders whose issue results are unread: "+row.name, func(t *testing.T) {
				const subject = 99
				prs := []mergewindow.PullRequest{pull(subject, issueAt("ACME", 50))}
				takes := map[int]mergewindow.BotTake{subject: {Take: true}}
				var edges []edge
				var waiting []mergewindow.HeadRef
				for k := range row.stacks {
					lower, upper := 10*k+1, 10*k+2
					prs = append(prs, pull(lower, issueAt("ACME", 2*k+1), layerOf(100+k, "main")),
						pull(upper, issueAt("ACME", 2*k+2), layerOf(100+k, fmt.Sprintf("b%d", lower))))
					takes[lower] = mergewindow.BotTake{Take: true}
					takes[upper] = mergewindow.BotTake{Unread: fmt.Sprintf("the Dispatch results of #%d's issue", upper), ResultsUnread: true}
					edges = append(edges, conflictEdges(headOf(subject), headOf(upper))...)
					waiting = append(waiting, mergewindow.HeadRef{Number: lower, Head: headOf(lower)})
				}
				s := window(prs...)
				s.Bot = &mergewindow.BotFacts{Takes: takes}
				judge := func() []mergewindow.HeadVerdict {
					a := answer(s, edges...)
					if !row.answered {
						maps.DeleteFunc(a, func(k mergewindow.ConflictKey, _ conflicts.Answer) bool {
							return k.Head == headOf(subject) && k.Protected == headOf(2) || k.Head == headOf(2) && k.Protected == headOf(subject)
						})
					}
					return mergewindow.Evaluate(s, a).Heads
				}
				requireKind(t, judge(), subject, mergewindow.NotJudged, "")
				s.Bot.Excluded = waiting
				requireKind(t, judge(), subject, mergewindow.Free, freeTitle(subject))
			})
		}
		t.Run("the merge bot did not read an offer for the unread layer", func(t *testing.T) {
			s := window(
				pull(21, issueAt("ACME", 40), layerOf(9, "main")),
				pull(22, issueAt("ACME", 5), layerOf(9, "b21"), checksUnread),
				pull(23, issueAt("ACME", 20)),
			)
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{21: {Take: true}, 23: {Take: true}}}
			edges := conflictEdges(headOf(23), headOf(21))
			heads := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, heads, 23, mergewindow.NotJudged, "Not judged: #23 waits for whether #21 holds it; the required checks of #22")
			s.Bot.Excluded = []mergewindow.HeadRef{{Number: 22, Head: headOf(22)}}
			heads = mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, heads, 23, mergewindow.Free, freeTitle(23))
		})
	})
	t.Run("an unread lender changes which pull request judges a shared head", func(t *testing.T) {
		s := window(
			pull(1, issueAt("ACME", 40), layerOf(5, "main")),
			pull(2, issueAt("ACME", 30), layerOf(5, "b1")),
			pull(3, issueAt("ACME", 5), layerOf(5, "b2"), checksUnread),
			pull(11, issueAt("ACME", 20), atHead("h2")),
			pull(12, issueAt("ACME", 3)),
		)
		edges := []edge{{"h1", "h12"}}
		requireHeadKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2, "action_required", mergewindow.NotJudged, "Not judged: #2 waits for whether #12 holds #11; the required checks of #3")
		requireHeadKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 2, "success", mergewindow.Free, freeTitle(11))
		restoreChecks(&s.PullRequests[2])
		requireHeadKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2, "failure", mergewindow.Held, "", 12)
		changesRequested(&s.PullRequests[2])
		requireHeadKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2, "success", mergewindow.Free, freeTitle(11))
	})
	t.Run("an unread lender changes the rank of its own stack's run", func(t *testing.T) {
		s := window(
			pull(21, issueAt("ACME", 40), layerOf(9, "main")),
			pull(22, issueAt("ACME", 5), layerOf(9, "b21"), checksUnread),
			pull(23, issueAt("ACME", 20)),
		)
		edges := conflictEdges("h21", "h23")
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 21, mergewindow.NotJudged, "Not judged: #21 waits for the required checks of #22")
		restoreChecks(&s.PullRequests[1])
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 21, mergewindow.Free, freeTitle(21))
		changesRequested(&s.PullRequests[1])
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 21, mergewindow.Held, "", 23)
	})
	t.Run("an unread lender can change which head gets the last queue place", func(t *testing.T) {
		s := window(
			pull(1, issueAt("ACME", 40), layerOf(5, "main")),
			pull(2, issueAt("ACME", 5), layerOf(5, "b1"), checksUnread),
			pull(3, issueAt("ACME", 20)),
		)
		s.QueueCap = 1
		heads := mergewindow.Evaluate(s, answer(s)).Heads
		for _, n := range []int{1, 3} {
			requireKind(t, heads, n, mergewindow.NotJudged, fmt.Sprintf("Not judged: #%d waits for the required checks of #2", n))
		}
		s.QueueCap = 3
		requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 3, mergewindow.Free, freeTitle(3))
	})
	t.Run("two unread loans can displace a head that either loan alone leaves Free", func(t *testing.T) {
		s := window(
			pull(1, issueAt("ACME", 40), layerOf(5, "main")),
			pull(2, issueAt("ACME", 5), layerOf(5, "b1"), checksUnread),
			pull(3, issueAt("ACME", 20)),
			pull(4, issueAt("ACME", 25)),
			pull(5, issueAt("ACME", 45), layerOf(6, "main")),
			pull(6, issueAt("ACME", 6), layerOf(6, "b5"), checksUnread),
			pull(20, issueAt("ACME", 1)),
		)
		s.QueueCap = 3
		edges := []edge{{"h2", "h20"}, {"h6", "h20"}}
		_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 3)
		want := []string{"the required checks of #2", "the required checks of #6"}
		if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
			t.Fatalf("#3 = kind %d on %q; want Not judged on %q", v.Kind, v.Unread, want)
		}
		restoreChecks(&s.PullRequests[1])
		restoreChecks(&s.PullRequests[5])
		changesRequested(&s.PullRequests[5])
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 3, mergewindow.Free, freeTitle(3))
		changesRequested(&s.PullRequests[1])
		s.PullRequests[5].GitHubReadiness.Review = "APPROVED"
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 3, mergewindow.Free, freeTitle(3))
		s.PullRequests[1].GitHubReadiness.Review = "APPROVED"
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 3, mergewindow.WaitsForCap, "")
	})
	t.Run("unread facts sort pull request numbers numerically", func(t *testing.T) {
		s := window(pull(9, issueAt("ACME", 50), layerOf(8, "main"), checksUnread),
			pull(10, issueAt("ACME", 40), layerOf(8, "b9"), checksUnread),
			pull(11, issueAt("ACME", 10), layerOf(8, "b10"), failedChecks),
			pull(12, issueAt("ACME", 30)))
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h11", "h12"})).Heads, 11)
		want := []string{"the required checks of #9", "the required checks of #10"}
		if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) || h.Title != "Not judged: #11 waits for "+want[0] {
			t.Fatalf("#11 = kind %d, %q, title %q; want Not judged on %q", v.Kind, v.Unread, h.Title, want)
		}
	})
	t.Run("a base conflict found in one completion counts in every completion", func(t *testing.T) {
		for _, row := range []struct {
			name string
			edit func(*mergewindow.PullRequest)
			kind mergewindow.VerdictKind
		}{
			{"read ready asks no question about the change", func(*mergewindow.PullRequest) {}, mergewindow.Free},
			{"read not ready finds the base conflict", changesRequested, mergewindow.ConflictsWithBase},
			{"checks unread retains the base conflict", checksUnread, mergewindow.ConflictsWithBase},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(
					pull(1, issueAt("ACME", 10), layerOf(5, "main"), row.edit),
					pull(2, issueAt("ACME", 30), layerOf(5, "b1"), failedChecks),
					pull(3, issueAt("ACME", 20)),
				)
				a := answer(s)
				key := mergewindow.ConflictKey{Base: "base", Below: "h1", Head: "h2", Protected: "h3"}
				if given, ok := a[key]; ok {
					given.Verdict = conflicts.VerdictChangeConflictsBase
					a[key] = given
				}
				h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 2)
				if v.Kind != row.kind || h.Conclusion != "success" {
					t.Fatalf("#2 = kind %d, %s %q; want kind %d and success", v.Kind, h.Conclusion, h.Title, row.kind)
				}
			})
		}
	})
	t.Run("unread facts are combined and ordered across completions", func(t *testing.T) {
		t.Run("three facts can each change the run's hold", func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(5, "main"), reviewsUnread),
				pull(2, issueAt("ACME", 20), layerOf(5, "b1"), func(p *mergewindow.PullRequest) { p.GitHubReadiness.Rules = nil }),
				pull(3, issueAt("ACME", 25), reviewsUnread),
			)
			_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h2", "h3"})).Heads, 2)
			want := []string{"GitHub's review decision for #1", "GitHub's review decision for #3", "the effective rules for #2"}
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
				t.Fatalf("#2 = kind %d, unread %q; want Not judged on %q", v.Kind, v.Unread, want)
			}
		})
		t.Run("an unread fact that cannot change a hold stays out", func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 10), layerOf(5, "main"), reviewsUnread),
				pull(2, issueAt("ACME", 30), layerOf(5, "b1"), func(p *mergewindow.PullRequest) { p.GitHubReadiness.Rules = nil }),
				pull(3, issueAt("ACME", 20)),
			)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h2", "h3"})).Heads, 2)
			want := []string{"GitHub's review decision for #1"}
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) || h.Title != "Not judged: #2 waits for "+want[0] {
				t.Fatalf("#2 = kind %d, unread %q, title %q; want Not judged on %q with the first fact in the title", v.Kind, v.Unread, h.Title, want)
			}
		})
	})
	t.Run("strict checks with the subject's queue place unread", func(t *testing.T) {
		queueUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
		t.Run("agreeing ranks keep Free and the published head", func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 10), queueUnread))
			strictBot(&s)
			if h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 1); v.Kind != mergewindow.Free || h.Conclusion != "success" {
				t.Errorf("#1 = kind %d, %s %q; want Free and a passing check", v.Kind, h.Conclusion, h.Title)
			}

			s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
			s.QueueCap = 2
			s.Queue = []mergewindow.QueueEntry{{Number: 1, Position: 1, Head: "h0"}}
			s.Published = []string{headOf(1)}
			h, _ := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 1)
			if !h.Kept {
				t.Errorf("published head not kept: %s %q", h.Conclusion, h.Title)
			}
		})
		t.Run("a shared head keeps its verdict when only the lower layer matters", func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 25), layerOf(5, "main"), queueUnread),
				pull(2, issueAt("ACME", 36), layerOf(5, "b1"), headCIOKPending),
				pull(11, issueAt("ACME", 26), atHead("h2")),
				pull(12, issueAt("ACME", 26)),
			)
			strictBot(&s)
			heads := mergewindow.Evaluate(s, answer(s, edge{"h2", "h12"})).Heads
			requireHeadKind(t, heads, 2, "success", mergewindow.Free, freeTitle(11))

			s.PullRequests[1].Unread = []string{mergewindow.UnreadQueue}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h2", "h12"})).Heads, 2)
			if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the queue of #2") || h.Conclusion != "action_required" {
				t.Fatalf("#2, its own queue place unread at the head it shares = kind %d, %q, %s; want Not judged on its queue place and action_required", v.Kind, v.Unread, h.Conclusion)
			}
		})
		t.Run("only the subject's queue place decides", func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 50), layerOf(5, "main"), checksUnread),
				pull(2, issueAt("ACME", 30), layerOf(5, "b1")),
				pull(3, issueAt("ACME", 10), layerOf(5, "b2"), queueUnread, headCIOKPending),
				pull(4, issueAt("ACME", 20)),
			)
			strictBot(&s)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h3", "h4"})).Heads, 3)
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, []string{"the queue of #3"}) || h.Title != "Not judged: #3 waits for its queue" {
				t.Fatalf("#3 = kind %d, %q, title %q; want Not judged only on its queue place", v.Kind, v.Unread, h.Title)
			}
		})
		t.Run("differing verdicts name the queue place and do not keep", func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(5, "main")),
				pull(2, issueAt("ACME", 10), layerOf(5, "b1"), queueUnread, headCIOKPending),
				pull(3, issueAt("ACME", 20)),
			)
			strictBot(&s)
			s.QueueCap = 2
			s.Queue = []mergewindow.QueueEntry{{Number: 2, Position: 1, Head: "h0"}}
			s.Published = []string{headOf(2)}
			edges := []edge{{"h2", "h3"}}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2)
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, []string{"the queue of #2"}) || h.Kept {
				t.Errorf("#2 = kind %d, unread %q, kept %t; want Not judged only on its queue place and not kept", v.Kind, v.Unread, h.Kept)
			}
			s.PullRequests[1].Unread = nil
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2, mergewindow.Held, "", 3)
			restoreChecks(&s.PullRequests[1])
			s.QueueCap = 0
			requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2, mergewindow.Free, freeTitle(2))
		})
	})
}

// holders is the numbers of v's holders.
func holders(v mergewindow.PullRequestVerdict) []int {
	var numbers []int
	for _, h := range v.Holders {
		numbers = append(numbers, h.Number)
	}
	return numbers
}

// requireKind checks a single pull request's head. Cases with shared heads or a base
// conflict displayed over an unread judgment supply a conclusion to requireHeadKind.
func requireKind(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, kind mergewindow.VerdictKind, title string, holding ...int) {
	t.Helper()
	if head, _ := verdictOf(t, verdicts, n); len(head.PullRequests) != 1 {
		t.Fatalf("#%d shares head %s, use an explicit expected head conclusion", n, head.Head)
	}
	conclusion := "success"
	switch kind {
	case mergewindow.Held, mergewindow.WaitsForCap, mergewindow.WaitsForLayer:
		conclusion = "failure"
	case mergewindow.NotJudged, mergewindow.GivesWay:
		conclusion = "action_required"
	}
	requireHeadKind(t, verdicts, n, conclusion, kind, title, holding...)
}

func requireHeadKind(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, conclusion string, kind mergewindow.VerdictKind, title string, holding ...int) {
	t.Helper()
	head, v := verdictOf(t, verdicts, n)
	if v.Kind != kind || !slices.Equal(holders(v), holding) || head.Conclusion != conclusion || title != "" && head.Title != title {
		t.Fatalf("#%d = kind %d held by %v, head %s %q; want kind %d held by %v, head %s %q\nsummary:\n%s",
			n, v.Kind, holders(v), head.Conclusion, head.Title, kind, holding, conclusion, title, head.Summary)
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
	checkRules := func(p *mergewindow.PullRequest) {
		o := p.GitHubReadiness
		o.Review, o.Rules.Reviews = "NONE", mergewindow.ReviewRules{}
		o.Rules.Required = append(o.Rules.Required, "dispatch-approval")
		o.Rules.Checks.CheckApps["dispatch-approval"] = []int64{7}
		o.Rules.Checks.Version = mergewindowtest.RulesVersion(*o.Rules)
	}
	checked := func(p *mergewindow.PullRequest) {
		checkRules(p)
		p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts,
			mergewindow.GitHubCheckEvidence{Name: "dispatch-approval", App: 7, Run: 2, State: "COMPLETED", Conclusion: "SUCCESS"})
	}
	t.Run("in check mode a passing approval check with no review gets its own verdict", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 30), checked), pull(2, issueAt("ACME", 20), checked))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		if _, v := verdictOf(t, verdicts, 2); !strings.Contains(v.Line, "; no general review required)") {
			t.Fatalf("#2's line does not name GitHub's review basis: %s", v.Line)
		}
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
	})
	t.Run("in check mode an unread approval check with no review is unread", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 30), checked), pull(2, issueAt("ACME", 20), checkRules, unreadChecks))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
		requireKind(t, verdicts, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the required checks of #2")
		requireKind(t, verdicts, 2, mergewindow.NotJudged, "Not judged: #2 waits for its required checks")
	})
}

// TestADraftIsJudgedAndHoldsNobody: a draft gets a verdict as any other pull request does, so its
// author learns of a conflict early, and it holds nobody. Each row runs with the merge bot off,
// and on with the bot taking each ready pull request.
//
//   - Draft #2 conflicts with ready #1 above it: #2 is Held by #1.
//   - Draft #2 conflicts with nothing: #2 is Free.
//   - Ready #2 conflicts with draft #1 above it: the window does not ask about #1, and both are
//     Free.
//   - Draft #1 is the lower layer of ready #2's stack, under a queue cap with a place for each:
//     #2 waits for #1, and the list frees neither. A cap that gives a draft a place frees #2.
//   - Under a cap of 3 with #1 and #2 in the queue, draft #5 shares queued #1's head, and ready
//     #10 takes the one free place. A cap that charges #5 a place makes #10 wait.
//   - Under a cap of 3 with #1 and #50 in the queue, the cap keeps #50, on its way in, at its
//     published head, which draft #52 shares, and ready #51 takes the one free place. A cap that
//     charges #52 a place makes #51 wait.
//   - Ready #1 and draft #2 share a head, and #2's rank is unread: the head's check succeeds, both
//     are Free and #1 is admitted. A draft that keeps its own Not judged verdict at a shared head
//     fails #1's check.
//
// One row runs with the bot on alone: draft #1 is in a merge group the bot has in flight and
// conflicts with ready #2 below it, and #2 is Free. A draft counted in flight holds #2.
//
// A window that judges no draft gives the first three rows no verdict of the draft. In every row
// the list holds no entry of the draft: a list that offers a Free draft admits it.
func TestADraftIsJudgedAndHoldsNobody(t *testing.T) {
	t.Parallel()
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	notAdmitted := func(t *testing.T, e mergewindow.Evaluation, n int) {
		t.Helper()
		if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == n }); k >= 0 {
			t.Fatalf("draft #%d is in the admission list: %+v", n, e.Admissions[k])
		}
	}
	for _, bot := range []bool{false, true} {
		mode := "the merge bot off"
		if bot {
			mode = "the merge bot on"
		}
		withBot := func(s mergewindow.Snapshot, ready ...int) mergewindow.Snapshot {
			if bot {
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{}}
				for _, n := range ready {
					s.Bot.Takes[n] = mergewindow.BotTake{Take: true}
				}
			}
			return s
		}
		t.Run(mode+", a draft below a ready pull request it conflicts with", func(t *testing.T) {
			t.Parallel()
			s := withBot(window(pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 20), draft)), 1)
			e := evaluate(s, conflictEdges(headOf(1), headOf(2))...)
			requireKind(t, e.Heads, 2, mergewindow.Held, "Held by #1", 1)
			notAdmitted(t, e, 2)
		})
		t.Run(mode+", a draft that conflicts with nothing", func(t *testing.T) {
			t.Parallel()
			s := withBot(window(pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 20), draft)), 1)
			e := evaluate(s)
			requireKind(t, e.Heads, 2, mergewindow.Free, freeTitle(2))
			notAdmitted(t, e, 2)
		})
		t.Run(mode+", a ready pull request below a draft it conflicts with", func(t *testing.T) {
			t.Parallel()
			s := withBot(window(pull(1, issueAt("ACME", 10), draft), pull(2, issueAt("ACME", 20))), 2)
			if asks(s, headOf(2), headOf(1)) {
				t.Fatal("the window asks whether #2 adds a conflict to draft #1")
			}
			e := evaluate(s, conflictEdges(headOf(1), headOf(2))...)
			requireKind(t, e.Heads, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, e.Heads, 1, mergewindow.Free, freeTitle(1))
			notAdmitted(t, e, 1)
		})
		t.Run(mode+", a draft lower layer of a ready stack under a queue cap", func(t *testing.T) {
			t.Parallel()
			s := withBot(capped(2, nil, pull(1, issueAt("ACME", 30), layerOf(5, "main"), draft), pull(2, issueAt("ACME", 10), layerOf(5, "b1"))), 2)
			e := evaluate(s)
			requireKind(t, e.Heads, 2, mergewindow.WaitsForLayer, "")
			if _, v := verdictOf(t, e.Heads, 2); v.LowerLayer != 1 {
				t.Fatalf("#2 waits for #%d; want draft #1", v.LowerLayer)
			}
			if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Kind == mergewindow.Free }) {
				t.Fatalf("the list frees a pull request above or at draft #1: %+v", e.Admissions)
			}
			notAdmitted(t, e, 1)
		})
		t.Run(mode+", a draft whose rank is unread at a ready pull request's head", func(t *testing.T) {
			t.Parallel()
			s := withBot(window(pull(1, issueAt("ACME", 10)),
				pull(2, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, atHead(headOf(1)), draft)), 1)
			e := evaluate(s)
			if head, _ := verdictOf(t, e.Heads, 1); head.Conclusion != "success" {
				t.Fatalf("the check at #1's head = %q, title %q; want success\nsummary:\n%s", head.Conclusion, head.Title, head.Summary)
			}
			requireHeadKind(t, e.Heads, 1, "success", mergewindow.Free, freeTitle(1))
			if !slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 && a.Kind == mergewindow.Free }) {
				t.Fatalf("the list does not free #1: %+v", e.Admissions)
			}
			requireHeadKind(t, e.Heads, 2, "success", mergewindow.Free, freeTitle(1))
			notAdmitted(t, e, 2)
		})
		t.Run(mode+", a draft at a queued pull request's head under a queue cap", func(t *testing.T) {
			t.Parallel()
			prs := append(queuedPulls(1, 2), pull(5, issueAt("ACME", 35), atHead(headOf(1)), draft), pull(10, issueAt("ACME", 25)))
			e := evaluate(withBot(capped(3, inQueue(1, 2), prs...), 10))
			requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
			notAdmitted(t, e, 5)
		})
		t.Run(mode+", a draft at the head the queue cap keeps for a pull request on its way in", func(t *testing.T) {
			t.Parallel()
			moving := pull(50, issueAt("ACME", 35), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
			prs := append(queuedPulls(1), moving, pull(51, issueAt("ACME", 25)), pull(52, issueAt("ACME", 30), atHead(headOf(50)), draft))
			s := withBot(capped(3, inQueue(1, 50), prs...), 50, 51)
			s.Published = []string{headOf(50)}
			e := evaluate(s)
			requireKind(t, e.Heads, 51, mergewindow.Free, freeTitle(51))
			notAdmitted(t, e, 52)
		})
	}
	t.Run("the merge bot on, a draft in a merge group in flight above a ready pull request it conflicts with", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 10), draft), pull(2, issueAt("ACME", 20)))
		s.Bot = &mergewindow.BotFacts{
			Takes:    map[int]mergewindow.BotTake{2: {Take: true}},
			InFlight: []mergewindow.HeadRef{{Number: 1, Head: headOf(1)}},
		}
		e := evaluate(s, conflictEdges(headOf(1), headOf(2))...)
		requireKind(t, e.Heads, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, e.Heads, 1, mergewindow.Free, freeTitle(1))
		notAdmitted(t, e, 1)
	})
}

// TestADraftIsNeverTheRunningHolder: a draft is never the running holder, the pull request that
// is ready but for required CI that still runs and so holds the pull requests below it. #1 at rank
// 10 is ready but for ci-ok, which still runs at its head, and conflicts with ready #2 at rank 20.
// With #1 ready for review, #2 is Held by #1; with #1 a draft, #2 is Free. Each row runs with the
// merge bot off, and on with the bot taking both and reporting #1's CI running. A window that lets
// a draft be the running holder holds #2 by draft #1.
func TestADraftIsNeverTheRunningHolder(t *testing.T) {
	t.Parallel()
	ciOKRunning := func(p *mergewindow.PullRequest) {
		p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
		p.RequiredCheckStart = time.Unix(1_700_000_000, 0).UTC()
	}
	for _, bot := range []bool{false, true} {
		for _, isDraft := range []bool{false, true} {
			t.Run(fmt.Sprintf("the merge bot on %t, #1 a draft %t", bot, isDraft), func(t *testing.T) {
				t.Parallel()
				s := window(pull(1, issueAt("ACME", 10), ciOKRunning, func(p *mergewindow.PullRequest) { p.Draft = isDraft }),
					pull(2, issueAt("ACME", 20)))
				s.RunningHolderLimit = 90 * time.Minute
				if bot {
					s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true, Running: true}, 2: {Take: true}}}
				}
				e := evaluate(s, conflictEdges(headOf(1), headOf(2))...)
				if isDraft {
					requireKind(t, e.Heads, 2, mergewindow.Free, freeTitle(2))
				} else {
					requireKind(t, e.Heads, 2, mergewindow.Held, "Held by #1", 1)
				}
			})
		}
	}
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
		// OTHER-2 sorts after ACME-9 by key, and was made first.
		{"at one board rank string, the issue made first", made("OTHER-2", first), made("ACME-9", later), "OTHER-2 at board rank M"},
		{"a board place above, across projects", issueAt("OTHER", 40), issueAt("ACME", 50), "OTHER-40 at board rank 0040"},
		// L, at place 90, is an unfinished prerequisite of OTHER-10, at place 10; K is at place 50.
		{"a start prerequisite at the rank of the issue that waits on it", inherits(issueAt("ACME", 90), issueAt("OTHER", 10)), issueAt("ACME", 50),
			"ACME-90 at board rank 0090, inheriting the rank of OTHER-10 at board rank 0010, which waits on it through blocked_by"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(pull(1, row.high), pull(2, row.low))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, verdicts, 2, mergewindow.Held, "Held by #1", 1)
			requireLine(t, verdicts, 2, "#1 ("+row.lineOfHigh+"; GitHub approved)")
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
		// firstHeld is whether #2 holds #1; #2 is free in every row.
		firstHeld bool
	}{
		// X, at place 90, is an unfinished prerequisite of Y, at place 10.
		{"an unfinished prerequisite and the issue it blocks", inherits(issueAt("ACME", 90), y), y, false},
		// X1, at place 90, and X2, at place 80, are each an unfinished prerequisite of Y.
		{"two prerequisites of one issue", inherits(issueAt("ACME", 90), y), inherits(issueAt("ACME", 80), y), false},
		// X, of OTHER at place 90, is an unfinished prerequisite of ACME-10.
		{"a prerequisite of another project's issue", inherits(issueAt("OTHER", 90), y), y, false},
		// Z, at place 5, is above Y's place 10, which X inherits.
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
	t.Run("no GitHub observation leaves an unread queue place not judged", func(t *testing.T) {
		p := pull(1, issueAt("ACME", 35), func(p *mergewindow.PullRequest) {
			p.Queued, p.Unread = true, []string{mergewindow.UnreadQueue}
		})
		p.GitHubReadiness = nil
		s := window(p)
		requireKind(t, evaluate(s).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for its GitHub facts at its current head and base")
	})
}

func TestStackJudgedByWhatItLands(t *testing.T) {
	t.Parallel()
	t.Run("no GitHub observation leaves a selected stack layer not judged", func(t *testing.T) {
		top := pull(2, issueAt("ACME", 10), layerOf(5, "b1"))
		top.GitHubReadiness = nil
		s := window(pull(1, issueAt("ACME", 30), layerOf(5, "main")), top)
		requireKind(t, evaluate(s).Heads, 2, mergewindow.NotJudged, "Not judged: #2 waits for its GitHub facts at its current head and base")
	})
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
				reviewRequired(&l1)
			}
			s := window(l1, pull(2, issueAt("ACME", 20), layerOf(7, "b1")), q)
			v := mergewindow.Evaluate(s, answer(s, edge{l1Head, qHead}, edge{qHead, l2Head})).Heads
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #2", 2)
			if approved {
				// A request of the lower layer alone is judged at the top layer's rank too: GitHub
				// reads this one check for it and for the whole stack.
				requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			}
		})
	}
	// Ready V (#2, place 10) stands on ready L3 (#1, place 90), and ready K3 (#3, place 50)
	// conflicts with L3 both ways. GitHub reads L3's check for a request of L3 alone and for V's
	// whole stack. While V is ready and needs L3, L3 takes V's rank for both. Judged at its own
	// rank, L3 was held by K3, and with it the run V lands, while K3 waited for V.
	t.Run("a ready upper layer lends its rank to the lower layer it needs", func(t *testing.T) {
		a, b, c, d := headOf(1), headOf(2), headOf(3), headOf(4)
		lower := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(1, r, append([]func(*mergewindow.PullRequest){layerOf(7, "main")}, change...)...)
		}
		upper := func(r mergewindow.DeliveryRank, change ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return pull(2, r, append([]func(*mergewindow.PullRequest){layerOf(7, "b1")}, change...)...)
		}
		high, middle, low := issueAt("ACME", 10), issueAt("ACME", 50), issueAt("ACME", 90)
		// C's change would add a conflict to A's head and to B's, which holds A's change; A's
		// change would add one to C's head.
		edges := append(conflictEdges(a, c), edge{c, b})
		t.Run("the lower layer alone and the whole stack", func(t *testing.T) {
			s := window(lower(low), upper(high), pull(3, middle))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			// A holds C at the rank it takes: C's merge would add a conflict to a ready place 10.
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
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{2: {Take: true}, 3: {Take: true}}}
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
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
		// A recomputed snapshot takes the rank back when B is no longer a ready layer that needs
		// A, and no guessed membership lends it: A read now in another stack, a fork's branch of
		// A's name, a chain that is broken, or B's stack read failed or read at an older head. A
		// then waits for C. With A read now in another stack B's stack shows no run, so the merge
		// bot would not take B: B holds nothing (holder), and C is not judged while B's stack is
		// unread (unread), as when B's stack read failed.
		for _, row := range []struct {
			name         string
			lower, upper mergewindow.PullRequest
			c            mergewindow.VerdictKind
			cTitle       string
			cHeld        []int
		}{
			{"the upper layer not ready", lower(low), upper(high, changesRequested), mergewindow.Free, freeTitle(3), nil},
			{"the upper layer no longer on it", lower(low), pull(2, high), mergewindow.Held, "Held by #2", []int{2}},
			{"the upper layer's stack read failed", lower(low), upper(high, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), mergewindow.NotJudged, "Not judged: #3 waits for whether #2 holds it; the stack of #2", nil},
			{"the upper layer's stack read at an older head", lower(low), upper(high, func(p *mergewindow.PullRequest) { p.StackKnown = false }), mergewindow.NotJudged, "Not judged: #3 waits for whether #2 holds it; the stack of #2", nil},
			{"the upper layer's chain broken", lower(low), upper(high, func(p *mergewindow.PullRequest) {
				p.BaseRef, p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = "gone", "gone", "unselected-base"
			}), mergewindow.NotJudged, "Not judged: #3 waits for whether #2 holds it; the stack of #2", nil},
			{"the lower layer read now in another stack", lower(low, layerOf(8, "main")), upper(high), mergewindow.NotJudged, "Not judged: #3 waits for whether #2 holds it; the stack of #2", nil},
			// LoadWindowSnapshot keeps no HeadRef for a fork's pull request (windowPullRequest).
			{"a fork's branch of the lower layer's name", pull(1, low, func(p *mergewindow.PullRequest) { p.HeadRef = "" }), upper(high), mergewindow.NotJudged, "Not judged: #3 waits for whether #2 holds it; the stack of #2", nil},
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
		// Two pull requests name the branch B stands on: the chain is ambiguous, so B lends
		// nothing, and B's own run is not judged.
		t.Run("two pull requests on the branch the upper layer stands on", func(t *testing.T) {
			s := window(lower(low), upper(high), pull(3, middle), pull(5, low, func(p *mergewindow.PullRequest) { p.HeadRef = "b1" }))
			v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			requireKind(t, v, 1, mergewindow.Held, "Held by #3", 3)
			requireKind(t, v, 2, mergewindow.NotJudged, "Not judged: #2 waits for its stack")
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
		// A is the project ACME's issue at place 90, B the project OTHER's at place 10, and C
		// ACME's at place 50. A takes B's rank across projects, so A holds C and C holds nothing
		// of A; C's change adds no conflict to B's head, so B holds nothing of C.
		t.Run("an upper layer of another project lends its rank", func(t *testing.T) {
			s := window(lower(issueAt("ACME", 90)), upper(issueAt("OTHER", 10)), pull(3, issueAt("ACME", 50)))
			v := mergewindow.Evaluate(s, answer(s, conflictEdges(a, c)...)).Heads
			requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			requireKind(t, v, 3, mergewindow.Held, "Held by #1", 1)
			requireLine(t, v, 3, "#1 (ACME-90 at board rank 0090, at the rank of #2 above it; GitHub approved)")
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
			return pull(2, issueAt("ACME", 28), append([]func(*mergewindow.PullRequest){layerOf(7, "b3")}, change...)...)
		}
		layer := pull(3, issueAt("OTHER", 28), atHead(shared), failedChecks)
		alias := pull(4, issueAt("ACME", 90), atHead(shared))
		toUpper := edge{shared, headOf(2)}
		t.Run("the layer's own stack", func(t *testing.T) {
			s := window(upper(), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireHeadKind(t, v, 3, "success", mergewindow.Free, freeTitle(4))
			requireHeadKind(t, v, 4, "success", mergewindow.Free, freeTitle(4))
			requireKind(t, v, 2, mergewindow.Free, freeTitle(2))
			if asks(s, shared, headOf(2)) {
				t.Fatalf("Needed asks whether the shared head adds a conflict to #2: %+v", mergewindow.Needed(s))
			}
		})
		t.Run("a holder outside the stack", func(t *testing.T) {
			s := window(upper(), layer, alias, pull(5, issueAt("ACME", 10)))
			v := mergewindow.Evaluate(s, answer(s, toUpper, edge{shared, headOf(5)})).Heads
			requireHeadKind(t, v, 3, "failure", mergewindow.Held, "Held by #5", 5)
			requireHeadKind(t, v, 4, "failure", mergewindow.Held, "Held by #5", 5)
		})
		t.Run("the upper layer's stack not read", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.StackKnown = false }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireHeadKind(t, v, 3, "action_required", mergewindow.NotJudged, "Not judged: #3 waits for the stack of #2")
			requireHeadKind(t, v, 4, "action_required", mergewindow.NotJudged, "Not judged: #3 waits for the stack of #2")
		})
		// A failed read leaves #2's older stack in place, but it is not evidence
		// that #2 is a current holder or that it belongs to #3's stack.
		t.Run("the upper layer's stack read failed", func(t *testing.T) {
			s := window(upper(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), layer, alias)
			v := mergewindow.Evaluate(s, answer(s, toUpper)).Heads
			requireHeadKind(t, v, 3, "action_required", mergewindow.NotJudged, "Not judged: #3 waits for the stack of #2")
			requireHeadKind(t, v, 4, "action_required", mergewindow.NotJudged, "Not judged: #3 waits for the stack of #2")
		})
	})
	t.Run("a chain that reaches no open pull request is broken", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 20), layerOf(7, "gone")), q)
		requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 2, mergewindow.NotJudged, "Not judged: #2 waits for its stack")
	})
	notReady := failedChecks
	readyIf := func(ready bool) func(*mergewindow.PullRequest) {
		if ready {
			return func(*mergewindow.PullRequest) {}
		}
		return notReady
	}
	branch := func(ref string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) { p.HeadRef = ref }
	}
	stackOnOne := func(layer, state, four func(*mergewindow.PullRequest), more ...mergewindow.PullRequest) mergewindow.Snapshot {
		return window(append([]mergewindow.PullRequest{
			pull(1, issueAt("ACME", 30), layer, state, branch("one")),
			pull(2, issueAt("ACME", 10), layerOf(5, "one"), notReady, branch("two")),
			pull(3, issueAt("ACME", 20)),
			pull(4, issueAt("ACME", 40), four, branch("release")),
			pull(6, issueAt("ACME", 50), layerOf(5, "two"), notReady),
		}, more...)...)
	}
	change := func(s mergewindow.Snapshot, n int, c func(*mergewindow.PullRequest)) mergewindow.Snapshot {
		for k := range s.PullRequests {
			if s.PullRequests[k].Number == n {
				c(&s.PullRequests[k])
			}
		}
		return s
	}
	trunksOfOne := []struct {
		name  string
		layer func(*mergewindow.PullRequest)
	}{
		{"#1 on its own trunk release", func(p *mergewindow.PullRequest) {
			p.BaseRef, p.GitHubReadiness.BaseRef, p.GitHubReadiness.Rules.Ref = "release", "release", "release"
			p.GitHubReadiness.Base = ""
		}},
		{"#1 a layer of the stack", layerOf(5, "release")},
	}
	inStack := trunksOfOne[1].layer
	read := func(*mergewindow.PullRequest) {}
	codeOwnersUnread := unreadChecks
	inConflictWithThree := func(s mergewindow.Snapshot) []mergewindow.HeadVerdict {
		return mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(2), headOf(3))...)).Heads
	}
	conflictsWithBase := func(s mergewindow.Snapshot, below, head, protected string) mergewindow.Answers {
		a := answer(s)
		for key, given := range a {
			if key.Below == below && key.Head == head && key.Protected == protected {
				given.Verdict = conflicts.VerdictChangeConflictsBase
				a[key] = given
			}
		}
		return a
	}
	requireNotJudgedOn := func(t *testing.T, v []mergewindow.HeadVerdict, n int, fact, cause string) {
		t.Helper()
		requireKind(t, v, n, mergewindow.NotJudged, fmt.Sprintf("Not judged: #%d waits for %s", n, fact))
		if _, pv := verdictOf(t, v, n); !slices.Equal(pv.Unread, []string{fact}) || pv.Causes[fact] != cause {
			t.Fatalf("#%d is not judged on %q, causes %v; want only %q, cause %q", n, pv.Unread, pv.Causes, fact, cause)
		}
	}
	t.Run("an unread lower layer leaves the verdict that every readiness of it gives", func(t *testing.T) {
		orders := [][3]int{{10, 20, 30}, {10, 30, 20}, {20, 10, 30}, {20, 30, 10}, {30, 10, 20}, {30, 20, 10}}
		stacks, depends := 0, map[string]int{}
		for _, trunk := range trunksOfOne {
			for _, twoReady := range []bool{false, true} {
				for _, fourReady := range []bool{false, true} {
					for _, places := range orders {
						kind := func(state func(*mergewindow.PullRequest)) mergewindow.VerdictKind {
							s := window(
								pull(1, issueAt("ACME", places[0]), trunk.layer, state, branch("one")),
								pull(2, issueAt("ACME", places[1]), layerOf(5, "one"), readyIf(twoReady), branch("two")),
								pull(3, issueAt("ACME", places[2])),
								pull(4, issueAt("ACME", 40), readyIf(fourReady), branch("release")),
							)
							_, v := verdictOf(t, inConflictWithThree(s), 2)
							return v.Kind
						}
						stacks++
						ready, refused, got := kind(read), kind(changesRequested), kind(codeOwnersUnread)
						want := ready
						if ready != refused {
							want = mergewindow.NotJudged
							depends[fmt.Sprintf("#2 ready %t, #4 ready %t, #2 %d if #1 is ready and %d if not", twoReady, fourReady, ready, refused)]++
						}
						if got != want {
							t.Errorf("%s, #2 ready %t, #4 ready %t, places %v: #2 = kind %d with #1's code owners not read, %d with #1 ready, %d with #1 not ready; want %d",
								trunk.name, twoReady, fourReady, places, got, ready, refused, want)
						}
					}
				}
			}
		}
		if len(depends) == 0 {
			t.Fatalf("UNKNOWN: of %d stacks, none has a verdict of #2 that #1's readiness decides, so this cannot see the rule", stacks)
		}
		t.Logf("%d stacks; those whose verdict of #2 #1's readiness decides: %v", stacks, depends)
	})
	t.Run("a lower layer whose readiness was not read", func(t *testing.T) {
		const cause = "GitHub answered no pull request for page 2 of its reviews"
		for _, trunk := range trunksOfOne {
			for _, row := range []struct {
				name, fact, cause string
				state             func(*mergewindow.PullRequest)
				headChecks        bool
			}{
				{"its checks", "the required checks of #1", "", codeOwnersUnread, false},
				{"its reviews", "GitHub's review decision for #1", cause, func(p *mergewindow.PullRequest) {
					unreadReview(p)
					p.UnreadCauses = map[string]string{mergewindow.UnreadReviews: cause}
				}, false},
				{"its state, beside a draft flag", "the GitHub facts of #1 at its current head and base", "", func(p *mergewindow.PullRequest) {
					p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
				}, false},
				{"its queue place, beside a check the merge bot's head rule refuses", "the queue of #1", "", func(p *mergewindow.PullRequest) {
					p.Unread = []string{mergewindow.UnreadQueue}
					failedChecks(p)
				}, true},
			} {
				t.Run(trunk.name+", "+row.name, func(t *testing.T) {
					s := stackOnOne(trunk.layer, row.state, notReady)
					if row.headChecks {
						s.Admission = mergewindow.RequireHeadCIOK
					}
					v := inConflictWithThree(s)
					for _, n := range []int{2, 6} {
						requireNotJudgedOn(t, v, n, row.fact, row.cause)
					}
				})
			}
		}
	})
	t.Run("an unread lower layer whose readiness decides nothing", func(t *testing.T) {
		t.Run("another layer of the run ready and nothing in conflict", func(t *testing.T) {
			s := stackOnOne(inStack, codeOwnersUnread, read)
			v := mergewindow.Evaluate(s, answer(s)).Heads
			for _, n := range []int{2, 6} {
				requireKind(t, v, n, mergewindow.Free, freeTitle(n))
			}
		})
		t.Run("a head shared with a held pull request", func(t *testing.T) {
			v := inConflictWithThree(stackOnOne(inStack, codeOwnersUnread, notReady, pull(7, issueAt("ACME", 25), atHead(headOf(2)))))
			requireHeadKind(t, v, 2, "failure", mergewindow.Held, "Held by #3", 3)
			requireHeadKind(t, v, 7, "failure", mergewindow.Held, "Held by #3", 3)
		})
		t.Run("a head shared with a pull request that passes above #3", func(t *testing.T) {
			for _, state := range []func(*mergewindow.PullRequest){codeOwnersUnread, read, changesRequested} {
				v := inConflictWithThree(stackOnOne(inStack, state, notReady, pull(7, issueAt("ACME", 15), atHead(headOf(2)))))
				requireHeadKind(t, v, 2, "success", mergewindow.Free, freeTitle(7))
			}
		})
		t.Run("its own change conflicts with the base", func(t *testing.T) {
			s := stackOnOne(inStack, codeOwnersUnread, notReady)
			v := mergewindow.Evaluate(s, conflictsWithBase(s, headOf(4), headOf(1), headOf(3))).Heads
			for _, n := range []int{2, 6} {
				requireKind(t, v, n, mergewindow.ConflictsWithBase, "")
			}
		})
		t.Run("a change at the head of ready #2 conflicts with the base", func(t *testing.T) {
			s := change(stackOnOne(inStack, codeOwnersUnread, notReady, pull(7, issueAt("ACME", 60), atHead(headOf(2)))), 2, func(p *mergewindow.PullRequest) {
				restoreChecks(p)
			})
			v := mergewindow.Evaluate(s, conflictsWithBase(s, "", headOf(2), headOf(3))).Heads
			requireHeadKind(t, v, 2, "success", mergewindow.Free, "")
			requireHeadKind(t, v, 7, "success", mergewindow.ConflictsWithBase, "")
		})
	})
	t.Run("a lower layer whose readiness was read", func(t *testing.T) {
		for _, trunk := range trunksOfOne {
			for _, row := range []struct {
				name  string
				state func(*mergewindow.PullRequest)
				held  bool
			}{
				{"ready", read, true},
				{"its changes requested", changesRequested, false},
				{"a draft", func(p *mergewindow.PullRequest) { p.Draft = true }, false},
				{"its review denial beside unread check results", func(p *mergewindow.PullRequest) {
					changesRequested(p)
					unreadChecks(p)
				}, false},
				{"its review denial beside unread effective rules", func(p *mergewindow.PullRequest) {
					reviewRequired(p)
					p.GitHubReadiness.Rules = nil
				}, false},
			} {
				t.Run(trunk.name+", "+row.name, func(t *testing.T) {
					v := inConflictWithThree(stackOnOne(trunk.layer, row.state, notReady))
					for _, n := range []int{2, 6} {
						if row.held {
							requireKind(t, v, n, mergewindow.Held, "Held by #3", 3)
						} else {
							requireKind(t, v, n, mergewindow.Free, freeTitle(n))
						}
					}
				})
			}
		}
		t.Run("a required check fails at the lower layer", func(t *testing.T) {
			s := stackOnOne(inStack, failedChecks, notReady)
			v := inConflictWithThree(s)
			for _, n := range []int{2, 6} {
				requireKind(t, v, n, mergewindow.Free, freeTitle(n))
			}
		})
	})
	t.Run("a draft whose state was not read may hold", func(t *testing.T) {
		s := window(pull(3, issueAt("ACME", 20)), pull(8, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
		}))
		const fact = "the GitHub facts of #8 at its current head and base"
		_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(3), headOf(8))...)).Heads, 3)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, fact) {
			t.Fatalf("#3 = kind %d on %q; want Not judged on %s", v.Kind, v.Unread, fact)
		}
		if v.Asked[fact] != 8 {
			t.Fatalf("#3 names %v; want #8 for %s", v.Asked, fact)
		}
	})
	t.Run("control: a draft as read at its head holds nothing", func(t *testing.T) {
		s := window(pull(3, issueAt("ACME", 20)), pull(8, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Draft = true }))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(3), headOf(8))...)).Heads, 3, mergewindow.Free, freeTitle(3))
	})
	// The ready top layer lands the unapproved lower layer at its rank, above the conflicting Q.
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
		// Q, below L2, would add a conflict to L2's head, which holds L1's change: L2 holds Q.
		w.require(t, "the stack's top layer", create(l2, "success", freeTitle(2)), create(q, "failure", "Held by #2"))
	})
	// A request of the lower layer alone through the intake: L1 takes L2's rank while L2 is ready
	// and stands on it, and Q, below L2 and above L1, whose change conflicts with L1's, waits for
	// both. Once L2's approval is dismissed, L1 is back at its own rank and waits for Q. L1 holds
	// only the read of no stack its opening gave (stack_read with no stack), as a bottom layer
	// opened before its stack does: its place in the stack follows from L2's stack and L2's chain.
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
	// A pull request at a layer's head, through the intake: #4 is at the head of #3, the layer
	// under #2, and #2's change edits the file #3's change edits, so landing that head alone would
	// add a conflict to #2's head. #2's stack lands that head, so only an unrelated pull request
	// holds it: #5, once it is ready. #3's own reads show no stack, and #3 takes #2's rank through
	// #2's chain, so the head is judged at #3, above #4.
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
	// A fork with the same branch name is not a layer of the landing run.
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

// TestAStaleUpperLayerAboveALowerThatConflictsWithMainIsNotJudged: an upper layer whose commit does
// not hold its lower layer's current commit is not judged, although that lower layer conflicts with
// main.
func TestAStaleUpperLayerAboveALowerThatConflictsWithMainIsNotJudged(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	h.GitHub.ServePullReads()
	root := h.Origin.SHA("main")
	oldLower := h.Commit(root, "old lower adds old", map[string]string{"old-lower.txt": "old\n"})
	upper := h.Commit(oldLower, "upper adds upper", map[string]string{"upper.txt": "upper\n"})
	lower := h.Commit(root, "rewritten lower adds m", map[string]string{"m.txt": "lower\n"})
	main := h.Commit(root, "main adds m", map[string]string{"m.txt": "main\n"})
	peer := h.Commit(main, "peer adds peer", map[string]string{"peer.txt": "peer\n"})
	h.PushMain(root, main)
	h.Issue("ACME-1", "ACME", 1, "0020")
	h.Issue("ACME-2", "ACME", 2, "0030")
	h.Issue("ACME-3", "ACME", 3, "0010")
	h.Open(1, "ACME-1", lower, "b1", "main")
	h.Stack(1, 5, "main")
	h.Open(2, "ACME-2", upper, "b2", "b1")
	h.Stack(2, 5, "main")
	h.Open(3, "ACME-3", peer, "b3", "main")
	for i, head := range []string{lower, upper, peer} {
		h.Approve(i+1, head)
		h.Settle(i+1, head)
	}
	var seen mergewindow.Evaluation
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		seen = e
	}
	h.Pass()
	requireKind(t, seen.Heads, 1, mergewindow.ConflictsWithBase, "")
	_, upperVerdict := verdictOf(t, seen.Heads, 2)
	posts := writesAt(h.Posted(), upper)
	if upperVerdict.Kind != mergewindow.NotJudged || !slices.Contains(upperVerdict.Unread, "the stack of #2, not up to date") ||
		len(posts) != 1 || posts[0].Conclusion != "action_required" {
		t.Fatalf("stale upper head: %+v, writes %+v; want Not judged on the stack of #2, not up to date, and one action_required", upperVerdict, posts)
	}
}

// TestAConfirmedBaseConflictOutweighsAPeerNotRead: GitHub holds a pull request whose change
// conflicts with main until main is merged in, so a peer whose rank is not read changes nothing
// of its verdict, while a peer read above it still holds it and its own facts not read still
// leave it not judged.
func TestAConfirmedBaseConflictOutweighsAPeerNotRead(t *testing.T) {
	t.Parallel()
	owed := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n), LinkUnread: true}
	}
	notHeld := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
	}
	asIs := func(*mergewindow.PullRequest) {}
	stack := func(upper func(*mergewindow.PullRequest), peers ...mergewindow.PullRequest) (mergewindow.Snapshot, mergewindow.Answers) {
		s := window(append([]mergewindow.PullRequest{
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 30), layerOf(5, "b1"), upper),
			pull(9, issueAt("ACME", 5)),
		}, peers...)...)
		var edges []edge
		for _, q := range peers {
			edges = append(edges, edge{headOf(1), q.Head})
		}
		a := answer(s, edges...)
		for key, given := range a {
			if key.Below == headOf(1) && key.Head == headOf(2) {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				a[key] = given
			}
		}
		return s, a
	}
	judge := func(upper func(*mergewindow.PullRequest), peers ...mergewindow.PullRequest) []mergewindow.HeadVerdict {
		s, a := stack(upper, peers...)
		return mergewindow.Evaluate(s, a).Heads
	}
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
	}{
		{"a ready peer owes the read of its link", owed(3)},
		{"a ready peer's issue Dispatch does not hold", notHeld(3)},
	} {
		t.Run(row.name, func(t *testing.T) {
			heads := judge(asIs, pull(3, row.rank))
			if _, lower := verdictOf(t, heads, 1); lower.Kind != mergewindow.NotJudged || !slices.Contains(lower.Unread, "the Dispatch issue of #3") {
				t.Fatalf("#1, whose change conflicts with #3's = kind %d on %q; want Not judged on the Dispatch issue of #3", lower.Kind, lower.Unread)
			}
			requireHeadKind(t, heads, 2, "action_required", mergewindow.ConflictsWithBase, "")
		})
	}
	t.Run("a ready peer read below it", func(t *testing.T) {
		requireKind(t, judge(asIs, pull(3, issueAt("ACME", 50))), 2, mergewindow.ConflictsWithBase, "")
	})
	t.Run("a ready peer read above it", func(t *testing.T) {
		requireKind(t, judge(asIs, pull(3, issueAt("ACME", 10))), 2, mergewindow.Held, "", 3)
	})
	t.Run("more peers not read than a completion tries", func(t *testing.T) {
		var peers []mergewindow.PullRequest
		for n := 3; n <= 7; n++ {
			peers = append(peers, pull(n, owed(n)))
		}
		requireHeadKind(t, judge(asIs, peers...), 2, "action_required", mergewindow.ConflictsWithBase, "")
	})
	t.Run("a confirmed holder beside more unread peers than a completion tries", func(t *testing.T) {
		peers := []mergewindow.PullRequest{pull(3, issueAt("ACME", 10))}
		for n := 4; n <= 8; n++ {
			peers = append(peers, pull(n, owed(n)))
		}
		head, subject := verdictOf(t, judge(asIs, peers...), 2)
		if head.Conclusion != "failure" || !strings.HasPrefix(head.Title, "Held by #3") {
			t.Fatalf("#2 has a known holder and still owes peer facts: got %s titled %q, want failure naming #3", head.Conclusion, head.Title)
		}
		if !slices.Contains(subject.Unread, "the Dispatch issue of #4") {
			t.Fatalf("#2 lost its unread peer facts: %+v", subject)
		}
	})
	t.Run("its own issue not read", func(t *testing.T) {
		_, v := verdictOf(t, judge(func(p *mergewindow.PullRequest) { p.Rank = owed(2) }, pull(3, owed(3))), 2)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the Dispatch issue of #2") {
			t.Fatalf("#2 = kind %d on %q; want Not judged on its own issue", v.Kind, v.Unread)
		}
	})
	t.Run("its own stack not read", func(t *testing.T) {
		_, v := verdictOf(t, judge(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }, pull(3, owed(3))), 2)
		if v.Kind != mergewindow.NotJudged || slices.Contains(v.Unread, "the Dispatch issue of #3") {
			t.Fatalf("#2 = kind %d on %q; want Not judged on no fact of #3", v.Kind, v.Unread)
		}
	})
	t.Run("its own stack not up to date while the lower layer conflicts with main", func(t *testing.T) {
		s, a := stack(asIs, pull(3, owed(3)))
		for key, given := range a {
			switch {
			case key.Below == "" && key.Head == headOf(1):
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
			case key.Below == headOf(1) && key.Head == headOf(2):
				given.Verdict, given.Files, given.Error = conflicts.VerdictError, []string{}, conflicts.StackNotUpToDatePrefix+" below is not an ancestor of head"
			}
			a[key] = given
		}
		heads := mergewindow.Evaluate(s, a).Heads
		requireKind(t, heads, 1, mergewindow.ConflictsWithBase, "")
		if _, v := verdictOf(t, heads, 2); v.Kind != mergewindow.NotJudged || slices.Contains(v.Unread, "the Dispatch issue of #3") {
			t.Fatalf("#2 = kind %d on %q; want Not judged on no fact of #3", v.Kind, v.Unread)
		}
	})
	route := func(headChecks bool, upper func(*mergewindow.PullRequest)) []mergewindow.HeadVerdict {
		s, a := stack(upper, pull(3, issueAt("ACME", 50)))
		s.BotRoute, s.BotHeadChecks, s.Admission = true, headChecks, mergewindow.RequireHeadCIOK
		return mergewindow.Evaluate(s, a).Heads
	}
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
	t.Run("its own queue place not read under strict head checks", func(t *testing.T) {
		requireKind(t, route(true, queueUnread), 2, mergewindow.NotJudged, "")
	})
	t.Run("its own queue place not read in print mode, on the bot's route without strict head checks", func(t *testing.T) {
		requireHeadKind(t, route(false, queueUnread), 2, "action_required", mergewindow.ConflictsWithBase, "")
	})
	t.Run("its queue place read outside the queue under strict head checks", func(t *testing.T) {
		requireKind(t, route(true, asIs), 2, mergewindow.ConflictsWithBase, "")
	})
	t.Run("its queue place read in the queue under strict head checks", func(t *testing.T) {
		requireKind(t, route(true, func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head }), 2, mergewindow.Queued, "")
	})
	oneLayer := func(t *testing.T, s mergewindow.Snapshot) []mergewindow.HeadVerdict {
		t.Helper()
		a := answer(s)
		for key, given := range a {
			if key.Head == headOf(2) {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				a[key] = given
			}
		}
		if !slices.ContainsFunc(mergewindow.QuestionsOf(s, 2), func(q conflicts.Question) bool { return q.Protected == headOf(3) }) {
			t.Fatal("#2 asks nothing about #3")
		}
		return mergewindow.Evaluate(s, a).Heads
	}
	conflicting := func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = "CONFLICTING" }
	t.Run("one layer GitHub answers conflicting, beside a new peer not read", func(t *testing.T) {
		prs := []mergewindow.PullRequest{
			pull(2, issueAt("ACME", 30), conflicting),
			pull(3, owed(3), unreadChecks),
		}
		for n := 11; n <= 14; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n-10)))
		}
		requireHeadKind(t, oneLayer(t, window(prs...)), 2, "success", mergewindow.ConflictsWithBase, "")
	})
	t.Run("one layer GitHub answers conflicting, with the merge bot, beside a peer not read", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 30), conflicting), pull(9, issueAt("ACME", 5)), pull(3, owed(3)))
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{9: {Take: true}, 3: {Unread: "the Dispatch issue of #3"}}}
		requireHeadKind(t, oneLayer(t, s), 2, "success", mergewindow.ConflictsWithBase, "")
	})
	type landing struct{ below, head string }
	type sharedHead struct {
		peer  mergewindow.DeliveryRank
		queue []int
		edges []edge
		base  []landing
	}
	shared := func(c sharedHead) mergewindow.Evaluation {
		top := atHead("hU")
		s := window(
			pull(6, issueAt("ACME", 20), layerOf(5, "main")),
			pull(1, issueAt("ACME", 20), layerOf(5, "b6"), top),
			pull(7, issueAt("ACME", 40), layerOf(8, "main")),
			pull(4, issueAt("ACME", 40), layerOf(8, "b7"), top),
			pull(5, issueAt("ACME", 30)),
			pull(9, issueAt("ACME", 5)),
			pull(3, c.peer),
		)
		if len(c.queue) > 0 {
			s.PullRequests = append(s.PullRequests, queuedPulls(c.queue...)...)
			s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
			s.QueueCap, s.Queue = len(c.queue), inQueue(c.queue...)
		}
		a := answer(s, c.edges...)
		for key, given := range a {
			if slices.Contains(c.base, landing{key.Below, key.Head}) {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				a[key] = given
			}
		}
		return mergewindow.Evaluate(s, a)
	}
	peerEdges := []edge{{headOf(6), headOf(3)}, {headOf(6), headOf(5)}, {headOf(7), headOf(3)}, {headOf(7), headOf(5)}}
	topBase, memberBase := landing{headOf(6), "hU"}, landing{headOf(7), "hU"}
	both, one := []landing{topBase, memberBase}, []landing{topBase}
	t.Run("a head two runs that conflict with main share, while a peer owes the read of its link", func(t *testing.T) {
		e := shared(sharedHead{peer: owed(3), edges: peerEdges, base: both})
		requireHeadKind(t, e.Heads, 1, "action_required", mergewindow.ConflictsWithBase, "")
		requireHeadKind(t, e.Heads, 4, "action_required", mergewindow.ConflictsWithBase, "")
		if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
			return a.Kind == mergewindow.Free && (a.Number == 1 || a.Number == 4)
		}) {
			t.Fatalf("admissions %+v free a pull request at a head whose runs conflict with main", e.Admissions)
		}
	})
	t.Run("a head two runs that conflict with main share, with the peer read above them", func(t *testing.T) {
		requireHeadKind(t, shared(sharedHead{peer: issueAt("ACME", 10), edges: peerEdges, base: both}).Heads, 1, "failure", mergewindow.Held, "", 3)
	})
	t.Run("a head whose top run alone conflicts with main, while a peer owes the read of its link", func(t *testing.T) {
		requireHeadKind(t, shared(sharedHead{peer: owed(3), edges: peerEdges, base: one}).Heads, 4, "action_required", mergewindow.NotJudged, "")
	})
	t.Run("a head whose top run alone conflicts with main, with the peer read above them", func(t *testing.T) {
		requireHeadKind(t, shared(sharedHead{peer: issueAt("ACME", 10), edges: peerEdges, base: one}).Heads, 1, "failure", mergewindow.Held, "", 3)
	})
	t.Run("a head whose top run alone conflicts with main, with the peer read below them and the queue cap full", func(t *testing.T) {
		requireHeadKind(t, shared(sharedHead{peer: issueAt("ACME", 50), queue: []int{20}, edges: peerEdges, base: one}).Heads, 4, "failure", mergewindow.WaitsForLayer, "")
	})
}

// While #3 owes the read of its link, the head that a pull request's conflict with main holds gets
// one run, and a second only where the read changes it. The subject's run while the read is owed is
// action_required where the replay of #3's facts cannot decide it, and success with the conflict
// with main where the replay, at up to 64 outcomes, gives that conflict in every outcome, as where
// four ranked peers above the subject leave #3's rank between them. #3's own head, the control in
// the second row, is not judged on its own rank until the read.
func TestAPeersOwedLinkReadWritesOneRunAtAHeadThatConflictsWithMain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		owed string
		open func(h *mergewindowtest.Harness, base string) (subject, control string)
	}{
		{"a layer above a lower layer whose change conflicts with the peer's", "action_required", func(h *mergewindowtest.Harness, base string) (string, string) {
			l1 := h.Commit(base, "l1 edits s", map[string]string{"s.txt": "l1\n"})
			l2 := h.Commit(l1, "l2 adds m", map[string]string{"m.txt": "l2\n"})
			r := h.Commit(base, "r adds r", map[string]string{"r.txt": "r\n"})
			h.Issue("ACME-0", "ACME", 0, "0010")
			h.Issue("ACME-1", "ACME", 1, "0020")
			h.Issue("ACME-2", "ACME", 2, "0030")
			h.Open(1, "ACME-1", l1, "l1", "main")
			h.Deliver(map[string]any{"kind": "pr", "action": "opened", "number": "1", "head_sha": l1, "head_ref": "l1", "base_ref": "main", "draft": "false",
				"issue_key": "ACME-1", "title": "feat: pull request 1", "head_repo": mergewindowtest.Repo, "stack_read": "true"})
			h.Approve(1, l1)
			h.Settle(1, l1)
			h.Open(2, "ACME-2", l2, "l2", "l1")
			h.Stack(2, 5, "main")
			h.Approve(2, l2)
			h.Settle(2, l2)
			h.Open(4, "ACME-0", r, "b4", "main")
			h.Approve(4, r)
			h.Settle(4, r)
			return l2, l1
		}},
		{"a pull request alone on main among more ranked peers than a completion places a rank between", "success", func(h *mergewindowtest.Harness, base string) (string, string) {
			p := h.Commit(base, "p adds m", map[string]string{"m.txt": "p\n"})
			h.Issue("ACME-2", "ACME", 2, "0030")
			h.Open(2, "ACME-2", p, "b2", "main")
			h.Approve(2, p)
			h.Settle(2, p)
			for n := 11; n <= 14; n++ {
				key := fmt.Sprintf("ACME-%d", n)
				h.Issue(key, "ACME", 2, fmt.Sprintf("%04d", n-10))
				r := h.Commit(base, key+" adds a file", map[string]string{fmt.Sprintf("r%d.txt", n): key + "\n"})
				h.Open(n, key, r, fmt.Sprintf("b%d", n), "main")
				h.Approve(n, r)
				h.Settle(n, r)
			}
			return p, ""
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Evaluator.FactWait = -1
			h.GitHub.ServePullReads()
			base := h.Origin.SHA("main")
			q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
			h.PushMain(base, h.Commit(base, "main adds m", map[string]string{"m.txt": "main\n"}))
			h.Issue("ACME-3", "ACME", 3, "0040")
			h.OpenLinked(3, "ACME-3", q, "b3", "main")
			h.Approve(3, q)
			h.Settle(3, q)
			subject, control := row.open(h, base)
			if control == "" {
				control = q
			}
			h.Exec(`insert into pull_request_link_reads (repo, number, generation, due_at)
				values (lower($1), 3, nextval('pull_request_link_read_generations'), clock_timestamp())`, mergewindowtest.Repo)
			w := &writes{h: h}
			h.Pass()
			owed := w.since()
			h.Refresh()
			h.Pass()
			read := w.since()
			for _, head := range []string{subject, control} {
				want := "action_required"
				if head == subject {
					want = row.owed
				}
				first, settled := writesAt(owed, head), writesAt(read, head)
				if len(first) != 1 || first[0].Method != http.MethodPost || first[0].Conclusion != want {
					t.Fatalf("the head %s while #3's link read is owed: %+v, want one %s create", head, first, want)
				}
				if want == "success" {
					if len(settled) != 0 {
						t.Fatalf("the head %s once #3's link is read: %+v, want no write over its success", head, settled)
					}
					continue
				}
				if len(settled) != 1 || settled[0].Method != http.MethodPost || settled[0].Conclusion != "success" || settled[0].ID <= first[0].ID {
					t.Fatalf("the head %s once #3's link is read: %+v, want one success create after %d", head, settled, first[0].ID)
				}
			}
		})
	}
}

func writesAt(posted []mergewindowtest.PostedCheckRun, head string) []mergewindowtest.PostedCheckRun {
	return slices.DeleteFunc(slices.Clone(posted), func(p mergewindowtest.PostedCheckRun) bool { return p.Head != head })
}

// boundReason is why deliveryrank's loader reads no rank of an issue whose dependency closure is
// past its bound.
const boundReason = "the dependency closure exceeds the delivery rank issue limit"

// snapshotIssues is the issues snapshotOf reads: ACME-1, ACME-2 and ACME-3, in that order on the
// board, and ACME-9, whose rank the loader could not read past its closure's bound.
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

// snapshotOf builds a snapshot of acme/widgets read at readAt, through BuildSnapshot at now, of
// prs, with the issues of snapshotIssues.
func snapshotOf(readAt, now time.Time, prs ...mergewindow.SnapshotPullRequest) mergewindow.Snapshot {
	prs = snapshotPullsAt("base", prs)
	return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{
		Repo: "acme/widgets", ReadAt: &readAt, GitHubReadinessCompleteAt: &readAt, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{"ci-ok"},
		PullRequests: prs, Issues: snapshotIssues(),
	}, now)
}

func snapshotPullsAt(base string, prs []mergewindow.SnapshotPullRequest) []mergewindow.SnapshotPullRequest {
	prs = slices.Clone(prs)
	pulls := make([]mergewindow.PullRequest, len(prs))
	for i := range prs {
		pulls[i] = prs[i].PullRequest
	}
	for i, p := range windowAt(base, pulls...).PullRequests {
		prs[i].PullRequest = p
	}
	return prs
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
		{"its issue unread", fresh, linked(1, "", nil), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue"},
		{"its issue read as none", fresh, linked(1, "", &read), linked(2, "ACME-3", &read), conflicting, mergewindow.Held, "Held by #2"},
		{"its issue unread and nothing it conflicts with", fresh, linked(1, "", nil), linked(2, "ACME-1", &read), nil, mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue"},
		{"the holder's issue unread", fresh, linked(1, "ACME-2", &read), linked(2, "", nil), conflicting, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the Dispatch issue of #2"},
		{"an issue Dispatch does not hold", fresh, linked(1, "ACME-404", &read), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue"},
		// The loader could not read ACME-9's rank: the ready #2 may rank above #1, so #1 gets no
		// new success, and its title names the rank and why it was not read.
		{"the holder's rank past its closure's bound", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-9", &read), conflicting, mergewindow.NotJudged,
			"Not judged: #1 waits for whether #2 holds it; the delivery rank of the Dispatch issue of #2 (" + boundReason + ")"},
		{"the holder's rank past its closure's bound and no conflict", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-9", &read), nil, mergewindow.Free, freeTitle(1)},
		{"its own rank past its closure's bound", fresh, linked(1, "ACME-9", &read), linked(2, "ACME-3", &read), nil, mergewindow.NotJudged,
			"Not judged: #1 waits for the delivery rank of its Dispatch issue (" + boundReason + ")"},
		{"GitHub not read for 16 minutes, so the window gives way", now.Add(-16 * time.Minute), linked(1, "ACME-2", &read), linked(2, "ACME-1", &read), nil, mergewindow.GivesWay, "GitHub not read since 2026-11-29T11:44:00Z"},
		{"the holder's checks unread", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, unreadChecks), conflicting, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the required checks of #2"},
		{"the holder's checks unread and no conflict", fresh, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read, unreadChecks), nil, mergewindow.Free, freeTitle(1)},
		{"its stack unread", fresh, linked(1, "ACME-2", &read, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.NotJudged, "Not judged: #1 waits for its stack"},
		{"its stack unread and queued", fresh, linked(1, "ACME-2", &read, queued, func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }), linked(2, "ACME-1", &read), conflicting, mergewindow.Queued, queuedTitle(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := snapshotOf(row.readAt, now, row.p, row.q)
			heads := mergewindow.Evaluate(s, answer(s, row.edges...)).Heads
			if row.kind == mergewindow.GivesWay {
				requireGiveWayVerdict(t, heads, 1, row.title)
			} else {
				requireKind(t, heads, 1, row.kind, row.title, map[bool][]int{true: {2}}[row.kind == mergewindow.Held]...)
			}
		})
	}
	t.Run("an unread issue without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue")
	})
	t.Run("expired repository facts without another request give way", func(t *testing.T) {
		s := snapshotOf(now.Add(-16*time.Minute), now, linked(1, "ACME-2", &read))
		requireGiveWayVerdict(t, mergewindow.Evaluate(s, nil).Heads, 1, "GitHub not read since 2026-11-29T11:44:00Z")
	})
	t.Run("its own checks unread without another request", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read, unreadChecks))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for its required checks")
	})
	t.Run("an unread issue at a shared head", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "", nil), linked(2, "ACME-1", &read, atHead(headOf(1))))
		requireHeadKind(t, mergewindow.Evaluate(s, nil).Heads, 1, "action_required", mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue")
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

		// A refused read leaves the old stack and its head in the store.
		upper.Unread = []string{mergewindow.UnreadStack}
		reviewRequired(&higher.PullRequest)
		s = snapshotOf(fresh, now, lower, upper, higher)
		h, unread := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2)
		if unread.Kind != mergewindow.NotJudged || h.Conclusion != "action_required" {
			t.Fatalf("layer #2 after the failed read: verdict=%+v, conclusion=%s", unread, h.Conclusion)
		}
	})
	t.Run("a missing answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for its conflict with #2")
	})
	t.Run("an error answer", func(t *testing.T) {
		s := snapshotOf(fresh, now, linked(1, "ACME-2", &read), linked(2, "ACME-1", &read))
		a := answer(s)
		for key, v := range a {
			v.Verdict, v.Error = conflicts.VerdictError, "the stack is not up to date"
			a[key] = v
		}
		requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for its conflict with #2")
	})
	t.Run("through the reconcile", func(t *testing.T) {
		reconciled := func(t *testing.T, pFile string) *pair {
			x := newPairWith(t, pFile, false)
			x.h.Evaluator.FactWait = -1
			x.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.ReviewDecision = "APPROVED" })
			return x
		}
		const pWaits = "Not judged: #1 waits for whether #2 holds it; the required checks of #2"
		const qWaits = "Not judged: #2 waits for its required checks"
		t.Run("a record that cannot be read, then one, then one gone, then a settlement", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.GitHub.HideHeadRollup(x.q)
			x.h.Reconcile()
			x.h.Pass()
			run, present := x.h.GitHub.LatestCheckRun(x.p)
			var stored string
			if err := x.h.Store.Pool.QueryRow(t.Context(), `select conclusion from merge_window_verdicts where head_sha = $1`, x.p).Scan(&stored); err != nil {
				t.Fatalf("read the journal of the unread head: %v", err)
			}
			if !present || stored != run.Conclusion || stored != "action_required" {
				t.Fatalf("posted unread verdict = %+v, journal conclusion = %q; want a recorded action_required", run, stored)
			}
			x.w.require(t, "a refused read", create(x.p, "action_required", pWaits), create(x.q, "action_required", qWaits))
			x.h.CI.Failed(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "a record with nothing failed", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			x.h.Evaluator.FactWait = 0
			x.h.GitHub.HideHeadRollup(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "the peer rollup became unread but both published runs stay")
			x.h.Settle(2, x.q)
			x.h.Pass()
			x.w.require(t, "settled before either run had to be rewritten")
		})
		t.Run("no record yet", func(t *testing.T) {
			x := reconciled(t, "s.txt")
			x.h.GitHub.HideHeadRollup(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no rollup", create(x.p, "action_required", pWaits), create(x.q, "action_required", qWaits))
		})
		t.Run("a record that cannot be read beside a clean answer", func(t *testing.T) {
			x := reconciled(t, "other.txt")
			x.h.GitHub.HideHeadRollup(x.q)
			x.h.Reconcile()
			x.h.Pass()
			x.w.require(t, "no conflict", create(x.p, "success", freeTitle(1)), create(x.q, "action_required", qWaits))
		})
	})
}

const gaveWayPrefix = "Could not judge: "

func requireGiveWayVerdict(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, fact string) {
	t.Helper()
	requireHeadKind(t, verdicts, n, "action_required", mergewindow.GivesWay, gaveWayPrefix+fact)
	head, v := verdictOf(t, verdicts, n)
	if !slices.Contains(v.Unread, fact) || !strings.Contains(v.Line, fact) ||
		!strings.Contains(head.Summary, "check_name=merge-window") || !strings.Contains(head.Summary, "filter=all") {
		t.Fatalf("#%d = %+v, title %q, summary %q, want the missing fact %q and the check-list parameters", n, v, head.Title, head.Summary, fact)
	}
}

// The window gives way when the last completed repository read's start time is over 15 minutes
// old (GitHubReadBound). Before any complete read, it counts from merge_window_passes.not_read_since,
// the time of the first pass that found the repository not read, which a pass that finds it read clears.
// An unqueued head gets action_required during the gap, and a queued pull request stays queued
// while its merge group lands. After a fresh complete read, every head is judged again.
//
// Keeping the earlier hold during the gap or still giving way after recovery fails a row.
func TestWindowGivesWayWhenItCannotRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stale, fresh, read := now.Add(-16*time.Minute), now.Add(-time.Minute), now.Add(-time.Hour)
	const why = "GitHub not read since 2026-11-29T11:44:00Z"
	conflicting := conflictEdges(headOf(1), headOf(2))
	// P is #1, ACME-2 at board rank B, and Q #2, ACME-1 at board rank A, above P's: their changes
	// conflict, and Q is ready.
	p, q, queuedQ := linked(1, "ACME-2", &read), linked(2, "ACME-1", &read), linked(2, "ACME-1", &read, queued)
	evaluate := func(s mergewindow.Snapshot) []mergewindow.HeadVerdict {
		return mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
	}
	t.Run("after 15 minutes with no read, the head it would hold gives way", func(t *testing.T) {
		verdicts := evaluate(snapshotOf(stale, now, p, q))
		requireGiveWayVerdict(t, verdicts, 1, why)
		requireGiveWayVerdict(t, verdicts, 2, why)
	})
	// A repository never read is counted from when the window began reading it: within the bound a
	// start of Dispatch posts no success on a head it would hold, and past it the window gives way.
	neverRead := func(watched time.Duration) mergewindow.Snapshot {
		s := snapshotOf(fresh, now, p, q)
		unread := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: s.Repo, PullRequests: []mergewindow.SnapshotPullRequest{p, q},
			Issues: snapshotIssues()}, now)
		return mergewindow.GiveWayUnreadSince(unread, now.Add(-watched), now)
	}
	t.Run("never read, under 15 minutes since the window began reading it: no give-way", func(t *testing.T) {
		requireKind(t, evaluate(neverRead(14*time.Minute)), 1, mergewindow.NotJudged, "Not judged: #1 waits for a complete read of GitHub")
	})
	t.Run("never read, over 15 minutes since the window began reading it: the head it would hold gives way", func(t *testing.T) {
		requireGiveWayVerdict(t, evaluate(neverRead(16*time.Minute)), 1, why)
	})
	t.Run("never read, through the evaluator: no give-way until 15 minutes after its first pass", func(t *testing.T) {
		t.Parallel()
		requireDatabaseInCI(t)
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		x.h.Pass()
		x.w.require(t, "the first pass of a repository never read", create(x.p, "action_required", "Not judged: #1 waits for a complete read of GitHub"), create(x.q, "action_required", "Not judged: #2 waits for a complete read of GitHub"))
		x.h.Clock.Advance(14 * time.Minute)
		x.h.Pass()
		x.w.require(t, "14 minutes later, still never read")
		x.h.Clock.Advance(2 * time.Minute)
		x.h.Pass()
		requireReadGapWrites(t, x.w, "16 minutes after the first pass, still never read", http.MethodPatch, watched, x.p, x.q)
	})
	// Two evaluator replicas over one database, the second starting 10 minutes after the first:
	// both count the 15 minutes from the one time stored at the first replica's first pass
	// (merge_window_passes.not_read_since), so at the second's minute 6 they post one verdict between
	// them, and once past the bound their titles are equal, so neither makes a new run. Negative
	// control: a replica's own start time in memory makes the second post Not judged again over the
	// first's give-way, and then a title of its own.
	t.Run("never read, two replicas starting 10 minutes apart give way alike", func(t *testing.T) {
		t.Parallel()
		requireDatabaseInCI(t)
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		first, second := x.h.Evaluator, replica(x.h.Evaluator)
		first.Pass(t.Context())
		x.w.require(t, "the first replica's first pass", create(x.p, "action_required", "Not judged: #1 waits for a complete read of GitHub"), create(x.q, "action_required", "Not judged: #2 waits for a complete read of GitHub"))
		x.h.Clock.Advance(10 * time.Minute)
		second.Pass(t.Context())
		x.w.require(t, "the second replica's first pass, 10 minutes later")
		x.h.Clock.Advance(6 * time.Minute)
		first.Pass(t.Context())
		second.Pass(t.Context())
		first.Pass(t.Context())
		requireReadGapWrites(t, x.w, "the second replica's minute 6, 16 minutes after the stored time", http.MethodPatch, watched, x.p, x.q)
		x.h.Clock.Advance(10 * time.Minute)
		second.Pass(t.Context())
		first.Pass(t.Context())
		x.w.require(t, "both replicas past 15 minutes from their own starts")
	})
	t.Run("no hold applies in the gap, a queued pull request's included, and a queued one stays queued", func(t *testing.T) {
		s := snapshotOf(stale, now, p, queuedQ)
		s.MergeGroups = []string{"group"}
		verdicts := evaluate(s)
		requireGiveWayVerdict(t, verdicts, 1, why)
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
		requireKind(t, evaluate(snapshotOf(fresh, now, linked(1, "", nil), q)), 1, mergewindow.NotJudged, "Not judged: #1 waits for its Dispatch issue")
	})
	t.Run("a conflicting queue entry of lower rank holds nobody, and in the gap the head gives way", func(t *testing.T) {
		above, entry := linked(1, "ACME-1", &read), linked(2, "ACME-2", &read, queued)
		requireKind(t, evaluate(snapshotOf(fresh, now, above, entry)), 1, mergewindow.Free, freeTitle(1))
		verdicts := evaluate(snapshotOf(stale, now, above, entry))
		requireGiveWayVerdict(t, verdicts, 1, why)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	// A pull request whose reviews were not read gives way past the bound like every other head;
	// within it, the same pull request is Not judged on its reviews. Negative control: judging its
	// unread reviews before the give-way leaves #2 Not judged on its reviews in the gap, and the row
	// fails.
	t.Run("a pull request whose reviews were not read gives way too", func(t *testing.T) {
		unreadQ := linked(2, "ACME-1", &read, unreadReview)
		verdicts := evaluate(snapshotOf(stale, now, p, unreadQ))
		requireGiveWayVerdict(t, verdicts, 2, why)
		requireGiveWayVerdict(t, verdicts, 1, why)
		requireKind(t, evaluate(snapshotOf(fresh, now, p, unreadQ)), 2, mergewindow.NotJudged, "Not judged: #2 waits for GitHub's review decision for it")
	})
}

// No event marks the moment a repository gives way, so the evaluator's pass is due then: a pass
// before that moment answers it as its next pass, the first moment past GitHubReadBound after the
// start of the last complete read or, before any complete read, after not_read_since, whether the pass
// judged the repository or skipped its unchanged input; and the pass at that moment posts the
// give-way. A complete read before it wakes the evaluator itself (dispatch_merge_window).
// Negative control: answering PassInterval alone, the pass at minute 14 answers minute 19, four
// minutes after the window should have given way, and the first two rows fail; dropping the wake of
// a repository once its judgement in the pass fails answers a later moment, and the third row
// fails.
func TestEvaluatorGivesWayAtTheBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	// requireNext fails the test unless step answered its next pass no later than bound.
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
		x.h.Evaluator.FactWait = -1
		x.h.Approve(2, x.q)
		read := time.Now().UTC().Truncate(time.Second)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = $1`, read); err != nil {
			t.Fatalf("set the start of the last complete read: %v", err)
		}
		x.h.Clock = clocktest.New(read.Add(14 * time.Minute))
		x.h.Evaluator.Clock = x.h.Clock
		bound := read.Add(15*time.Minute + time.Nanosecond)
		next := x.h.Pass()
		x.w.require(t, "the pass 14 minutes after the read began", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
		requireNext(t, "the pass 14 minutes after the read began", next, bound)
		x.h.Clock.Advance(30 * time.Second)
		next = x.h.Pass()
		x.w.require(t, "the pass of the unchanged input 30 seconds later")
		requireNext(t, "the pass of the unchanged input 30 seconds later", next, bound)
		x.h.Clock.Set(next)
		x.h.Pass()
		requireReadGapWrites(t, x.w, "the pass at the moment the last one answered", http.MethodPost, read, x.p, x.q)
	})
	t.Run("before any complete read", func(t *testing.T) {
		t.Parallel()
		x := newPair(t)
		x.h.Evaluator.FactWait = -1
		x.h.Approve(2, x.q)
		if _, err := x.h.Store.Pool.Exec(t.Context(), `delete from merge_window_repositories`); err != nil {
			t.Fatal(err)
		}
		watched := time.Now().UTC().Truncate(time.Second)
		x.h.Clock = clocktest.New(watched)
		x.h.Evaluator.Clock = x.h.Clock
		bound := watched.Add(15*time.Minute + time.Nanosecond)
		x.h.Pass()
		x.w.require(t, "the first pass of a repository never read", create(x.p, "action_required", "Not judged: #1 waits for a complete read of GitHub"), create(x.q, "action_required", "Not judged: #2 waits for a complete read of GitHub"))
		x.h.Clock.Advance(14 * time.Minute)
		next := x.h.Pass()
		x.w.require(t, "the pass of the unchanged input 14 minutes later")
		requireNext(t, "the pass of the unchanged input 14 minutes later", next, bound)
		x.h.Clock.Set(next)
		x.h.Pass()
		requireReadGapWrites(t, x.w, "the pass at the moment the last one answered", http.MethodPatch, watched, x.p, x.q)
	})
	// o/r, whose first post GitHub answered 502, changes a second later, so the pass a second later
	// judges it, and its posted verdicts cannot be read: its judgement settles it into its pass
	// backoff. o/q's success posts in that pass, since o/r holds back nothing of it. That pass still
	// answers the moment o/r gives way, two seconds later, and the pass then posts the give-way.
	t.Run("a repository whose judgement fails", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		h.Evaluator.FactWait = -1
		start := time.Now().UTC().Truncate(time.Second)
		h.Clock = clocktest.New(start)
		h.Evaluator.Clock = h.Clock
		w := &writes{h: h}
		base := h.Origin.SHA("main")
		// o/r was last read whole 15 minutes less three seconds before the first pass, o/q then.
		read := start.Add(3*time.Second - 15*time.Minute)
		bound := start.Add(3*time.Second + time.Nanosecond)
		held, free, changed := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
		failed := failedChecks
		// o/r's #1 names no issue a read decided, so it is Not judged until o/r gives way.
		prs := map[string][]mergewindow.SnapshotPullRequest{
			"o/r": {{PullRequest: pull(1, mergewindow.DeliveryRank{}, atHead(held), failed)}},
		}
		h.Evaluator.Repos = []string{"o/r", "o/q"}
		h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			readAt := start
			if repo == "o/r" {
				readAt = read
			}
			return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: repo, ReadAt: &readAt, GitHubReadinessCompleteAt: &readAt,
				DefaultBranch: "main", BaseSHA: base, RequiredChecks: []string{"ci-ok"}, PullRequests: snapshotPullsAt(base, prs[repo])}, now), nil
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
		requireReadGapWrites(t, w, "the pass at the moment the last one answered", http.MethodPost, read, held, changed)
	})
}

// A repository that the window read but whose GitHub readiness facts no read has completed is
// unread as a whole (BuildSnapshot). It gives way 15 minutes after the first pass that found it
// so, not 15 minutes after merge_window_passes.watched_at, which the first pass of the window ever
// stored. Here the window has watched the repository for 25 days and judged its two pull requests
// once; then its completion is missing, as it was for every repository at the first pass of a
// release that made that completion a condition. That pass and the pass 14 minutes later write
// nothing, the second answers its next pass no later than the bound, and the pass past the bound
// gives way on both heads, naming the time of the first pass that found the completion missing.
// On 2027-01-01, a count from a watched_at of 2026-12-07 gave way at the first pass of Dispatch
// 93.1.0 on every open head of cybermonklabs/legion and theorem-labs/agent-infra, and legion's
// readiness read completed 10 minutes later. Negative control: counting from watched_at writes
// both give-way runs at the first pass that finds the completion missing, and the test fails
// there.
func TestARepositoryWatchedLongAgoGivesWay15MinutesAfterItsReadinessCompletionIsFirstFoundMissing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	x.h.Approve(2, x.q)
	start := time.Now().UTC().Truncate(time.Second)
	x.h.Clock = clocktest.New(start)
	x.h.Evaluator.Clock = x.h.Clock
	x.h.Pass()
	x.w.require(t, "the pass of the read repository", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	x.h.Exec(`update merge_window_passes set watched_at = $2 where repo = $1`, mergewindowtest.Repo, start.Add(-25*24*time.Hour))
	x.h.Exec(`update merge_window_repositories set github_readiness_complete_at = null where repo = $1`, mergewindowtest.Repo)
	gate := start.Add(time.Minute)
	x.h.Clock.Set(gate)
	x.h.Pass()
	x.w.require(t, "the first pass that finds the readiness completion missing")
	x.h.Clock.Set(gate.Add(14 * time.Minute))
	next := x.h.Pass()
	x.w.require(t, "14 minutes after that pass")
	if bound := gate.Add(mergewindow.GitHubReadBound + time.Nanosecond); next.After(bound) {
		t.Fatalf("the pass 14 minutes after the completion was found missing answers its next pass at %s, after the bound %s",
			next.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	}
	x.h.Clock.Set(gate.Add(mergewindow.GitHubReadBound + time.Second))
	x.h.Pass()
	requireReadGapWrites(t, x.w, "15 minutes after the completion was first found missing", http.MethodPost, gate, x.p, x.q)
}

// A pass that finds the repository read whole clears merge_window_passes.not_read_since, so each later
// gap counts its 15 minutes from its own first pass. Twice, an hour apart: the first pass that finds
// the readiness completion missing stores its time, the pass 14 minutes later writes nothing, the
// pass past the bound gives way on both heads naming that time, and the pass after a complete read
// judges both heads again and clears the column. Negative control: without the clearing in
// keepNotReadSince, the pass after gap 1's complete read still stores gap 1's time, and the test
// fails there.
func TestACompleteReadEndsNotReadSinceAndTheNextGapGetsItsOwn15Minutes(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	x.h.Approve(2, x.q)
	start := time.Now().UTC().Truncate(time.Second)
	x.h.Clock = clocktest.New(start)
	x.h.Evaluator.Clock = x.h.Clock
	requireNotReadSince := func(step string, want *time.Time) {
		t.Helper()
		var got *time.Time
		if err := x.h.Store.Pool.QueryRow(t.Context(), `select not_read_since from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
			t.Fatalf("%s stored not_read_since %v, want %v", step, got, want)
		}
	}
	x.h.Pass()
	x.w.since()
	requireNotReadSince("the pass of the read repository", nil)
	for n := range 2 {
		gap := fmt.Sprintf("gap %d: ", n+1)
		gate := start.Add(time.Duration(n)*time.Hour + time.Minute)
		x.h.Exec(`update merge_window_repositories set read_at = $2, github_readiness_complete_at = null where repo = $1`, mergewindowtest.Repo, gate)
		x.h.Clock.Set(gate)
		x.h.Pass()
		x.w.require(t, gap+"the first pass that finds the readiness completion missing")
		requireNotReadSince(gap+"the first pass that finds the readiness completion missing", &gate)
		x.h.Clock.Set(gate.Add(14 * time.Minute))
		x.h.Pass()
		x.w.require(t, gap+"14 minutes after that pass")
		x.h.Clock.Set(gate.Add(mergewindow.GitHubReadBound + time.Second))
		x.h.Pass()
		requireReadGapWrites(t, x.w, gap+"15 minutes after that pass", http.MethodPost, gate, x.p, x.q)
		read := gate.Add(20 * time.Minute)
		x.h.Exec(`update merge_window_repositories set read_at = $2, github_readiness_complete_at = $2 where repo = $1`, mergewindowtest.Repo, read)
		x.h.Clock.Set(read)
		x.h.Pass()
		if len(x.w.since()) != 2 {
			t.Fatalf("%sthe pass after the complete read did not judge both heads again", gap)
		}
		requireNotReadSince(gap+"the pass after the complete read", nil)
	}
}

func TestStatusNamesItsHolderAndItsPullRequest(t *testing.T) {
	t.Parallel()
	const shared = "shared"
	t.Run("two pull requests at one head, neither ready, one held", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 35), atHead(shared), failedChecks), pull(2, issueAt("ACME", 15), atHead(shared), failedChecks), pull(3, issueAt("ACME", 20)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...)).Heads
		requireHeadKind(t, verdicts, 1, "failure", mergewindow.Held, "Held by #3", 3)
		requireHeadKind(t, verdicts, 2, "failure", mergewindow.Free, "Held by #3")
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
		requireHeadKind(t, mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads, 2, "failure", mergewindow.Held, "Held by #3", 3)
	})
	// A deadlock case: ready #2 ranks highest and shares its head with ready #4; #3 ranks between
	// them and the head would add a conflict to it. Judged at #4's rank the head would be held by
	// #3, which #2 holds, and nothing would ever merge.
	t.Run("a shared head is judged at its top ready pull request's rank", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 10), atHead(shared)), pull(3, issueAt("ACME", 20)), pull(4, issueAt("ACME", 30), atHead(shared)))
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)}, edge{headOf(3), shared})).Heads
		requireHeadKind(t, verdicts, 2, "success", mergewindow.Free, freeTitle(2))
		requireHeadKind(t, verdicts, 4, "success", mergewindow.Free, "")
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #2", 2)
	})
	// A layer at a shared head takes the rank of the ready layer above it that needs it, and the
	// head is judged at that rank: #4 ranks above the layer #3 by their own ranks, but not above
	// the place 10 #3 takes from #2. So #5, at place 20, which conflicts with the head both ways,
	// cannot hold the head, and #3 holds #5 at place 10.
	t.Run("a layer at a shared head is judged at the rank it takes", func(t *testing.T) {
		s := window(pull(2, issueAt("ACME", 10), layerOf(7, "b3")), pull(3, issueAt("ACME", 40), atHead(shared), layerOf(7, "main")),
			pull(4, issueAt("ACME", 30), atHead(shared)), pull(5, issueAt("ACME", 20)))
		verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(5))...)).Heads
		requireHeadKind(t, verdicts, 3, "success", mergewindow.Free, freeTitle(3))
		requireHeadKind(t, verdicts, 4, "success", mergewindow.Free, freeTitle(3))
		requireKind(t, verdicts, 5, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a summary past its bound", func(t *testing.T) {
		var prs []mergewindow.PullRequest
		for n := 1; n <= 1500; n++ {
			prs = append(prs, pull(n, noIssue, atHead(shared)))
		}
		s := window(prs...)
		head, _ := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 1)
		if lines := strings.Count(head.Summary, "\n\n") + 1; len(head.Summary) > 60_000 || lines >= len(prs) || lines < 2 {
			t.Fatalf("the summary of 1500 pull requests at one head is %d bytes in %d lines; want at most 60,000 bytes and fewer lines than pull requests",
				len(head.Summary), lines)
		}
		if !strings.Contains(head.Summary, "check_name=merge-window") || !strings.Contains(head.Summary, "filter=all") {
			t.Fatalf("the truncated summary of %d bytes omitted the history notice", len(head.Summary))
		}
	})
	// Two ready pull requests of one issue at one head are tied tops: an issue above them holds
	// both, and one below them neither.
	t.Run("tied tops: held only when every top is held", func(t *testing.T) {
		tops := []mergewindow.PullRequest{pull(1, issueAt("ACME", 25), atHead(shared)), pull(2, issueAt("ACME", 25), atHead(shared))}
		s := window(append(tops, pull(3, issueAt("ACME", 30)))...)
		verdicts := mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads
		requireHeadKind(t, verdicts, 1, "success", mergewindow.Free, freeTitle(1))
		requireHeadKind(t, verdicts, 2, "success", mergewindow.Free, "")
		s = window(append(tops, pull(3, issueAt("ACME", 10)))...)
		verdicts = mergewindow.Evaluate(s, answer(s, edge{shared, headOf(3)})).Heads
		requireHeadKind(t, verdicts, 1, "failure", mergewindow.Held, "Held by #3", 3)
		requireHeadKind(t, verdicts, 2, "failure", mergewindow.Held, "Held by #3", 3)
	})
}

func TestAPullRequestNotReadyByItsReviewsStillGetsAVerdict(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 35), changesRequested), pull(2, issueAt("ACME", 20)), pull(3, issueAt("ACME", 40)))
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{2: {Take: true}, 3: {Take: true}}}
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
	s := window(pull(1, issueAt("ACME", 10), unreadReview), pull(2, issueAt("ACME", 20), atHead(headOf(1))))
	verdicts := mergewindow.Evaluate(s, answer(s)).Heads
	requireHeadKind(t, verdicts, 1, "action_required", mergewindow.NotJudged, "")
	requireHeadKind(t, verdicts, 2, "action_required", mergewindow.Free, "")
}

// A status that waits on a fact of another pull request names that pull request, the fact and the
// answer of the read that left the fact unread, as the pull request's own status does, and shows
// no answer against another fact. #2 (P1) is approved, and its change conflicts with #1's (P2), so
// #1's verdict waits on #2's. Each row leaves facts of #2 unread with their answers: the lines of
// #1 and, where #2 is a subject of the window, of #2 name the fact that decides #2's readiness and
// that fact's answer alone, cut at 200 characters, and each title names its pull request and that
// fact alone, #2 saying "its" of its own, and #1's naming #2 as the pull request that may hold it
// unless #2's trunk is read and is not the default branch. Negative control: a judge that names
// "the state of #2", or shows the answer of one fact of #2 beside another, fails its row.
func TestWindowNamesTheUnreadFactAndItsCause(t *testing.T) {
	t.Parallel()
	const (
		reviews = "GitHub did not return a review decision"
		checks  = "GitHub did not return a complete check rollup"
		stack   = "GitHub answered FORBIDDEN: Resource not accessible by integration"
		queue   = "the read of the merge queue failed: window GraphQL INTERNAL: Something went wrong while executing your query."
	)
	long := strings.Repeat("a", 199) + "bcd"
	own := map[string]string{"GitHub's review decision for #2": "GitHub's review decision for it", "the required checks of #2": "its required checks",
		"the queue of #2": "its queue"}
	for _, row := range []struct {
		name   string
		unread []string
		causes map[string]string
		change func(*mergewindow.PullRequest)
		fact   string // the fact both titles and both lines name
		shown  string // the answer both lines show after it, "" for none
		hidden string // text of an answer no line shows
		judged []int  // the pull requests with a verdict
		bare   bool
	}{
		{"its reviews", nil, map[string]string{mergewindow.UnreadReviews: reviews}, unreadReview,
			"GitHub's review decision for #2", reviews, "", []int{1, 2}, false},
		{"its checks", nil, map[string]string{mergewindow.UnreadChecks: checks}, unreadChecks,
			"the required checks of #2", checks, "", []int{1, 2}, false},
		{"its reviews and its checks, for two answers", nil,
			map[string]string{mergewindow.UnreadReviews: reviews, mergewindow.UnreadChecks: checks},
			func(p *mergewindow.PullRequest) { unreadReview(p); unreadChecks(p) },
			"GitHub's review decision for #2", reviews, checks, []int{1, 2}, false},
		{"its checks, beside an answer of its reviews alone", nil,
			map[string]string{mergewindow.UnreadReviews: reviews}, unreadChecks,
			"the required checks of #2", "", reviews, []int{1, 2}, false},
		{"its queue place", []string{mergewindow.UnreadQueue}, map[string]string{mergewindow.UnreadQueue: queue},
			failedChecks, "the queue of #2", queue, "", []int{1, 2}, false},
		{"its queue place, off the default branch", []string{mergewindow.UnreadQueue},
			map[string]string{mergewindow.UnreadQueue: queue, mergewindow.UnreadReviews: reviews},
			func(p *mergewindow.PullRequest) { p.BaseRef = "feature"; unreadReview(p) }, "the queue of #2", queue, reviews, []int{1}, true},
		{"an answer past 200 characters", nil, map[string]string{mergewindow.UnreadReviews: long}, unreadReview,
			"GitHub's review decision for #2", strings.Repeat("a", 199) + "b…", "bc", []int{1, 2}, false},
		{"no answer recorded", nil, nil, unreadReview, "GitHub's review decision for #2", "", "(", []int{1, 2}, false},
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
				title := "Not judged: #1 waits for whether #2 holds it; " + row.fact
				if row.bare {
					title = "Not judged: #1 waits for " + row.fact
				}
				if n == 2 {
					title = "Not judged: #2 waits for " + own[row.fact]
				}
				requireKind(t, verdicts, n, mergewindow.NotJudged, title)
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

	t.Run("its stack, off the default branch", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
			p.BaseRef, p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = "feature", "feature", "unselected-base"
			p.Unread = []string{mergewindow.UnreadStack}
			p.UnreadCauses = map[string]string{mergewindow.UnreadStack: stack}
		}))
		v := evaluate(s, conflictEdges(headOf(1), headOf(2))...).Heads
		requireKind(t, v, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the stack of #2")
		requireKind(t, v, 2, mergewindow.NotJudged, "Not judged: #2 waits for its stack")
		requireLine(t, v, 1, "Not read: the stack of #2 ("+stack+").")
		requireLine(t, v, 2, "Not read: the stack of #2 ("+stack+").")
	})
	t.Run("give-way keeps each unread fact and its cause after the unread-since text", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30), func(p *mergewindow.PullRequest) {
				unreadChecks(p)
				p.UnreadCauses = map[string]string{mergewindow.UnreadChecks: checks}
			}),
			pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
				unreadReview(p)
				p.UnreadCauses = map[string]string{mergewindow.UnreadReviews: long}
			}),
			pull(3, issueAt("ACME", 25), func(p *mergewindow.PullRequest) {
				reviewRequired(p)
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
		requireGiveWayVerdict(t, verdicts, 1, "GitHub not read since 2026-11-29T11:44:00Z")
		head, _ := verdictOf(t, verdicts, 1)
		want := "Not read: GitHub not read since 2026-11-29T11:44:00Z; " +
			"the required checks of #1 (" + checks + "); " +
			"GitHub's review decision for #2 (" + strings.Repeat("a", 199) + "b…); " +
			"the queue of #3 (" + queue + "); " +
			"the stack of #4 (" + stack + ")."
		if !strings.Contains(head.Summary, want) {
			t.Fatalf("the give-way summary = %q, want %q", head.Summary, want)
		}
	})
}

// A Not judged title names a fact of its own pull request before a fact of another, by the number
// the window keeps with each fact from where it reads it to the title, also where the replay sorts
// the other pull request's fact first. #2 and #3 are ready, their ranks unread, and their changes
// conflict: each rank decides whether #2 holds #3, and #3's facts sort #2's rank first. Control: a
// window that drops the numbers on the way (in the replay, its facts or the verdict) titles #3 with
// #2's rank, and fails.
func TestANotJudgedTitleNamesItsOwnFactBeforeOneTheReplaySortsFirst(t *testing.T) {
	t.Parallel()
	unreadRank := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
	}
	s := window(pull(2, unreadRank(2)), pull(3, unreadRank(3)))
	head, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(2), headOf(3))...)).Heads, 3)
	if want := []string{"the Dispatch issue of #2", "the Dispatch issue of #3"}; v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
		t.Fatalf("#3 = kind %d on %q, want Not judged on %q", v.Kind, v.Unread, want)
	}
	if want := "Not judged: #3 waits for its Dispatch issue"; head.Title != want {
		t.Fatalf("#3's title = %q, want %q", head.Title, want)
	}
}

// A fork at the commit of a stack's bottom layer does not hide that layer from the replay. #1 is
// the bottom layer, ready, and the bot takes it; #2, the layer above it at rank 5, has its required
// checks not read at its head; #3 at rank 20 is ready, the bot takes it, and its change conflicts with
// #1's; #4 at rank 10 is a fork at #1's commit, not in the queue, with its reviews not read. If
// #2's checks pass, #1 lands with #2's rank and holds #3, so #3 is Not judged on #2's required checks, not
// Free. Control: keeping one replay question for each conflict key drops #1's question, which
// shares #4's commit, and #3 is Free.
func TestAForkAtAStackBottomsCommitKeepsTheBottomInTheReplay(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 40), layerOf(7, "main")),
		pull(2, issueAt("ACME", 5), layerOf(7, "b1"), unreadChecks),
		pull(3, issueAt("ACME", 20)),
		pull(4, issueAt("ACME", 10), atHead("h1"), func(p *mergewindow.PullRequest) {
			p.CrossRepository, p.Unread = true, []string{mergewindow.UnreadReviews}
		}),
	)
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
	_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h3", "h1"})).Heads, 3)
	if v.Kind != mergewindow.NotJudged || !slices.ContainsFunc(v.Unread, func(f string) bool { return strings.HasPrefix(f, "the required checks of #2") }) {
		t.Fatalf("#3 = kind %d on %q, want Not judged on the required checks of #2", v.Kind, v.Unread)
	}
}

func admissionOf(t *testing.T, e mergewindow.Evaluation, n int) mergewindow.Admission {
	t.Helper()
	for _, c := range e.Admissions {
		if c.Number == n {
			return c
		}
	}
	t.Fatalf("no admission for #%d in %+v", n, e.Admissions)
	return mergewindow.Admission{}
}

func stackOverLayerOne(edit ...func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	two := append([]func(*mergewindow.PullRequest){layerOf(7, "b1"), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }}, edit...)
	s := window(pull(1, issueAt("ACME", 40), layerOf(7, "main")), pull(2, issueAt("ACME", 5), two...), pull(3, issueAt("ACME", 20)))
	s.QueueCap = 3
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
	return s
}

func checkThree(t *testing.T, e mergewindow.Evaluation, want mergewindow.VerdictKind, fact string, holder int, absent ...string) {
	t.Helper()
	h, v := verdictOf(t, e.Heads, 3)
	if v.Kind != want {
		t.Fatalf("#3 = kind %d on %q, title %q; want kind %d", v.Kind, v.Unread, h.Title, want)
	}
	switch k := slices.IndexFunc(e.Admissions, func(c mergewindow.Admission) bool { return c.Number == 3 }); {
	case k < 0 && want != mergewindow.NotJudged:
		t.Fatalf("no admission for #3 in %+v", e.Admissions)
	case k >= 0 && e.Admissions[k].Kind != want:
		t.Fatalf("#3's admission = kind %d (%q); want kind %d, as its verdict", e.Admissions[k].Kind, e.Admissions[k].Reason, want)
	}
	if want != mergewindow.NotJudged {
		return
	}
	if !slices.Contains(v.Unread, fact) {
		t.Fatalf("#3 is Not judged on %q; want %s among them", v.Unread, fact)
	}
	if v.Asked[fact] != holder {
		t.Fatalf("#3 names %v; want #%d for %s", v.Asked, holder, fact)
	}
	for _, f := range absent {
		if slices.Contains(v.Unread, f) {
			t.Fatalf("#3 is Not judged on %q; want %s not among them, since it decides no outcome", v.Unread, f)
		}
	}
}

// Under a queue cap the replay tries the queue place of a layer whose stack is unread too, where
// the merge bot's answer cannot be tried for it. In each row #3's change conflicts with #1's, and
// #2's stack and queue place are unread. If the queue holds #2, #1 lands with #2's rank and holds
// #3, so #3 is Not judged on the queue of #2, names #1, and the bot may not take it. Rows: #2 has
// no approval, so only the queue can land it, and no answer of the bot changes an outcome; the same
// with #1's reviews unread too; #2 is approved and already in flight, where the bot has nothing to
// answer. In each row the replay tries no answer of the bot for #2. Control: #2 with no approval
// and its queue place read, so nothing lands #2 and #3 is Free.
func TestTheReplayTriesTheQueuePlaceOfALayerWhoseStackIsUnread(t *testing.T) {
	t.Parallel()
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name         string
		edit         []func(*mergewindow.PullRequest)
		inFlight     bool
		reviewsOfOne bool
		want         mergewindow.VerdictKind
	}{
		{"no approval", []func(*mergewindow.PullRequest){reviewRequired, queueUnread}, false, false, mergewindow.NotJudged},
		{"no approval, #1's reviews unread", []func(*mergewindow.PullRequest){reviewRequired, queueUnread}, false, true, mergewindow.NotJudged},
		{"approved and in flight", []func(*mergewindow.PullRequest){queueUnread}, true, false, mergewindow.NotJudged},
		{"control: no approval, its queue place read", []func(*mergewindow.PullRequest){reviewRequired}, false, false, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := stackOverLayerOne(row.edit...)
			if row.inFlight {
				s.Bot.InFlight = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
			}
			if row.reviewsOfOne {
				unreadReview(&s.PullRequests[0])
			}
			a := answer(s, edge{"h3", "h1"})
			checkThree(t, mergewindow.Evaluate(s, a), row.want, "the queue of #2", 1, "whether the merge bot takes #2")
			if tried := mergewindow.ReplayedFacts(s, a, 3); row.want == mergewindow.NotJudged && slices.Contains(tried, "whether the merge bot takes #2") {
				t.Fatalf("the replay for #3 tries %q; want no answer of the bot", tried)
			}
		})
	}
}

// Under a queue cap the replay tries whether the bot takes a layer whose stack is unread. The bot
// is asked only about a pull request whose trunk is known, so it has not answered for such a layer,
// and the window must not read that silence as a refusal. #2's queue place is read, outside the
// queue, and #3's change conflicts with #1's. Once #2's stack is read, the bot may take #2, which
// lends #1 its rank so that #1 holds #3: #3 is Not judged on the stack of #2, names #1, and the bot
// may not take it. Rows: #2 is ready; its checks are read only at an older head; it is a draft as
// last read, but its state at its head is unread, so it may be ready. Control: #2 is a fork, which
// the bot never takes, so #3 is Free.
func TestTheReplayTriesTheBotsTakeOfALayerWhoseStackIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*mergewindow.PullRequest)
		want mergewindow.VerdictKind
	}{
		{"a ready layer", func(*mergewindow.PullRequest) {}, mergewindow.NotJudged},
		{"a layer whose checks are read at an older head", checksReadAtOlderHead, mergewindow.NotJudged},
		{"a draft whose state is unread", func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState)
		}, mergewindow.NotJudged},
		{"control: a fork", func(p *mergewindow.PullRequest) { p.CrossRepository = true }, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := stackOverLayerOne(row.edit)
			checkThree(t, mergewindow.Evaluate(s, answer(s, edge{"h3", "h1"})), row.want, "the stack of #2", 1)
		})
	}
}

// Under a queue cap the replay tries the bot's answer for a layer whose stack is unread and whose
// required check still runs: once its stack is read, the bot may let it hold lower work while the
// check runs. #2's queue place is read, outside the queue, its required check runs at its head
// under a running-holder limit, and #3's change conflicts with #2's alone, so #1 is no peer of #3.
// Where #2's stack reads as #1's stack on main, #2 holds #3 while its check runs, so #3 is Not
// judged on the stack of #2 and names #2. Control: #2's required check failed, so it holds nothing
// and #3 is Free. Without either fix (the bot's answer tried for #2, and #1's stack among the stacks
// the replay tries for #2, which a layer read into a stack shares with each layer below it), #3 is
// Free.
func TestTheReplayTriesTheBotsAnswerForARunningLayerWhoseStackIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		state, conclusion string
		want              mergewindow.VerdictKind
	}{
		{"its check runs", "IN_PROGRESS", "", mergewindow.NotJudged},
		{"control: its check failed", "COMPLETED", "FAILURE", mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := stackOverLayerOne(func(p *mergewindow.PullRequest) {
				ci := &p.GitHubReadiness.HeadChecks.Contexts[0]
				ci.State, ci.Conclusion = row.state, row.conclusion
				p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			})
			s.RunningHolderLimit = 90 * time.Minute
			checkThree(t, mergewindow.Evaluate(s, answer(s, edge{"h3", "h2"})), row.want, "the stack of #2", 2)
		})
	}
}

// The replay names a possible holder that an outcome itself names, not only one that an outcome
// holds by. #1's own issue is unread, its change conflicts with #2's, and the bot takes it; #2 at
// rank 10 is a layer of a stack on main, its reviews are unread, and the bot could not read the
// Dispatch results of its issue. Where #2's reviews approve it, #2 may hold #1, but the bot's
// answer is still unread, so that outcome is itself Not judged and names #2; where they do not, #2
// holds nothing. So #1 is Not judged on GitHub's review decision for #2 and names #2 for it, in its
// names and its line. Control: the bot answers that it does not take #2, so no outcome lets #2 hold #1 and #1
// names nobody.
func TestTheReplayNamesAHolderThatAnOutcomeNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		take  mergewindow.BotTake
		named bool
	}{
		{"the bot's answer for #2 unread", mergewindow.BotTake{Unread: "the Dispatch results of #2's issue"}, true},
		{"control: the bot does not take #2", mergewindow.BotTake{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1", LinkUnread: true}),
				pull(2, issueAt("ACME", 10), layerOf(7, "main"), unreadReview),
			)
			s.QueueCap = 1
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: row.take}}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h1", "h2"})).Heads, 1)
			const fact = "GitHub's review decision for #2"
			if !row.named {
				if len(v.Asked) != 0 || slices.Contains(possibleHolders(v.Line), 2) {
					t.Fatalf("#1 names %v and its line is %q; want no possible holder", v.Asked, v.Line)
				}
				return
			}
			if v.Kind != mergewindow.NotJudged {
				t.Fatalf("#1 = kind %d on %q, title %q; want Not judged", v.Kind, v.Unread, h.Title)
			}
			if !slices.Contains(v.Unread, fact) {
				t.Fatalf("#1 is Not judged on %q; want %s among them", v.Unread, fact)
			}
			if v.Asked[fact] != 2 {
				t.Fatalf("#1 names %v; want #2 for %s", v.Asked, fact)
			}
			if !slices.Contains(possibleHolders(v.Line), 2) {
				t.Fatalf("#1's line %q names no #2 as a possible holder", v.Line)
			}
		})
	}
}

// A verdict names a possible holder only by a fact it lists as unread (PullRequestVerdict.Asked).
// Rows: an outcome of the replay names a holder by a fact that does not change the verdict (#1, a
// layer of a stack on main, waits for its own state; #2's reviews and the bot's answer for it are
// unread); the replay has more facts than it tries, where the window's own judgement named #2
// for its queue place at an older head, which the replay does not try (#1 conflicts with that
// queue head and with five higher pull requests whose checks are read only at older heads); and
// a head two ready pull requests share, where #2 shows the Held verdict of its top subject #1:
// queued #4 at rank 5 holds both by rank, and #2's own judgement named #3, whose checks are read
// only at an older head, as a possible holder of #2 alone, by a fact the shared verdict does not
// list. Without the check, #1 names #2, and in the last row #2 names #3, by a fact it does not list.
func TestAReplayNamesAHolderOnlyByAFactTheVerdictLists(t *testing.T) {
	t.Parallel()
	older := checksReadAtOlderHead
	for _, row := range []struct {
		name     string
		subject  int
		want     mergewindow.VerdictKind
		snapshot func() (mergewindow.Snapshot, []edge)
	}{
		{"an outcome names a holder by a fact that decides nothing", 1, mergewindow.NotJudged, func() (mergewindow.Snapshot, []edge) {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadState} }),
				pull(2, issueAt("ACME", 10), unreadReview),
			)
			s.QueueCap = 3
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{2: {Unread: "the Dispatch results of #2's issue"}}}
			return s, []edge{{"h1", "h2"}}
		}},
		{"more facts than the replay tries", 1, mergewindow.NotJudged, func() (mergewindow.Snapshot, []edge) {
			prs := []mergewindow.PullRequest{
				pull(1, issueAt("ACME", 50)),
				pull(2, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
					p.Unread, p.QueueHead = []string{mergewindow.UnreadQueue}, "q2"
				}),
			}
			edges := []edge{{"h1", "q2"}}
			for n := 3; n <= 7; n++ {
				prs = append(prs, pull(n, issueAt("ACME", n), older))
				edges = append(edges, edge{"h1", headOf(n)})
			}
			return window(prs...), edges
		}},
		{"a shared head's Held verdict", 2, mergewindow.Held, func() (mergewindow.Snapshot, []edge) {
			return window(
				pull(1, issueAt("ACME", 10)),
				pull(2, issueAt("ACME", 30), atHead("h1")),
				pull(3, issueAt("ACME", 20), older),
				pull(4, issueAt("ACME", 5), queued),
			), []edge{{"h1", "h4"}, {"h1", "h3"}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, edges := row.snapshot()
			heads := mergewindow.Evaluate(s, answer(s, edges...)).Heads
			if _, v := verdictOf(t, heads, row.subject); v.Kind != row.want {
				t.Fatalf("#%d = kind %d on %q; want kind %d", row.subject, v.Kind, v.Unread, row.want)
			}
			for _, h := range heads {
				for _, v := range h.PullRequests {
					for fact, n := range v.Asked {
						if !slices.Contains(v.Unread, fact) {
							t.Errorf("#%d names #%d for %q, which it does not list as unread (%q)", v.Number, n, fact, v.Unread)
						}
					}
				}
			}
		})
	}
}

// A draft whose state at its head is unread may be ready, so the replay tries it where its change
// conflicts with a lower pull request's directly, as it does where it would lend its rank to a
// layer below it. #2 was a draft when last read, its state at its head and its stack are unread,
// and #3's change conflicts with #2's alone. Where #2's state reads ready, its stack reads as #1's
// stack on main and the merge bot takes it, #2 holds #3: #3 is Not judged on the stack of #2, names
// #2, and the bot may not take it. Control: #2 is a draft as read at its head, so nothing lands it
// and #3 is Free.
func TestTheReplayTriesADraftWhoseStateIsUnreadInADirectConflict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*mergewindow.PullRequest)
		want mergewindow.VerdictKind
	}{
		{"a draft whose state is unread", func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState)
		}, mergewindow.NotJudged},
		{"control: a draft as read at its head", func(p *mergewindow.PullRequest) { p.Draft = true }, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := stackOverLayerOne(row.edit)
			checkThree(t, mergewindow.Evaluate(s, answer(s, edge{"h3", "h2"})), row.want, "the stack of #2", 2)
		})
	}
}

// A pull request with no Dispatch issue is never above another, so the window asks nothing about it
// as a possible holder unless a layer above it lends it a rank, also a layer the merge queue holds,
// which lends that rank as read now. #1, a ready bottom layer of a stack on main with no issue,
// takes rank 5 from #2, its upper layer, which the queue holds; #3 at rank 20 is a layer above
// unrelated #4, with its stack unread. Once #3's stack reads onto main, #1 may hold it, so the
// window asks whether #3's change conflicts with #1's. Control: #2 has no issue either, so #1 at
// best ties with #3 and the window asks nothing about #1.
func TestATieCountsTheRankAQueuedLayerLends(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		asks bool
	}{
		{"a queued upper layer with an issue", issueAt("ACME", 5), true},
		{"control: a queued upper layer with no issue", mergewindow.DeliveryRank{Known: true}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, mergewindow.DeliveryRank{Known: true}, layerOf(7, "main")),
				pull(2, row.rank, layerOf(7, "b1"), queued),
				pull(3, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
					p.BaseRef, p.Unread = "b4", []string{mergewindow.UnreadStack}
					p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = "b4", ""
				}),
				pull(4, issueAt("ACME", 50)),
			)
			s.QueueCap, s.Queue = 3, inQueue(2)
			if got := asks(s, "h3", "h1"); got != row.asks {
				t.Fatalf("the window asks whether #3's change conflicts with #1's: %t; want %t (it asks %v)", got, row.asks, mergewindow.Needed(s))
			}
		})
	}
}

// A layer that the merge queue holds, as read, whose stack is unread may lend its rank to the
// layers below it once its stack reads onto main, so the replay tries its stack where it decides
// whether a layer below it holds the subject. #3 at rank 20 is ready, the merge bot takes it, and
// its change conflicts with #1's; the queue holds #2, under a cap of three. Rows: #1, the bottom
// layer of stack 7 on main, has no Dispatch issue and its checks are unread; #2 at rank 5 is the
// layer above it with its stack unread; #4 at rank 10, the layer above #2, is read in stack 7 and
// its required check failed. Where #1's checks pass and #2's stack reads as stack 7, #2 lends #1
// rank 5 and #1 holds #3, so #3 is Not judged on the stack of #2 and names #1. The same where #1 is
// ready at rank 40 and there is no #4. Controls: #1's checks pass and #2 reads in stack 7, so #1
// holds #3; #2 has no issue either, so #1 at best ties with #3 and #3 is Free.
func TestTheReplayTriesTheStackOfAQueuedLayerThatMayLendItsRank(t *testing.T) {
	t.Parallel()
	noIssue := mergewindow.DeliveryRank{Known: true}
	bottomUnread := func(rank mergewindow.DeliveryRank, read bool) mergewindow.Snapshot {
		one := pull(1, noIssue, layerOf(7, "main"), unreadChecks)
		two := pull(2, rank, layerOf(7, "b1"), queued, func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} })
		if read {
			restoreChecks(&one)
			two.Unread = nil
		}
		four := pull(4, issueAt("ACME", 10), layerOf(7, "b2"), failedChecks)
		s := window(one, two, four, pull(3, issueAt("ACME", 20)))
		s.QueueCap, s.Queue = 3, inQueue(2)
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
		return s
	}
	for _, row := range []struct {
		name     string
		snapshot func() mergewindow.Snapshot
		want     mergewindow.VerdictKind
	}{
		{"a bottom with no issue and its checks unread", func() mergewindow.Snapshot { return bottomUnread(issueAt("ACME", 5), false) }, mergewindow.NotJudged},
		{"a ready bottom at rank 40", func() mergewindow.Snapshot {
			s := stackOverLayerOne(queued)
			s.Queue = inQueue(2)
			return s
		}, mergewindow.NotJudged},
		{"control: #1's checks and #2's stack read", func() mergewindow.Snapshot { return bottomUnread(issueAt("ACME", 5), true) }, mergewindow.Held},
		{"control: #2 with no issue", func() mergewindow.Snapshot { return bottomUnread(noIssue, false) }, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.snapshot()
			e := mergewindow.Evaluate(s, answer(s, edge{"h3", "h1"}))
			if row.want != mergewindow.Held {
				checkThree(t, e, row.want, "the stack of #2", 1)
				return
			}
			if h, v := verdictOf(t, e.Heads, 3); v.Kind != mergewindow.Held || !slices.ContainsFunc(v.Holders, func(x mergewindow.Holder) bool { return x.Number == 1 }) {
				t.Fatalf("#3 = kind %d held by %+v, title %q; want Held by #1", v.Kind, v.Holders, h.Title)
			}
			for _, c := range e.Admissions {
				if c.Number == 3 {
					t.Fatalf("#3 has admission %+v; want none while #1 holds it", c)
				}
			}
		})
	}
}

// The replay tries for a layer whose stack is unread only the stacks that its layers below it
// leave: a layer read into a stack lands only in the stack of each layer below it (stackRun), so
// where a layer below it is read in a stack on main, the replay tries that stack and one other,
// which lands it in no run, as any other would. #1 and #3 are read in stacks 7 and 8 on main; #2
// and #4, their upper layers at ranks 30 and 40, have their stacks unread; ready #5 at rank 10
// conflicts with #2 and #4 alone, under a queue cap with room and no merge bot. The replay tries
// the stack of #2 in stack 7 and one other, and that of #4 in stack 8 and one other. No outcome
// puts #2 or #4 above #5, so #5 is Free. Control: #2 at rank 5, which holds #5 where its stack
// reads as #1's, so #5 is Not judged on the stack of #2 and names #2.
func TestTheReplayTriesTheStacksTheLayersBelowLeave(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		want mergewindow.VerdictKind
	}{
		{"both upper layers below #5", issueAt("ACME", 30), mergewindow.Free},
		{"control: #2 above #5", issueAt("ACME", 5), mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			unread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }
			s := window(
				pull(1, issueAt("ACME", 50), layerOf(7, "main")),
				pull(2, row.rank, layerOf(7, "b1"), unread),
				pull(3, issueAt("ACME", 60), layerOf(8, "main")),
				pull(4, issueAt("ACME", 40), layerOf(8, "b3"), unread),
				pull(5, issueAt("ACME", 10)),
			)
			s.QueueCap = 10
			a := answer(s, edge{"h5", "h2"}, edge{"h5", "h4"})
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 5)
			if v.Kind != row.want {
				t.Fatalf("#5 = kind %d on %q, title %q; want kind %d", v.Kind, v.Unread, h.Title, row.want)
			}
			if row.want == mergewindow.NotJudged && v.Asked["the stack of #2"] != 2 {
				t.Fatalf("#5 is Not judged on %q and names %v; want #2 for the stack of #2", v.Unread, v.Asked)
			}
			want := map[string][]int{"the stack of #2": {7, -1}, "the stack of #4": {8, -1}}
			if got := mergewindow.ReplayedStacks(s, a, 5); row.want == mergewindow.Free && !maps.EqualFunc(got, want, slices.Equal[[]int]) {
				t.Fatalf("the replay for #5 tries the stacks %v; want %v", got, want)
			}
		})
	}
}

// The replay tries the facts of a conflict question's peer also where that peer holds the subject
// in no outcome, since such a fact may still decide another verdict that decides the subject's:
// which head takes a place under the queue cap, how many places a head in the queue takes, or
// whether a lower layer of the subject's lands. Rows, each Not judged, where one outcome of such a
// fact frees the subject and another does not:
//   - cap 1; #1 and #2 at rank 10 are ready and tie for the place; #3 at rank 5, its stack unread,
//     holds lower work while its required check runs, and #1's change conflicts with #3's; #4 at
//     rank 40, at #1's head, is a draft as last read, its state unread, read in stack 7 with no
//     layer below it; #2's change conflicts with #1's, so #2 asks about #4 too. Where #3's stack
//     reads as stack 7, #1's head joins #3's stack, #3 holds #1 no more, and #1 takes the place
//     before #2, so both are Not judged;
//   - cap 2; the queue holds #2 at rank 30, the upper layer of #1's stack 7 on main; #3 at rank 40
//     is at #2's head, its state unread, and #1's change conflicts with #3's. Where #3's state reads
//     ready, #3 takes the place beside #2 and #1 waits, so #1 is Not judged: #3 a draft as last
//     read; #3 open as last read and read in stack 8 with no layer below it; #3 a draft as last
//     read in stack 8 with no layer below it, which takes no place as read now;
//   - cap 4, room for all; #1 at rank 20, the bottom layer of stack 7 on main, has a failed
//     required check; #2 at rank 10, the layer above it, is ready; #3 at rank 40 is ready at #1's head, and
//     its change conflicts with that of #4 at rank 30, a draft as last read whose state is unread.
//     Where #4's state reads ready, #4 holds #3, so it holds #1's head, and #2 waits for its layer.
//
// Where the replay leaves out the facts of a peer whose ranks can be above no rank of the subject's
// run, each subject is Free, Held or waits for the cap or its layer, a verdict that a read of those
// facts may undo.
func TestTheReplayTriesThePeerFactsThatHoldTheSubjectInNoOutcome(t *testing.T) {
	t.Parallel()
	stateUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadState} }
	noLayerBelow := func(stack int) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			p.BaseRef, p.Stack = "gone", &mergewindow.StackPlace{Number: stack, Trunk: "main"}
			p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = "gone", ""
		}
	}
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	queuedHead := func(three ...func(*mergewindow.PullRequest)) func() (mergewindow.Snapshot, []edge, []int) {
		return func() (mergewindow.Snapshot, []edge, []int) {
			s := window(
				pull(1, issueAt("ACME", 10), layerOf(7, "main")),
				pull(2, issueAt("ACME", 30), layerOf(7, "b1"), queued),
				pull(3, issueAt("ACME", 40), append([]func(*mergewindow.PullRequest){atHead("h2"), stateUnread}, three...)...),
			)
			s.QueueCap, s.Queue = 2, inQueue(2)
			return s, []edge{{"h1", "h2"}}, []int{1}
		}
	}
	for _, row := range []struct {
		name     string
		snapshot func() (mergewindow.Snapshot, []edge, []int)
	}{
		{"a draft at a tied head whose stack another layer may read into", func() (mergewindow.Snapshot, []edge, []int) {
			three := pull(3, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadStack}
				ci := &p.GitHubReadiness.HeadChecks.Contexts[0]
				ci.State, ci.Conclusion = "IN_PROGRESS", ""
				p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			})
			four := pull(4, issueAt("ACME", 40), atHead("h1"), draft, stateUnread, noLayerBelow(7))
			s := window(pull(1, issueAt("ACME", 10)), pull(2, issueAt("ACME", 10)), three, four)
			s.QueueCap, s.RunningHolderLimit = 1, 90*time.Minute
			return s, []edge{{"h1", "h3"}, {"h2", "h1"}}, []int{1, 2}
		}},
		{"a draft at the queued head, its state unread", queuedHead(draft)},
		{"an open pull request at the queued head, its state unread", queuedHead(noLayerBelow(8))},
		{"a draft at the queued head with no layer below it, its state unread", queuedHead(draft, noLayerBelow(8))},
		{"a peer that may hold a pull request at a lower layer's head", func() (mergewindow.Snapshot, []edge, []int) {
			s := window(
				pull(1, issueAt("ACME", 20), layerOf(7, "main"), failedChecks),
				pull(2, issueAt("ACME", 10), layerOf(7, "b1")),
				pull(3, issueAt("ACME", 40), atHead("h1")),
				pull(4, issueAt("ACME", 30), draft, stateUnread),
			)
			s.QueueCap = 4
			return s, []edge{{"h1", "h4"}}, []int{2}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, edges, subjects := row.snapshot()
			e := mergewindow.Evaluate(s, answer(s, edges...))
			for _, n := range subjects {
				if h, v := verdictOf(t, e.Heads, n); v.Kind != mergewindow.NotJudged {
					t.Errorf("#%d = kind %d on %q held by %+v, title %q; want Not judged", n, v.Kind, v.Unread, v.Holders, h.Title)
				}
				for _, c := range e.Admissions {
					if c.Number == n && c.Kind != mergewindow.NotJudged {
						t.Errorf("#%d's admission = kind %d (%q); want Not judged, as its verdict", n, c.Kind, c.Reason)
					}
				}
			}
		})
	}
}

// The replay decides the verdicts that its outcomes agree on where two layers whose stacks are
// unread, and the merge bot's answers for them, make more outcomes than sixteen. Eight ready pull
// requests; #2 at rank 30 above #1 in stack 7 and #4 at rank 40 above #3 in stack 8 have their
// stacks unread, and the bot, on, takes the six others and has not answered for #2 or #4; #5 at
// rank 10 conflicts with #2, #4 and #7; the queue is empty. The replay of #5 tries the stacks of #2
// and #4 and the bot's answers for both, 36 outcomes. In each, #5 is Free and holds #7, so #5 is
// Free and #7 Held by #5 under each cap, and the places go to the others in rank order. Where the
// replay gives up past sixteen outcomes, every pull request is Not judged under caps 3, 2 and 1,
// and #5 under cap 10.
func TestTheReplayDecidesTwoUnreadStacksWithTheBotOnUnderEachCap(t *testing.T) {
	t.Parallel()
	const free, held, unread, waits = mergewindow.Free, mergewindow.Held, mergewindow.NotJudged, mergewindow.WaitsForCap
	stackUnread := func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
	}
	for _, row := range []struct {
		limit int
		want  [9]mergewindow.VerdictKind
	}{
		{10, [9]mergewindow.VerdictKind{1: free, 2: unread, 3: free, 4: unread, 5: free, 6: free, 7: held, 8: free}},
		{3, [9]mergewindow.VerdictKind{1: unread, 2: unread, 3: unread, 4: unread, 5: free, 6: free, 7: held, 8: waits}},
		{2, [9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: held, 8: waits}},
		{1, [9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: waits, 7: held, 8: waits}},
	} {
		t.Run(fmt.Sprintf("cap %d", row.limit), func(t *testing.T) {
			t.Parallel()
			s := capped(row.limit, nil,
				pull(1, issueAt("ACME", 50), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(7, "b1"), stackUnread),
				pull(3, issueAt("ACME", 60), layerOf(8, "main")), pull(4, issueAt("ACME", 40), layerOf(8, "b3"), stackUnread),
				pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 20)),
				pull(7, issueAt("ACME", 25)), pull(8, issueAt("ACME", 70)),
			)
			take := mergewindow.BotTake{Take: true}
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: take, 3: take, 5: take, 6: take, 7: take, 8: take}}
			edges := slices.Concat(conflictEdges("h5", "h2"), conflictEdges("h5", "h4"), conflictEdges("h5", "h7"))
			e := capEvaluate(s, edges, make(mergewindow.Answers))
			for n := 1; n <= 8; n++ {
				h, v := verdictOf(t, e.Heads, n)
				if v.Kind != row.want[n] {
					t.Errorf("#%d = kind %d on %q held by %+v, title %q; want kind %d", n, v.Kind, v.Unread, v.Holders, h.Title, row.want[n])
				}
				if n == 7 && !slices.ContainsFunc(v.Holders, func(x mergewindow.Holder) bool { return x.Number == 5 }) {
					t.Errorf("#7 held by %+v; want #5 among its holders", v.Holders)
				}
			}
		})
	}
}

// The replay decides the verdicts that its outcomes agree on where the two layers whose stacks are
// unread conflict with pull requests in front of them under cap 3, with the eight pull requests,
// ranks and answers of the merge bot of the test above. #5, #6 and #7, at ranks 10, 20 and 25, take
// the three places in each outcome where none of them is held, so #1, #3 and #8 wait for the cap;
// #2 and #4 are Not judged on their own stacks. #8 at rank 70 is held by #2 and #4 where it
// conflicts with them and either of them is ready, and waits for the cap where neither is, so it is
// Not judged on their stacks; where #5 holds #7, the third place goes to #2, #4 or #1, by their
// stacks, and #1 and #3 are Not judged. Where the replay gives up past sixteen outcomes, every pull
// request but #5 is Not judged in the first three rows.
func TestTheReplayDecidesWhereTwoUnreadStacksConflictWithPullRequestsInFront(t *testing.T) {
	t.Parallel()
	const free, held, unread, waits = mergewindow.Free, mergewindow.Held, mergewindow.NotJudged, mergewindow.WaitsForCap
	stackUnread := func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
	}
	for _, row := range []struct {
		name  string
		edges []edge
		want  [9]mergewindow.VerdictKind
	}{
		{"#5 conflicts with #2 and #4", slices.Concat(conflictEdges("h5", "h2"), conflictEdges("h5", "h4")),
			[9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: free, 8: waits}},
		{"#6 conflicts with #2 and #4", slices.Concat(conflictEdges("h6", "h2"), conflictEdges("h6", "h4")),
			[9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: free, 8: waits}},
		{"#5 conflicts with #2 and #6 with #4", slices.Concat(conflictEdges("h5", "h2"), conflictEdges("h6", "h4")),
			[9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: free, 8: waits}},
		{"#5 conflicts with #2 alone", conflictEdges("h5", "h2"),
			[9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: free, 8: waits}},
		{"#8 conflicts with #2 and #4", slices.Concat(conflictEdges("h8", "h2"), conflictEdges("h8", "h4")),
			[9]mergewindow.VerdictKind{1: waits, 2: unread, 3: waits, 4: unread, 5: free, 6: free, 7: free, 8: unread}},
		{"#5 conflicts with #7 alone", conflictEdges("h5", "h7"),
			[9]mergewindow.VerdictKind{1: unread, 2: unread, 3: unread, 4: unread, 5: free, 6: free, 7: held, 8: waits}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(3, nil,
				pull(1, issueAt("ACME", 50), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(7, "b1"), stackUnread),
				pull(3, issueAt("ACME", 60), layerOf(8, "main")), pull(4, issueAt("ACME", 40), layerOf(8, "b3"), stackUnread),
				pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 20)),
				pull(7, issueAt("ACME", 25)), pull(8, issueAt("ACME", 70)),
			)
			take := mergewindow.BotTake{Take: true}
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: take, 3: take, 5: take, 6: take, 7: take, 8: take}}
			e := capEvaluate(s, row.edges, make(mergewindow.Answers))
			for n := 1; n <= 8; n++ {
				if h, v := verdictOf(t, e.Heads, n); v.Kind != row.want[n] {
					t.Errorf("#%d = kind %d on %q held by %+v, title %q; want kind %d", n, v.Kind, v.Unread, v.Holders, h.Title, row.want[n])
				}
			}
		})
	}
}

// A stack that stays unread for the read bound holds only its own layers and the pull requests that
// an outcome of it holds; every other pull request goes on. #2 at rank 30 is the upper layer of a
// stack on main whose lower layer is #1 at rank 50; its stack is unread, so whether it is a run on
// main that takes a place is unread. #4 at rank 10 takes one of the two places of the cap; #3 at rank
// 40, the subject, takes the other where #2 is no run and waits for the cap where #2 is. Rows: before
// the bound, #3 is Not judged on the stack of #2; after it (StackUnreadEnded), the stack of #2 holds
// #3 in no outcome, so #3 is Free whatever place #2 would take once read. Control: #2 conflicts with
// #3 too, so where it is a run on main it holds #3 by its rank, and #3 stays Not judged on the stack
// of #2 after the bound. #2 is Not judged on its own stack in each row.
func TestAStackUnreadPastTheReadBoundHoldsOnlyWhatAnOutcomeOfItHolds(t *testing.T) {
	t.Parallel()
	const fact = "the stack of #2"
	for _, row := range []struct {
		name     string
		ended    bool
		edges    []edge
		want     mergewindow.VerdictKind
		wantFact bool
	}{
		{"before the read bound", false, nil, mergewindow.NotJudged, true},
		{"after the read bound", true, nil, mergewindow.Free, false},
		{"control: an outcome of the stack holds the subject", true, conflictEdges("h2", "h3"), mergewindow.NotJudged, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(2, nil,
				pull(1, issueAt("ACME", 50), layerOf(7, "main")),
				pull(2, issueAt("ACME", 30), layerOf(7, "b1"), func(p *mergewindow.PullRequest) {
					p.Stack, p.Unread, p.StackUnreadEnded = nil, []string{mergewindow.UnreadStack}, row.ended
				}),
				pull(3, issueAt("ACME", 40)),
				pull(4, issueAt("ACME", 10)),
			)
			e := capEvaluate(s, row.edges, make(mergewindow.Answers))
			h, v := verdictOf(t, e.Heads, 3)
			if v.Kind != row.want || slices.Contains(v.Unread, fact) != row.wantFact {
				t.Errorf("#3 = kind %d on %q held by %+v, title %q; want kind %d, on %q %v", v.Kind, v.Unread, v.Holders, h.Title, row.want, fact, row.wantFact)
			}
			if h, v := verdictOf(t, e.Heads, 2); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, fact) {
				t.Errorf("#2 = kind %d on %q, title %q; want Not judged on %q", v.Kind, v.Unread, h.Title, fact)
			}
		})
	}
}

// A stack unread past the read bound still leaves not judged a verdict that its outcomes decide in
// more than a place under the queue cap, as before the bound. Rows: "a layer based on main": #1 at
// rank 10, based on main, has its stack unread past the bound, and #2 at rank 30, the bottom layer
// of stack 9 on main, conflicts with it under cap 2; read in no stack, #1 holds #2, and read in
// stack 9, a layer of one stack with #2, it holds nothing, so #2 is Not judged on the stack of #1,
// not Held. "the lower layer waited for": under cap 1, stack 7 holds #1, #2 and #3 at ranks 40, 30
// and 20, and stack 8 holds #4 at rank 50 below #5 at rank 10, whose stack is unread past the
// bound; the conflict of #6 and #7 is unanswered, so the pass is incomplete. Read in no stack, #5
// lands nowhere, #1 takes the place by #3's rank and #3 waits for #2; read in stack 8, #5 lends #4
// rank 10, #4 takes the place and #3 waits for #1, so #3 is Not judged on the stack of #5, not
// waiting for #2.
func TestAStackUnreadPastTheReadBoundLeavesNotJudgedWhatItsOutcomesDecide(t *testing.T) {
	t.Parallel()
	ended := func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread, p.StackUnreadEnded = nil, []string{mergewindow.UnreadStack}, true
	}
	for _, row := range []struct {
		name     string
		subject  int
		fact     string
		s        mergewindow.Snapshot
		edges    []edge
		unasked  [2]string
		wantKind mergewindow.VerdictKind
	}{
		{"a layer based on main", 2, "the stack of #1",
			capped(2, nil, pull(1, issueAt("ACME", 10), ended), pull(2, issueAt("ACME", 30), layerOf(9, "main"))),
			conflictEdges("h2", "h1"), [2]string{}, mergewindow.NotJudged},
		{"the lower layer waited for", 3, "the stack of #5",
			capped(1, nil,
				pull(1, issueAt("ACME", 40), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(7, "b1")),
				pull(3, issueAt("ACME", 20), layerOf(7, "b2")),
				pull(4, issueAt("ACME", 50), layerOf(8, "main")), pull(5, issueAt("ACME", 10), layerOf(8, "b4"), ended),
				pull(6, issueAt("ACME", 60)), pull(7, issueAt("ACME", 70))),
			nil, [2]string{"h6", "h7"}, mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := make(mergewindow.Answers)
			e := capEvaluate(row.s, row.edges, answers)
			if row.unasked[0] != "" {
				dropped := 0
				for k := range answers {
					if k.Head == row.unasked[0] && k.Protected == row.unasked[1] || k.Head == row.unasked[1] && k.Protected == row.unasked[0] {
						delete(answers, k)
						dropped++
					}
				}
				if dropped == 0 {
					t.Fatalf("no question of %s and %s to leave unanswered", row.unasked[0], row.unasked[1])
				}
				e = mergewindow.Evaluate(row.s, answers)
			}
			h, v := verdictOf(t, e.Heads, row.subject)
			if v.Kind != row.wantKind || !slices.Contains(v.Unread, row.fact) {
				t.Errorf("#%d = kind %d on %q held by %+v (lower layer %d), title %q; want kind %d on %q",
					row.subject, v.Kind, v.Unread, v.Holders, v.LowerLayer, h.Title, row.wantKind, row.fact)
			}
		})
	}
}

// The replay tries no answer of the merge bot for a pull request that only the queue can land: its
// queue place alone decides the outcome, whatever the route by which the window would ask the bot.
// #2 at rank 5, based on main with no approval, has its stack and queue place unread, and the bot
// has not answered for it; #3's change conflicts with #2's and with that of #1, a ready layer of a
// stack on main at rank 40 whose review decision is unread. If the queue holds #2, #2 holds #3, so
// #3 is Not judged on the queue of #2, names #2, and the queue cap frees no place for it, and the
// replay tries no answer of the bot, which changes no outcome. Control: #2 is approved, so the bot
// may take it and land it above #3, and the replay tries the bot's answer too, so #3 lists that
// answer.
func TestTheReplayTriesNoBotAnswerWhereOnlyTheQueueCanLand(t *testing.T) {
	t.Parallel()
	const offer, queue = "whether the merge bot takes #2", "the queue of #2"
	for _, row := range []struct {
		name     string
		approved bool
	}{
		{"no approval", false},
		{"control: approved", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			two := pull(2, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadStack, mergewindow.UnreadQueue}
				if !row.approved {
					reviewRequired(p)
				}
			})
			s := window(two, pull(3, issueAt("ACME", 20)), pull(1, issueAt("ACME", 40), layerOf(7, "main"), unreadReview))
			edges := []edge{{"h3", "h2"}, {"h3", "h1"}}
			s.QueueCap = 3
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
			a := answer(s, edges...)
			e := mergewindow.Evaluate(s, a)
			_, v := verdictOf(t, e.Heads, 3)
			if tried := mergewindow.ReplayedFacts(s, a, 3); slices.Contains(tried, offer) != row.approved {
				t.Fatalf("the replay for #3 tries %q; want %q among them: %t", tried, offer, row.approved)
			}
			if row.approved {
				if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, offer) {
					t.Fatalf("#3 = kind %d on %q; want Not judged with %s among them", v.Kind, v.Unread, offer)
				}
				return
			}
			if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, queue) || slices.Contains(v.Unread, offer) {
				t.Fatalf("#3 = kind %d on %q; want Not judged on %s, without %s", v.Kind, v.Unread, queue, offer)
			}
			if v.Asked[queue] != 2 {
				t.Fatalf("#3 names %v; want #2 for %s", v.Asked, queue)
			}
			for _, c := range e.Admissions {
				if c.Number == 3 && c.Kind == mergewindow.Free {
					t.Fatalf("the queue cap frees a place for #3 (%q); want none while #3 is Not judged", c.Reason)
				}
			}
		})
	}
}

// Under a queue cap a draft whose state at its head is unread may take a place once that state
// reads ready, and the conflict answers of its own run decide whether it takes it, so the window
// asks them as it asks those of a subject. The queue holds #90 and has one free place of two; #8 at
// rank 5 was a draft when last read and its state at its head is unread; #3 at rank 20 is ready.
// Where #8's state reads ready and its change conflicts with nothing queued, #8 takes the free
// place and #3 waits for the cap, so #3 is Not judged on the state of #8. Control: #8's change
// conflicts with #90's, so #90 holds #8 in every outcome and #3 is Free.
func TestTheWindowAsksTheConflictsOfADraftThatMayTakeACapPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edges []edge
		want  mergewindow.VerdictKind
	}{
		{"its change conflicts with nothing queued", nil, mergewindow.NotJudged},
		{"control: its change conflicts with the queued #90's", []edge{{"h8", "h90"}}, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(2, inQueue(90),
				pull(90, issueAt("ACME", 1), queued),
				pull(8, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Draft, p.Unread = true, []string{mergewindow.UnreadState} }),
				pull(3, issueAt("ACME", 20)))
			if row.want == mergewindow.NotJudged && !asks(s, "h8", "h90") {
				t.Fatalf("the window does not ask whether #8's change conflicts with #90's (it asks %v)", mergewindow.Needed(s))
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, row.edges...)).Heads, 3)
			if v.Kind != row.want {
				t.Fatalf("#3 = kind %d on %q, title %q; want kind %d", v.Kind, v.Unread, h.Title, row.want)
			}
			const state = "the GitHub facts of #8 at its current head and base"
			if row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, state) {
				t.Fatalf("#3 is Not judged on %q; want %s among them", v.Unread, state)
			}
		})
	}
}

// The replay tries for a layer whose stack is unread each stack that a pull request it reads is
// read in, since a same-stack check tells such a stack from any other: a pull request at a head
// that a layer of a peer's stack is at does not ask about that peer (joinsStack). #1 at rank 50 is
// read in stack 7 on main; #2 at rank 40, the layer above it, has its stack unread; #5 at rank 30
// is at #2's head, based on main; #3 at rank 10 is read in stack 8 on main, and #5's change
// conflicts with #3's, under a queue cap with room. Where #2's stack reads as stack 8, #2 lands in
// no run, but #5 is at the head of a layer of #3's stack, so #3 does not hold it; in each other
// outcome #3 holds #5. So #5 is Not judged on the stack of #2. Control: #3 is in no stack, so it
// holds #5 in every outcome.
func TestTheReplayTriesALayerInTheStackOfAPeerOfItsHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stacked bool
		want    mergewindow.VerdictKind
	}{
		{"#3 read in a stack", true, mergewindow.NotJudged},
		{"control: #3 in no stack", false, mergewindow.Held},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			three := pull(3, issueAt("ACME", 10))
			if row.stacked {
				layerOf(8, "main")(&three)
			}
			s := window(
				pull(1, issueAt("ACME", 50), layerOf(7, "main")),
				pull(2, issueAt("ACME", 40), layerOf(7, "b1"), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }),
				three,
				pull(5, issueAt("ACME", 30), atHead("h2")),
			)
			s.QueueCap = 10
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{"h2", "h3"})).Heads, 5)
			if v.Kind != row.want {
				t.Fatalf("#5 = kind %d on %q, title %q; want kind %d", v.Kind, v.Unread, h.Title, row.want)
			}
			if row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, "the stack of #2") {
				t.Fatalf("#5 is Not judged on %q; want the stack of #2 among them", v.Unread)
			}
		})
	}
}

// A pull request that a read queue entry holds is held whatever the queue cap's places read, so the
// replay of its head tries no fact that decides only those places. The queue holds #90 at rank 1
// under a cap of two; #10 at rank 30 is ready; #11 to #15, at ranks 2 to 6, are ready but for their
// unread code owners, so each may take a place above #10. Where #10's change conflicts with #90's,
// #10 is Held by #90. Control: #10's change conflicts with nothing queued, so the places decide
// #10, and the facts of the five that may take them are more than the four the replay tries, so #10
// is Not judged.
func TestTheReplayKeepsAHoldOfAReadQueueEntryWhateverThePlacesRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edges []edge
		want  mergewindow.VerdictKind
	}{
		{"#90 holds #10", []edge{{"h10", "h90"}}, mergewindow.Held},
		{"control: #10's change conflicts with nothing queued", nil, mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := []mergewindow.PullRequest{pull(90, issueAt("ACME", 1), queued), pull(10, issueAt("ACME", 30))}
			for n := 11; n <= 15; n++ {
				prs = append(prs, pull(n, issueAt("ACME", n-9), capOwnersUnread.apply))
			}
			s := capped(2, inQueue(90), prs...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, row.edges...)).Heads, 10)
			if v.Kind != row.want {
				t.Fatalf("#10 = kind %d on %q, title %q; want kind %d", v.Kind, v.Unread, h.Title, row.want)
			}
			if row.want == mergewindow.Held && !slices.Equal(holders(v), []int{90}) {
				t.Fatalf("#10 is held by %v; want #90", holders(v))
			}
		})
	}
}

// A denial at the current head and base settles a possible holder even if other facts
// are unread. The same denial at an older head or base does not settle it.
func TestAHolderSettledNotReadyByAReadFactHoldsNothing(t *testing.T) {
	t.Parallel()
	conflict := func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = mergewindow.MergeableConflicting }
	missingRules := func(p *mergewindow.PullRequest) { p.GitHubReadiness.Rules = nil }
	oldHead := func(p *mergewindow.PullRequest) { p.GitHubReadiness.Head = "h0" }
	oldBase := func(p *mergewindow.PullRequest) { p.GitHubReadiness.Base = "old-base" }
	oldChecks := func(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks.Commit = "h0" }
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
	legacyFailure := func(p *mergewindow.PullRequest) { p.FailedChecks = []string{"ci-ok"} }
	const missingState = "the GitHub facts of #2 at its current head and base"
	const missingChecks = "the required checks of #2"
	own := map[string]string{missingState: "its GitHub facts at its current head and base", missingChecks: "its required checks",
		"GitHub's review decision for #2": "GitHub's review decision for it", "the effective rules for #2": "the effective rules for it",
		"the queue of #2": "its queue"}
	for _, row := range []struct {
		name     string
		change   []func(*mergewindow.PullRequest)
		fact     string
		inFlight bool
	}{
		{"conflict read, rollup unread", []func(*mergewindow.PullRequest){conflict, unreadChecks}, "", false},
		{"conflict read, rules unread", []func(*mergewindow.PullRequest){conflict, missingRules}, "", false},
		{"review required, rollup unread", []func(*mergewindow.PullRequest){reviewRequired, unreadChecks}, "", false},
		{"changes requested, rules unread", []func(*mergewindow.PullRequest){changesRequested, missingRules}, "", false},
		{"required check failed", []func(*mergewindow.PullRequest){failedChecks}, "", false},
		{"required check running", []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].State = "IN_PROGRESS"
		}}, "", false},
		{"required check has no run", []func(*mergewindow.PullRequest){func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts = nil
		}}, "", false},
		{"conflict observed only at an older head", []func(*mergewindow.PullRequest){conflict, oldHead}, missingState, false},
		{"conflict observed only at an older base", []func(*mergewindow.PullRequest){conflict, oldBase}, missingState, false},
		{"required check failed only at an older head", []func(*mergewindow.PullRequest){failedChecks, oldChecks}, missingChecks, false},
		{"required check unread despite a stored failure", []func(*mergewindow.PullRequest){unreadChecks, legacyFailure}, missingChecks, false},
		{"review unread despite a stored failure", []func(*mergewindow.PullRequest){unreadReview, legacyFailure}, "GitHub's review decision for #2", false},
		{"effective rules unread despite a stored failure", []func(*mergewindow.PullRequest){missingRules, legacyFailure}, "the effective rules for #2", false},
		{"queue place unread despite a read denial", []func(*mergewindow.PullRequest){conflict, queueUnread}, "the queue of #2", false},
		{"conflicting member already in flight", []func(*mergewindow.PullRequest){conflict, unreadChecks}, "", true},
		{"control: GitHub admits the higher-ranked pull", nil, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), row.change...))
			if row.inFlight {
				s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 2, Head: "h2"}},
					Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}}
			}
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			switch {
			case row.inFlight || row.change == nil:
				requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
			case row.fact != "":
				requireKind(t, verdicts, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; "+row.fact)
				requireKind(t, verdicts, 2, mergewindow.NotJudged, "Not judged: #2 waits for "+own[row.fact])
			default:
				requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
				if asks(s, headOf(1), headOf(2)) {
					t.Fatal("the window asks about a conflict with a pull request that cannot hold")
				}
			}
		})
	}
	t.Run("an observed failed check rules out an unread review as a rank holder", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), unreadReview, failedChecks))
		edges := conflictEdges(headOf(1), headOf(2))
		v := mergewindow.Evaluate(s, answer(s, edges...)).Heads
		requireKind(t, v, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, v, 2, mergewindow.NotJudged, "Not judged: #2 waits for GitHub's review decision for it")
		s.PullRequests[1].Unread = []string{mergewindow.UnreadQueue}
		v = mergewindow.Evaluate(s, answer(s, edges...)).Heads
		requireKind(t, v, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the queue of #2")
		_, hold := verdictOf(t, v, 1)
		if !slices.Equal(hold.Unread, []string{"the queue of #2"}) {
			t.Fatalf("#1 depends on %q; want only #2's unread queue place", hold.Unread)
		}
	})
}

// TestAKnownRefusalBesideAnUnreadAnswerHoldsNothing: #2 ranks above #1 and conflicts with it, and
// GitHub's conflict result or review decision for #2 is unread. Where #2's required check failed or
// has no run at its head, no answer makes #2 hold, so #1 is free. A check that still runs keeps #2
// a possible holder only under a running-holder limit. A #2 with nothing else against it may be
// ready, so #1 waits for it. Only the queue can still land a refused #2, so where its queue place is
// unread, #1 waits for that place alone. The merge bot is off, not asked about #2 yet, or waits for
// the same answer.
func TestAKnownRefusalBesideAnUnreadAnswerHoldsNothing(t *testing.T) {
	t.Parallel()
	type change = func(*mergewindow.PullRequest)
	// Every writer of GitHub's facts drops the test merge and its checks with an UNKNOWN answer.
	conflictUnread := func(p *mergewindow.PullRequest) {
		p.GitHubReadiness.Conflict = mergewindow.MergeableUnknown
		p.GitHubReadiness.MergeCommit, p.GitHubReadiness.MergeChecks = "", nil
	}
	noRun := func(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks.Contexts = nil }
	runs := func(p *mergewindow.PullRequest) {
		p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
		p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	}
	queuePlaceUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	const nothing, theAnswer, theQueue = "", "the unread answer", "the queue of #2"
	for _, unread := range []struct {
		name   string
		change []change
		fact   string
	}{
		{"conflict result", []change{conflictUnread}, "GitHub's conflict result for #2"},
		{"review decision", []change{unreadReview}, "GitHub's review decision for #2"},
		{"conflict result and review decision", []change{conflictUnread, unreadReview}, "GitHub's conflict result for #2"},
	} {
		for _, row := range []struct {
			name   string
			change []change
			limit  time.Duration
			cap    int
			waits  string
		}{
			{"required check failed", []change{failedChecks}, 0, 0, nothing},
			{"required check has no run", []change{noRun}, 0, 0, nothing},
			{"required check runs, no running-holder limit", []change{runs}, 0, 0, nothing},
			{"required check runs under a running-holder limit", []change{runs}, 90 * time.Minute, 0, theAnswer},
			{"required check failed, queue place unread", []change{failedChecks, queuePlaceUnread}, 0, 0, theQueue},
			{"required check failed, queue place unread under a queue cap", []change{failedChecks, queuePlaceUnread}, 0, 10, theQueue},
			{"control: nothing else against it", nil, 0, 0, theAnswer},
		} {
			for _, bot := range []string{"off", "not asked", "waits too"} {
				t.Run(unread.name+" unread, "+row.name+", bot "+bot, func(t *testing.T) {
					t.Parallel()
					s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), slices.Concat(row.change, unread.change)...))
					s.RunningHolderLimit, s.QueueCap = row.limit, row.cap
					if bot != "off" {
						s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
					}
					if bot == "waits too" {
						s.Bot.Takes[2] = mergewindow.BotTake{Unread: unread.fact}
					}
					_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
					if row.waits == nothing {
						if v.Kind != mergewindow.Free || asks(s, headOf(1), headOf(2)) {
							t.Fatalf("#1 = kind %v on %q, conflict asked %t; want it free, and no question about #2", v.Kind, v.Unread, asks(s, headOf(1), headOf(2)))
						}
						return
					}
					want := row.waits
					if want == theAnswer {
						want = unread.fact
					}
					if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, want) || want == theQueue && slices.Contains(v.Unread, unread.fact) {
						t.Fatalf("#1 = kind %v on %q, want Not judged on %s", v.Kind, v.Unread, want)
					}
				})
			}
		}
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
	// The evaluator posts a merge group's success with GitHub unread for 16 minutes and no
	// conflict worker at all, and the pull request that would need both gets the window's give-way.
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
		if g := runs[group]; g.Conclusion != "success" || g.Title != mergeGroupTitle || !strings.Contains(g.Summary, "filter=all") {
			t.Fatalf("the merge group's run = %+v, want success with the history notice", g)
		}
		requireUnreadPublication(t, x.h, x.p, "GitHub not read")
	})
}

// A line that names several commits held after one loss of CI messages gives its reason once, and none of the
// three texts is cut. A commit held for another reason keeps its own. Control: the reason stands at each commit.
func TestALineGivesALossOfCIMessagesOnce(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 12, 31, 8, 20, 0, 999, time.FixedZone("", 3600))
	for _, row := range []struct {
		name       string
		open, over bool
		want       string
	}{
		{"the loss ended", false, false, "CI messages were lost until 2026-12-31T07:20:00Z. Dispatch is reading this commit again from GitHub. No push is needed"},
		{"more can be lost", true, false, "CI messages are being lost. Dispatch reads this commit again when that has ended. No push is needed"},
		{"Dispatch stopped asking", false, true, "CI messages were lost until 2026-12-31T07:20:00Z, and GitHub gave no complete answer about this commit in 24 hours. " +
			"A new commit or a full backfill of CI ends this"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			because := func(cause string) func(*mergewindow.PullRequest) {
				return func(p *mergewindow.PullRequest) {
					unreadChecks(p)
					p.Unread, p.UnreadCauses = []string{mergewindow.UnreadChecks}, map[string]string{mergewindow.UnreadChecks: cause}
				}
			}
			lost := mergewindow.LostMessagesCause(until, row.open, row.over)
			s := window(pull(1, issueAt("ACME", 30), because(lost)), pull(2, issueAt("ACME", 20), because(lost)), pull(3, issueAt("ACME", 10), because("HTTP 502")))
			s.Unread, s.GiveWay = "GitHub not read since 2026-12-31T07:44:00Z", true
			head, _ := verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 1)
			want := "the required checks of #1 (" + row.want + "); the required checks of #2; the required checks of #3 (HTTP 502)."
			if !strings.Contains(head.Summary, want) {
				t.Errorf("the summary reads %q, want %q in it", head.Summary, want)
			}
		})
	}
}
