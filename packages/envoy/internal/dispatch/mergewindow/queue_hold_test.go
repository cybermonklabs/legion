package mergewindow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// TestWindowHoldsBehindAConflictingQueueEntry: R12 names two kinds of holder, a ready pull request
// of higher rank and a member of a group that the merge bot tests or merges. A pull request in
// GitHub's merge queue is ready, so it holds by its rank like any ready one, and its queue place
// makes it hold nobody of equal or higher rank. An unread queue place keeps a pull request it may
// hold by its rank not judged.
func TestWindowHoldsBehindAConflictingQueueEntry(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	t.Run("a lower-ranked queued entry holds nobody", func(t *testing.T) {
		for _, row := range []struct {
			name string
			p, q mergewindow.PullRequest
		}{
			{"an issue of another project below it", pull(1, issueAt("ACME", 20)), pull(2, issueAt("OTHER", 40), queued)},
			{"lower board rank", pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 36), queued)},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.p, row.q)
				verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
				requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
				requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
			})
		}
	})
	t.Run("an equal-ranked queued entry holds nobody", func(t *testing.T) {
		for _, row := range []struct {
			name string
			p, q mergewindow.PullRequest
		}{
			{"one issue", pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 35), queued)},
			{"no issue", pull(1, noIssue), pull(2, noIssue, queued)},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(row.p, row.q)
				verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
				requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
			})
		}
	})
	t.Run("a higher-ranked queued entry holds a conflicting ready pull request", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 36)), pull(2, issueAt("ACME", 35), queued))
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("link advice is omitted for a queued holder in a group the merge bot tests", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 20)), pull(2, noIssue, queued))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Free, freeTitle(1))
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}, InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}}
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
		requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
		held, _ := verdictOf(t, verdicts, 1)
		holder, _ := verdictOf(t, verdicts, 2)
		if !strings.Contains(held.Summary, "#2 (no public Dispatch issue; in a group the merge bot tests or merges)") || strings.Contains(held.Summary, "--external-link") {
			t.Errorf("the held check should name #2 without link guidance:\n%s", held.Summary)
		}
		if !strings.Contains(holder.Summary, "#2 (no public Dispatch issue; queued)") || strings.Contains(holder.Summary, "--external-link") {
			t.Errorf("the queued pull request's check should omit link guidance:\n%s", holder.Summary)
		}
	})
	t.Run("a non-conflicting pull request is not held by a queued entry", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), queued))
		verdicts := mergewindow.Evaluate(s, answer(s)).Heads
		requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("a higher-ranked entry ready only by its queue place holds until it leaves the queue", func(t *testing.T) {
		entry := pull(2, issueAt("ACME", 20), queued)
		s := window(pull(1, issueAt("ACME", 35)), entry)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)

		dequeued := entry
		dequeued.Queued = false
		s = window(pull(1, issueAt("ACME", 35)), dequeued)
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Free, freeTitle(1))

		s = window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20)))
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)

		edges := slices.Concat(conflicting, conflictEdges(headOf(1), headOf(3)))
		s = window(pull(1, issueAt("ACME", 35)), dequeued, pull(3, issueAt("ACME", 10)))
		requireKind(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1, mergewindow.Held, "Held by #3", 3)
	})
	t.Run("a queued entry whose rank is unread leaves a pull request it may outrank not judged", func(t *testing.T) {
		unreadRank := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}
		s := window(pull(1, issueAt("ACME", 20)), pull(2, unreadRank, queued))
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
		if head, v := verdictOf(t, verdicts, 1); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the Dispatch issue of #2") {
			t.Fatalf("#1 = kind %v on %q, title %q; want Not judged on the Dispatch issue of #2", v.Kind, v.Unread, head.Title)
		}
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
	t.Run("an entry whose queue place is unread gives no new success when conflicting", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			place  int
			change func(*mergewindow.PullRequest)
			kind   mergewindow.VerdictKind
			title  string
		}{
			{"queued true, unapproved", 10, func(p *mergewindow.PullRequest) {
				queued(p)
				p.Unread = []string{mergewindow.UnreadQueue}
			}, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the queue of #2"},
			{"queued false, unapproved", 10, func(p *mergewindow.PullRequest) {
				reviewRequired(p)
				p.Unread = []string{mergewindow.UnreadQueue}
			}, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the queue of #2"},
			{"queued true, unread trunk", 10, func(p *mergewindow.PullRequest) {
				queued(p)
				p.BaseRef, p.StackKnown = "feature", false
			}, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the stack of #2"},
			{"queued true, unapproved, of lower rank", 40, func(p *mergewindow.PullRequest) {
				queued(p)
				p.Unread = []string{mergewindow.UnreadQueue}
			}, mergewindow.Free, freeTitle(1)},
			{"queued false, approved and ready at lower rank", 40, func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadQueue}
			}, mergewindow.Free, freeTitle(1)},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", row.place), row.change))
				requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, row.kind, row.title)
				requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 1, mergewindow.Free, freeTitle(1))
			})
		}
	})
	t.Run("an entry whose queue read found it at another head", func(t *testing.T) {
		movedTo := func(head string) func(*mergewindow.PullRequest) {
			return func(p *mergewindow.PullRequest) {
				queued(p)
				p.QueueHead = head
				p.Unread = []string{mergewindow.UnreadQueue}
			}
		}
		t.Run("higher-ranked entry approved at its head with an older queue head", func(t *testing.T) {
			movedApproved := func(p *mergewindow.PullRequest) {
				p.Queued = true
				p.QueueHead = "q2"
				p.Unread = []string{mergewindow.UnreadQueue}
			}
			above := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20), movedApproved))
			if !asks(above, headOf(1), headOf(2)) || asks(above, headOf(1), "q2") {
				t.Fatalf("Needed = %+v; want a question against %s and none against q2", mergewindow.Needed(above), headOf(2))
			}
			requireKind(t, mergewindow.Evaluate(above, answer(above, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)
			requireKind(t, mergewindow.Evaluate(above, answer(above, conflictEdges(headOf(1), "q2")...)).Heads, 1, mergewindow.Free, freeTitle(1))
		})
		t.Run("an entry not in the queue whose queue place is unread with no queue head", func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				reviewRequired(p)
				p.QueueHead = ""
				p.Unread = []string{mergewindow.UnreadQueue}
			}))
			if needed, want := mergewindow.Needed(s), []conflicts.Question{{Head: headOf(1), Protected: headOf(2)}}; !slices.Equal(needed, want) {
				t.Fatalf("Needed = %+v; want %+v", needed, want)
			}
			requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 1, mergewindow.Free, freeTitle(1))
		})
		t.Run("a higher-ranked entry ready by approval whose queue head is its head", func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 35), failedChecks), pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
				p.Queued = true
				p.QueueHead = headOf(2)
				p.Unread = []string{mergewindow.UnreadQueue}
			}))
			verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
			requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
			if _, v := verdictOf(t, verdicts, 1); len(v.Unread) > 0 {
				t.Fatalf("#1 unread = %q; want none: a queue head at #2's head asks nothing beside its head", v.Unread)
			}
		})
		t.Run("a queue head at the subject's head", func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), movedTo(headOf(1))))
			if asks(s, headOf(1), headOf(1)) || !asks(s, headOf(1), headOf(2)) {
				t.Fatalf("Needed = %+v; want a question against %s and none against %s", mergewindow.Needed(s), headOf(2), headOf(1))
			}
			requireKind(t, mergewindow.Evaluate(s, answer(s)).Heads, 1, mergewindow.Free, freeTitle(1))
		})
		t.Run("no layer of a stack asks about the commit the queue holds an entry at", func(t *testing.T) {
			s := window(
				pull(2, issueAt("ACME", 10), movedTo("q2")),
				pull(3, issueAt("ACME", 20), layerOf(8, "main")),
				pull(4, issueAt("ACME", 20), layerOf(8, "b3")),
			)
			if slices.ContainsFunc(mergewindow.Needed(s), func(q conflicts.Question) bool { return q.Protected == "q2" }) {
				t.Fatalf("Needed = %+v; want no question against q2", mergewindow.Needed(s))
			}
			verdicts := mergewindow.Evaluate(s, answer(s, edge{headOf(3), "q2"})).Heads
			requireKind(t, verdicts, 3, mergewindow.Free, freeTitle(3))
			requireKind(t, verdicts, 4, mergewindow.Free, freeTitle(4))
		})
		t.Run("a higher-ranked unapproved entry on a read trunk that is not the default branch", func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				reviewRequired(p)
				p.BaseRef, p.StackKnown, p.Stack = "feature", true, nil
				p.QueueHead = "q2"
				p.Unread = []string{mergewindow.UnreadQueue}
			}))
			if !asks(s, headOf(1), headOf(2)) || asks(s, headOf(1), "q2") {
				t.Fatalf("Needed = %+v; want a question against %s by rank and none against q2", mergewindow.Needed(s), headOf(2))
			}
		})
	})
	t.Run("an unread queue place on a read trunk that is not the default branch", func(t *testing.T) {
		s := window(
			pull(1, issueAt("ACME", 20)),
			pull(2, issueAt("ACME", 40), func(p *mergewindow.PullRequest) {
				reviewRequired(p)
				p.BaseRef, p.StackKnown, p.Stack = "feature", true, nil
				p.Unread = []string{mergewindow.UnreadQueue}
			}),
		)
		if asks(s, headOf(1), headOf(2)) {
			t.Fatalf("Needed = %+v; want no question against a pull request on a read non-default trunk", mergewindow.Needed(s))
		}
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Free, freeTitle(1))
	})
	t.Run("an unanswered question about a queue-unread entry", func(t *testing.T) {
		queueUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
		s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 10), queueUnread))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the queue of #2")
		s = window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 40), queueUnread))
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.Free, freeTitle(1))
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
				reviewRequired(p)
				p.Unread = []string{mergewindow.UnreadQueue}
				p.Head, p.FactsHead, p.ChecksHead = "", "", ""
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				below := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 40), row.change))
				above := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20), row.change))
				for _, snap := range []mergewindow.Snapshot{below, above} {
					if needed := mergewindow.Needed(snap); slices.ContainsFunc(needed, func(q conflicts.Question) bool { return q.Protected == "" }) {
						t.Fatalf("Needed = %+v; want no question with an empty protected head", needed)
					}
				}
				requireKind(t, mergewindow.Evaluate(below, answer(below)).Heads, 1, mergewindow.Free, freeTitle(1))
				requireKind(t, mergewindow.Evaluate(above, answer(above)).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the state of #2")
			})
		}
	})
	t.Run("a higher-ranked queued entry whose state was read at an older head still holds by its queue place", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"stale facts head", func(p *mergewindow.PullRequest) {
				queued(p)
				p.GitHubReadiness.Head = "older"
			}},
			{"unread state", func(p *mergewindow.PullRequest) {
				queued(p)
				p.Unread = []string{mergewindow.UnreadState}
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				above := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 20), row.change))
				requireKind(t, mergewindow.Evaluate(above, answer(above, conflicting...)).Heads, 1, mergewindow.Held, "Held by #2", 2)
				requireKind(t, mergewindow.Evaluate(above, answer(above)).Heads, 1, mergewindow.Free, freeTitle(1))

				below := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 40), row.change))
				requireKind(t, mergewindow.Evaluate(below, answer(below, conflicting...)).Heads, 1, mergewindow.Free, freeTitle(1))
			})
		}
	})
	t.Run("a higher-ranked queued stack layer holds an unrelated stack through its lower layer and not its own stack", func(t *testing.T) {
		s := window(
			pull(1, issueAt("ACME", 10), layerOf(7, "main"), queued),
			pull(2, issueAt("ACME", 10), layerOf(7, "b1")),
			pull(3, issueAt("ACME", 20), layerOf(8, "main")),
			pull(4, issueAt("ACME", 20), layerOf(8, "b3")),
		)
		edges := slices.Concat([]edge{{headOf(3), headOf(1)}}, conflictEdges(headOf(2), headOf(1)))
		verdicts := mergewindow.Evaluate(s, answer(s, edges...)).Heads
		requireKind(t, verdicts, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, verdicts, 3, mergewindow.Held, "Held by #1", 1)
		requireKind(t, verdicts, 4, mergewindow.Held, "Held by #1", 1)
		_, v4 := verdictOf(t, verdicts, 4)
		if len(v4.Holders) != 1 || v4.Holders[0].Number != 1 || v4.Holders[0].Layer != 3 {
			t.Fatalf("#4 holders = %+v; want holder #1 via layer #3", v4.Holders)
		}
	})
	t.Run("a shared head is held when its top ready pull request conflicts with a higher-ranked queued entry", func(t *testing.T) {
		const shared = "shared"
		for _, row := range []struct {
			place int
			held  bool
		}{{10, true}, {40, false}} {
			s := window(
				pull(1, issueAt("ACME", 20), atHead(shared)),
				pull(2, issueAt("ACME", 30), atHead(shared)),
				pull(3, issueAt("ACME", row.place), queued),
			)
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(shared, headOf(3))...)).Heads
			for _, n := range []int{1, 2} {
				if row.held {
					requireHeadKind(t, verdicts, n, "failure", mergewindow.Held, "Held by #3", 3)
				} else {
					requireHeadKind(t, verdicts, n, "success", mergewindow.Free, "")
				}
			}
		}
	})
	t.Run("a queued pull request stays queued when another queued pull request conflicts with it", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 20), queued), pull(2, issueAt("ACME", 40), queued))
		verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
		requireKind(t, verdicts, 1, mergewindow.Queued, queuedTitle(1))
		requireKind(t, verdicts, 2, mergewindow.Queued, queuedTitle(2))
	})
}

// TestAConfirmedQueueEntryThatIsADraftHoldsNobody: R12 says a draft holds nobody. A pull request
// whose place in the merge queue was confirmed, and which then became a draft, holds nobody, while
// its queue place still shows. The control is the same entry before it became a draft: of higher
// rank, it holds by its rank, or waits to be read where its queue place is not read again, and in a
// group that the merge bot tests, it holds at any rank.
func TestAConfirmedQueueEntryThatIsADraftHoldsNobody(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name    string
		place   int
		more    []func(*mergewindow.PullRequest)
		bot     *mergewindow.BotFacts
		control mergewindow.VerdictKind
	}{
		{name: "a higher-ranked entry", place: 10, control: mergewindow.Held},
		{name: "an entry whose queue place is not read again", place: 10, more: []func(*mergewindow.PullRequest){queueUnread}, control: mergewindow.NotJudged},
		{name: "an entry in a group the merge bot tests", place: 40, control: mergewindow.Held, bot: &mergewindow.BotFacts{
			Takes: map[int]mergewindow.BotTake{1: {Take: true}}, InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			snapshot := func(isDraft bool) mergewindow.Snapshot {
				change := append([]func(*mergewindow.PullRequest){queued}, row.more...)
				if isDraft {
					change = append(change, draft)
				}
				s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", row.place), change...))
				s.Bot = row.bot
				return s
			}
			control := snapshot(false)
			if h, v := verdictOf(t, mergewindow.Evaluate(control, answer(control, conflicting...)).Heads, 1); v.Kind != row.control {
				t.Fatalf("control: #1 before #2 became a draft = kind %v, title %q; want kind %v", v.Kind, h.Title, row.control)
			}
			s := snapshot(true)
			requireKind(t, mergewindow.Evaluate(s, answer(s, conflicting...)).Heads, 1, mergewindow.Free, freeTitle(1))
			if row.place > 20 {
				return
			}
			_, v := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s, conflicting...), answerOf(s.BaseSHA, mergewindow.InformationQuestions(s), conflicting...)).Heads, 1)
			if !slices.ContainsFunc(v.Information, func(c mergewindow.InformationConflict) bool { return c.Number == 2 }) {
				t.Fatalf("#1's verdict gives the information conflicts %+v; want #2, the draft of higher rank it conflicts with", v.Information)
			}
		})
	}
}

// TestAGitHubQueueEntryHoldsOnlyByRank: R12 names two kinds of holder, a ready pull request of
// higher rank and a member of a group that the merge bot tests or merges. A place in GitHub's merge
// queue is neither, so a queued entry of lower or equal rank holds nobody, and the window asks
// nothing about the commit the queue holds an entry at. The controls are a queued entry of higher
// rank, which is ready and holds by its rank, and an entry of lower rank in a group that the merge
// bot tests, which holds at any rank.
func TestAGitHubQueueEntryHoldsOnlyByRank(t *testing.T) {
	t.Parallel()
	conflicting := conflictEdges(headOf(1), headOf(2))
	for _, row := range []struct {
		name  string
		place int
		bot   *mergewindow.BotFacts
		held  bool
	}{
		{name: "a lower-ranked entry", place: 40},
		{name: "an equal-ranked entry", place: 20},
		{name: "a higher-ranked entry", place: 10, held: true},
		{name: "a lower-ranked entry in a group the merge bot tests", place: 40, held: true, bot: &mergewindow.BotFacts{
			Takes: map[int]mergewindow.BotTake{1: {Take: true}}, InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", row.place), queued))
			s.Bot = row.bot
			verdicts := mergewindow.Evaluate(s, answer(s, conflicting...)).Heads
			if row.held {
				requireKind(t, verdicts, 1, mergewindow.Held, "Held by #2", 2)
				return
			}
			requireKind(t, verdicts, 1, mergewindow.Free, freeTitle(1))
		})
	}
	t.Run("an entry the queue holds at another commit", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 40), func(p *mergewindow.PullRequest) {
			queued(p)
			p.QueueHead = "q2"
			p.Unread = []string{mergewindow.UnreadQueue}
		}))
		if asks(s, headOf(1), "q2") {
			t.Fatalf("Needed = %+v; want no question against q2, the commit the queue holds #2 at", mergewindow.Needed(s))
		}
		requireKind(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), "q2")...)).Heads, 1, mergewindow.Free, freeTitle(1))
	})
}

// TestNoVerdictAsksAboutAKnownDraft: a draft holds nobody, so no verdict asks about a conflict with
// a draft of higher rank, also one whose queue place is not read again. The control is the same
// pull request when it is no draft: if the queue holds it, it is ready, and it holds by its rank.
func TestNoVerdictAsksAboutAKnownDraft(t *testing.T) {
	t.Parallel()
	for _, draft := range []bool{false, true} {
		s := window(pull(1, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
			queued(p)
			p.Draft = draft
			p.Unread = []string{mergewindow.UnreadQueue}
		}), pull(2, issueAt("ACME", 20)))
		if got := asks(s, headOf(2), headOf(1)); got == draft {
			t.Fatalf("draft %t: the window asks whether #2 adds a conflict to #1: %t; want %t\nNeeded = %+v", draft, got, !draft, mergewindow.Needed(s))
		}
	}
}
