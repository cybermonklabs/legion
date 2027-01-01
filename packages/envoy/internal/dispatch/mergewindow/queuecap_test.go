package mergewindow_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// capped is a window of acme/widgets whose rules require the window check, whose queue cap is
// limit and whose merge queue holds entries, front first.
func capped(limit int, entries []mergewindow.QueueEntry, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	s := window(prs...)
	s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
	s.QueueCap, s.Queue = limit, entries
	return s
}

// inQueue is a merge queue that holds pull requests numbers, front first, each at its head h<n>
// and at the position GitHub gives its place, with no merge group built for any of them.
func inQueue(numbers ...int) []mergewindow.QueueEntry {
	entries := make([]mergewindow.QueueEntry, len(numbers))
	for k, n := range numbers {
		entries[k] = mergewindow.QueueEntry{Number: n, Head: headOf(n), Position: k + 1}
	}
	return entries
}

// queuedPulls is pull requests numbers, each in the merge queue at place 37.
func queuedPulls(numbers ...int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, len(numbers))
	for k, n := range numbers {
		prs[k] = pull(n, issueAt("ACME", 37), queued)
	}
	return prs
}

// approvedAt dates every approval of a pull request at.
func approvedAt(at time.Time) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		for k := range p.Approvals {
			p.Approvals[k].At = at
		}
	}
}

// evaluate is Evaluate of s with every conflict question answered clean but those edges name.
func evaluate(s mergewindow.Snapshot, edges ...edge) mergewindow.Evaluation {
	return mergewindow.Evaluate(s, answer(s, edges...))
}

func botTakes(numbers ...int) *mergewindow.BotFacts {
	takes := make(map[int]mergewindow.BotTake, len(numbers))
	for _, n := range numbers {
		takes[n] = mergewindow.BotTake{Take: true}
	}
	return &mergewindow.BotFacts{Takes: takes}
}

func admittedFree(e mergewindow.Evaluation, n int) bool {
	return slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
		return a.Number == n && a.Kind == mergewindow.Free
	})
}

func requireBesideQueued(t *testing.T, e mergewindow.Evaluation, q, n int, want mergewindow.VerdictKind, unread string, holding ...int) {
	t.Helper()
	h, v := verdictOf(t, e.Heads, n)
	if h.Conclusion != "success" || h.Title != queuedTitle(q) {
		t.Fatalf("the shared check is %s %q; want the queued success", h.Conclusion, h.Title)
	}
	if v.Kind != want || unread != "" && !slices.Contains(v.Unread, unread) || want == mergewindow.Held && !slices.Equal(holders(v), holding) {
		t.Fatalf("#%d = kind %d on %q held by %v; want kind %d on %q held by %v", n, v.Kind, v.Unread, holders(v), want, unread, holding)
	}
	if free := admittedFree(e, n); free != (want == mergewindow.Free) {
		t.Fatalf("#%d admitted as free: %t, want %t; admissions %+v", n, free, want == mergewindow.Free, e.Admissions)
	}
}

// requireLine fails the test unless #n's line holds every phrase of says.
func requireLine(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, says ...string) {
	t.Helper()
	_, v := verdictOf(t, verdicts, n)
	for _, said := range says {
		if !strings.Contains(v.Line, said) {
			t.Fatalf("#%d's line %q does not say %q", n, v.Line, said)
		}
	}
}

// capTitle is the title of a head whose first waiting pull request is #n under a cap of limit: it
// names nothing that moves as the queue does.
func capTitle(n, limit int) string {
	return fmt.Sprintf("Waiting for the queue cap: #%d waits for a place in a queue capped at %d", n, limit)
}

// capWaitWords is what a line of a pull request that waits for the queue cap says it waits on:
// the queue's length and cap, the places taken first and the pull requests that hold them, the
// places given to heads above it in this pass, the places its head needs, and how many pull
// requests wait above it, each count of 1 in the singular.
func capWaitWords(length, limit int, taken []int, given, needed, above int) string {
	entries := fmt.Sprintf("%d entries", length)
	if length == 1 {
		entries = "1 entry"
	}
	places := func(n int) string {
		if n == 1 {
			return "1 place"
		}
		return fmt.Sprintf("%d places", n)
	}
	takenBy := ""
	if len(taken) > 0 {
		numbers := make([]string, len(taken))
		for k, number := range taken {
			numbers[k] = fmt.Sprintf("#%d", number)
		}
		takenBy = " (by " + strings.Join(numbers, ", ") + ")"
	}
	waiting := fmt.Sprintf("%d pull requests wait", above)
	switch above {
	case 0:
		waiting = "no pull request waits"
	case 1:
		waiting = "1 pull request waits"
	}
	return fmt.Sprintf("the queue holds %s and its cap is %d, with %s taken first%s and %s given to heads above it in this pass. Its head needs %s, and %s above it",
		entries, limit, places(len(taken)), takenBy, places(given), places(needed), waiting)
}

// requireWait fails the test unless #n waits for the queue cap at a head it is the first of:
// its title names the wait, #n and the cap; its line names the queue's length, the cap, the
// places taken first with the pull requests that hold them, the places given to heads above it
// in this pass, the places its head needs and how many pull requests wait above it; its figures
// obey the sum rule, the queue's length and the places taken first, given and needed summing to
// more than the cap unless a pull request waits above it; its head needs a place for each of its
// pull requests that wait; and its verdict carries no layer below it.
func requireWait(t *testing.T, verdicts []mergewindow.HeadVerdict, n, length, limit, above int) {
	t.Helper()
	requireHeadKind(t, verdicts, n, "failure", mergewindow.WaitsForCap, capTitle(n, limit))
	head, v := verdictOf(t, verdicts, n)
	w := v.Wait
	if w.Length != length || w.Cap != limit || w.Above != above || v.LowerLayer != 0 {
		t.Fatalf("#%d waits on %+v for layer #%d, want the queue's %d entries at a cap of %d with %d above it, and no layer", n, w, v.LowerLayer, length, limit, above)
	}
	if w.Length+len(w.Taken)+w.Given+w.Needed <= w.Cap && w.Above == 0 {
		t.Fatalf("#%d's wait %+v leaves room for its head and has no wait above it", n, w)
	}
	needed := 0
	for _, p := range head.PullRequests {
		if p.Kind == mergewindow.WaitsForCap {
			needed++
		}
	}
	if w.Needed != needed {
		t.Fatalf("#%d's head needs %d places, want %d for its waiting pull requests", n, w.Needed, needed)
	}
	requireLine(t, verdicts, n, "waits for the queue cap: "+capWaitWords(length, limit, w.Taken, w.Given, w.Needed, above))
}

// requireWaitPlaces checks the taken, given and needed places independently of the other
// figures and of the text checked by requireWait.
func requireWaitPlaces(t *testing.T, verdicts []mergewindow.HeadVerdict, n int, taken []int, given, needed int) {
	t.Helper()
	_, v := verdictOf(t, verdicts, n)
	if !slices.Equal(v.Wait.Taken, taken) {
		t.Fatalf("#%d's places taken first = %v, want %v", n, v.Wait.Taken, taken)
	}
	if v.Wait.Given != given {
		t.Fatalf("#%d's places given above = %d, want %d", n, v.Wait.Given, given)
	}
	if v.Wait.Needed != needed {
		t.Fatalf("#%d's places needed = %d, want %d", n, v.Wait.Needed, needed)
	}
}

// With a cap of 3 and two entries in the queue, one place is free: of three ready pull requests
// every other rule frees, the highest-ranked gets a success, and the other two wait. Each wait
// names the queue's length, the cap, the place given to #11, the places its head needs and the
// waits above it, with no place taken first. The two in the queue keep their success.
func TestQueueCapFreesTheHighestRankedReadyPullRequestForEachFreePlace(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(10, issueAt("ACME", 35)), pull(11, issueAt("ACME", 25)), pull(12, issueAt("ACME", 45)))
	v := evaluate(capped(3, inQueue(1, 2), prs...)).Heads
	requireKind(t, v, 11, mergewindow.Free, freeTitle(11))
	requireWait(t, v, 10, 2, 3, 0)
	requireWait(t, v, 12, 2, 3, 1)
	requireWaitPlaces(t, v, 10, nil, 1, 1)
	requireWaitPlaces(t, v, 12, nil, 1, 1)
	requireKind(t, v, 1, mergewindow.Queued, queuedTitle(1))
	requireKind(t, v, 2, mergewindow.Queued, queuedTitle(2))
}

func TestQueuedSharedHeadDoesNotAdmitItsUnjudgedSibling(t *testing.T) {
	t.Parallel()
	const shared = "h1"
	for _, read := range []bool{false, true} {
		q := pull(1, issueAt("ACME", 40), queued)
		sibling := pull(2, issueAt("ACME", 20), atHead(shared))
		sibling.Mergeable = mergewindow.MergeableYes
		peer := pull(3, issueAt("ACME", 10))
		take := mergewindow.BotTake{Unread: mergewindow.PendingMergeability(3)}
		want := mergewindow.NotJudged
		if read {
			peer.Mergeable = mergewindow.MergeableYes
			take, want = mergewindow.BotTake{Take: true}, mergewindow.Held
		}
		s := window(q, sibling, peer)
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{2: {Take: true}, 3: take}}
		e := evaluate(s, edge{shared, peer.Head})
		h, v := verdictOf(t, e.Heads, sibling.Number)
		if v.Kind != want || h.Conclusion != "success" || h.Title != queuedTitle(q.Number) {
			t.Fatalf("read=%t: sibling=%+v, shared check=%q %q; want %v and queued success", read, v, h.Conclusion, h.Title, want)
		}
		if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
			return a.Number == sibling.Number && a.Kind == mergewindow.Free
		}) {
			t.Errorf("read=%t: the queued check admitted sibling #%d despite its %v judgement: %+v", read, sibling.Number, want, e.Admissions)
		}
	}
}

// A pull request at a head that the merge queue holds, but not in the queue itself, keeps a verdict
// of its own, and the merge bot reads that verdict in its admission, so the replay of unread facts
// judges it as it judges any other. Queued #1 at rank 90 shares its head with ready #2 at rank 30,
// and the head's change conflicts only with that of ready #3 at rank 50, the lower layer of stack 7.
// Ready #4 at rank 10 is the layer above #3, and its stack is unread. Where #4 reads as a layer of
// stack 7, #3 takes its rank 10 and holds #2; where it reads in no stack, #3 holds nothing. So #2 is
// Not judged on the stack of #4, and no list offers it to the merge bot as free, while the shared
// check stays a success for queued #1. Controls: #4's stack read each way.
//
// Fails where the replay passes over the head because the queue holds it: #2 is Free and admitted
// as Free, and the merge bot may stage it in a group of its own.
func TestTheReplayJudgesAPullRequestAtAQueuedHeadThatIsNotInTheQueue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stack  func(*mergewindow.PullRequest)
		want   mergewindow.VerdictKind
		unread string
	}{
		{"the stack of #4 unread", func(p *mergewindow.PullRequest) {
			p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
		}, mergewindow.NotJudged, "the stack of #4"},
		{"#4 read as a layer of stack 7", func(*mergewindow.PullRequest) {}, mergewindow.Held, ""},
		{"#4 read in no stack", func(p *mergewindow.PullRequest) { p.Stack = nil }, mergewindow.Free, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued)
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			lower := pull(3, issueAt("ACME", 50), layerOf(7, "main"))
			upper := pull(4, issueAt("ACME", 10), layerOf(7, lower.HeadRef), row.stack)
			s := capped(4, inQueue(1), q, sibling, lower, upper)
			s.Bot = botTakes(2, 3, 4)
			e := evaluate(s, conflictEdges(q.Head, lower.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, lower.Number)
		})
	}
}

func TestTheReplayAtAQueuedHeadRunsWithUnreadQueueLength(t *testing.T) {
	t.Parallel()
	q := pull(1, issueAt("ACME", 90), queued)
	sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
	lower := pull(3, issueAt("ACME", 50), layerOf(7, "main"))
	upper := pull(4, issueAt("ACME", 10), layerOf(7, lower.HeadRef), func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
	})
	other := pull(5, issueAt("ACME", 40))
	s := capped(4, inQueue(1), q, sibling, lower, upper, other)
	s.QueueUnread = "the merge queue of acme/widgets"
	s.Bot = botTakes(2, 3, 4, 5)
	e := evaluate(s, conflictEdges(q.Head, lower.Head)...)
	requireBesideQueued(t, e, q.Number, sibling.Number, mergewindow.NotJudged, "the stack of #4")
	if _, v := verdictOf(t, e.Heads, other.Number); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, s.QueueUnread) {
		t.Fatalf("#5 = kind %d on %q; want Not judged on the queue length", v.Kind, v.Unread)
	}
}

func TestAQueueMoveDoesNotReplaceAReplayedSiblingAdmission(t *testing.T) {
	t.Parallel()
	q := pull(1, issueAt("ACME", 90), queued)
	sibling := pull(2, issueAt("ACME", 30), atHead(q.Head), func(p *mergewindow.PullRequest) {
		p.Unread = []string{mergewindow.UnreadQueue}
	})
	lower := pull(3, issueAt("ACME", 50), layerOf(7, "main"))
	upper := pull(4, issueAt("ACME", 10), layerOf(7, lower.HeadRef), func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
	})
	s := capped(4, inQueue(1), q, sibling, lower, upper)
	s.Bot = botTakes(3, 4)
	s.Bot.Takes[2] = mergewindow.BotTake{Unread: "the queue of #2"}
	e := evaluate(s, conflictEdges(q.Head, lower.Head)...)
	requireBesideQueued(t, e, q.Number, sibling.Number, mergewindow.NotJudged, "the stack of #4")
}

// A place under the queue cap decides nothing for a pull request at a head that the merge queue
// holds, since the queue gives that head its place: under a cap of 1, queued #1 shares its head with
// ready #2 at rank 60, and five pull requests ranked above #2, each at a head of its own and in
// conflict with nothing, have their reviews unread, which decides only who takes a place under the
// cap. #2 stays Free and admitted as free, also where #1's stack is unread: #1 targets main, so it
// lands on main in every stack reading and the queue keeps its head's place. And the replay leaves
// alone a pull request at such a head whose verdict does not pass
// (TestAMemberWithAnotherUnreadFactIsLeftOutToo).
//
// Fails where the replay of #2 tries those five facts, more than it tries, so #2 is Not judged.
func TestTheReplayOfAPullRequestAtAQueuedHeadTriesNoPlaceUnderTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread bool
	}{
		{"the stack of #1 read", false},
		{"the stack of #1 unread", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued, func(p *mergewindow.PullRequest) {
				if row.unread {
					p.Unread = []string{mergewindow.UnreadStack}
				}
			})
			sibling := pull(2, issueAt("ACME", 60), atHead(q.Head))
			prs := []mergewindow.PullRequest{q, sibling}
			for n := 3; n <= 7; n++ {
				prs = append(prs, pull(n, issueAt("ACME", 10*(n-2)), capReviewsUnread.apply))
			}
			s := capped(1, inQueue(1), prs...)
			s.Bot = botTakes(2, 3, 4, 5, 6, 7)
			e := evaluate(s)
			h, v := verdictOf(t, e.Heads, sibling.Number)
			if h.Conclusion != "success" || v.Kind != mergewindow.Free {
				t.Fatalf("#2 = kind %d on %q with the shared check %s %q; want Free and the queued success", v.Kind, v.Unread, h.Conclusion, h.Title)
			}
			if !admittedFree(e, sibling.Number) {
				t.Fatalf("#2 has no free admission: %+v", e.Admissions)
			}
		})
	}
}

// The replay of a pull request at a queued head tries the facts of every other pull request there
// that is not queued, since such a fact can make that one the ready top of the head, whose hold the
// head's other verdicts take. Under a cap of 8, queued #1 at rank 90 shares its head with ready #2 at
// rank 30 and with #3 at rank 20, the upper layer of stack 7 above ready #4 at rank 60, and #3's
// reviews are unread; ready #5 at rank 10 conflicts with #4. #3 is Held by #5. Where #3's reviews
// read ready, #3 is the head's ready top and #2 is Held by #5 too; where they do not, #2 is Free. So
// #2 is Not judged on #3's reviews and has no free admission, and #3 stays Held.
//
// Fails where the replay of #2 leaves out the facts of #3: #2 is Free and admitted as free.
func TestTheReplayOfAPullRequestAtAQueuedHeadTriesTheFactsOfItsHeadMates(t *testing.T) {
	t.Parallel()
	q := pull(1, issueAt("ACME", 90), queued)
	sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
	lower := pull(4, issueAt("ACME", 60), layerOf(7, "main"))
	upper := pull(3, issueAt("ACME", 20), atHead(q.Head), layerOf(7, lower.HeadRef), capReviewsUnread.apply)
	peer := pull(5, issueAt("ACME", 10))
	s := capped(8, inQueue(1), q, sibling, upper, lower, peer)
	s.Bot = botTakes(2, 3, 4, 5)
	e := evaluate(s, conflictEdges(peer.Head, lower.Head)...)
	requireBesideQueued(t, e, q.Number, sibling.Number, mergewindow.NotJudged, "")
	if _, mate := verdictOf(t, e.Heads, upper.Number); mate.Kind != mergewindow.Held {
		t.Fatalf("#3 = kind %d on %q; want Held", mate.Kind, mate.Unread)
	}
}

// The replay of a pull request at a queued head tries the facts of the queued pull request too, since
// they decide which pull requests are the head's ready tops. Queued #1, whose rank is unread, shares
// its head with ready #2 at rank 30, and ready #3 at rank 10, at a head of its own, conflicts with
// that head. Where #1 reads above #2, #1 is a top of the head and #2 takes its queued verdict, Free;
// where #1 reads below #2, #2 is the head's only ready top and #3 holds it. So #2 is Not judged on
// the rank of #1 and has no free admission. Controls: #1's rank read each way.
//
// Fails where the replay of #2 leaves out the facts of queued #1: #2 is Free and admitted as free.
func TestTheReplayOfAPullRequestAtAQueuedHeadTriesTheQueuedOnesFacts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rank   mergewindow.DeliveryRank
		want   mergewindow.VerdictKind
		unread string
	}{
		{"the rank of #1 unread", mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, mergewindow.NotJudged, "the Dispatch issue of #1"},
		{"#1 read at rank 95", issueAt("ACME", 95), mergewindow.Held, ""},
		{"#1 read at rank 5", issueAt("ACME", 5), mergewindow.Free, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, row.rank, queued)
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			peer := pull(3, issueAt("ACME", 10))
			s := capped(8, inQueue(1), q, sibling, peer)
			s.Bot = botTakes(2, 3)
			e := evaluate(s, conflictEdges(q.Head, peer.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, peer.Number)
		})
	}
}

// The replay of a pull request at a queued head tries the rank that a queued upper layer lends the
// queued pull request, since that rank decides whether the queued one is a ready top of the head.
// Under a cap of 8, queued #1 at rank 90 is the lower layer of stack 7 and shares its head with
// ready #2 at rank 30; queued #4, whose rank is unread, is the layer above #1; and ready #3 at rank
// 10, at a head of its own, conflicts with that head. Where #4 reads at rank 5, #1 takes it and is a
// top of the head, so #2 takes its queued verdict, Free; where #4 reads at rank 95, #2 is the head's
// only ready top and #3 holds it. So #2 is Not judged and has no free admission. Controls: #4's rank
// read each way.
//
// Fails where the replay leaves out the ranks that queued layers lend: #2 is Free and admitted as
// free.
func TestTheReplayOfAPullRequestAtAQueuedHeadTriesTheRankThatAQueuedUpperLayerLends(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		want mergewindow.VerdictKind
	}{
		{"the rank of #4 unread", mergewindow.DeliveryRank{Unread: "the Dispatch issue of #4"}, mergewindow.NotJudged},
		{"#4 read at rank 95", issueAt("ACME", 95), mergewindow.Held},
		{"#4 read at rank 5", issueAt("ACME", 5), mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued, layerOf(7, "main"))
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			peer := pull(3, issueAt("ACME", 10))
			upper := pull(4, row.rank, queued, layerOf(7, q.HeadRef))
			s := capped(8, inQueue(1, 4), q, sibling, peer, upper)
			s.Bot = botTakes(2, 3)
			e := evaluate(s, conflictEdges(q.Head, peer.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, "", peer.Number)
		})
	}
}

// The replay tries the stack of a layer between a lender and the layer it lends to, since that
// stack decides whether the rank reaches it. Under a cap of 8, queued #1 at rank 90 shares its head
// with ready #2 at rank 30, and the head's change conflicts only with that of ready #3 at rank 10.
// #5 at rank 5, queued or ready and taken by the merge bot, is a layer of stack 7 above draft #4,
// which is above #1. Where #4 reads in stack 7, #5 lends rank 5 to #1, the head's only ready top,
// so #2 is Free; where #4 reads in another stack, #2 is a ready top of the head and #3 holds it. So
// while the stack of #4 is unread, #2 is Not judged on it and has no free admission.
func TestALenderDependsOnTheStackOfAnIntermediateLayer(t *testing.T) {
	t.Parallel()
	for _, lender := range []string{"queued", "taken by the merge bot"} {
		for _, row := range []struct {
			name   string
			stack  int
			want   mergewindow.VerdictKind
			unread string
		}{
			{"the stack of #4 unread", 0, mergewindow.NotJudged, "the stack of #4"},
			{"#4 in the lender's stack", 7, mergewindow.Free, ""},
			{"#4 in a different stack", 8, mergewindow.Held, ""},
		} {
			t.Run(lender+", "+row.name, func(t *testing.T) {
				t.Parallel()
				q := pull(1, issueAt("ACME", 90), queued, layerOf(7, "main"))
				sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
				peer := pull(3, issueAt("ACME", 10))
				middle := pull(4, issueAt("ACME", 60), layerOf(row.stack, q.HeadRef), func(p *mergewindow.PullRequest) {
					p.Draft = true
					if row.stack == 0 {
						p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
					}
				})
				top := pull(5, issueAt("ACME", 5), layerOf(7, middle.HeadRef))
				s := capped(8, inQueue(1), q, sibling, peer, middle, top)
				s.Bot = botTakes(2, 3, 5)
				if lender == "queued" {
					top = pull(5, issueAt("ACME", 5), queued, layerOf(7, middle.HeadRef))
					s = capped(8, inQueue(1, 5), q, sibling, peer, middle, top)
					s.Bot = botTakes(2, 3)
				}
				e := evaluate(s, conflictEdges(q.Head, peer.Head)...)
				requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, peer.Number)
			})
		}
	}
}

// The replay of a pull request at a queued head tries the stack of a queued layer above the pull
// request that may hold it, since that layer lends its rank to the holder. Under a cap of 8, queued
// #1 at rank 90 shares its head with ready #2 at rank 30, and the head's change conflicts only with
// that of ready #3 at rank 50, the lower layer of stack 7. Queued #4 at rank 10 is the layer above
// #3, and its stack is unread. Where #4 reads as a layer of stack 7, #3 takes its rank 10 and holds
// #2; where it reads in no stack, #3 holds nothing. So #2 is Not judged on the stack of #4 and has no
// free admission. Controls: #4's stack read each way.
//
// Fails where the replay leaves out the facts of a queued layer that lends its rank to a holder: #2
// is Free and admitted as free.
func TestTheReplayOfAPullRequestAtAQueuedHeadTriesTheStackOfAQueuedLayerAboveItsHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stack  func(*mergewindow.PullRequest)
		want   mergewindow.VerdictKind
		unread string
	}{
		{"the stack of #4 unread", func(p *mergewindow.PullRequest) {
			p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
		}, mergewindow.NotJudged, "the stack of #4"},
		{"#4 read as a layer of stack 7", func(*mergewindow.PullRequest) {}, mergewindow.Held, ""},
		{"#4 read in no stack", func(p *mergewindow.PullRequest) { p.Stack = nil }, mergewindow.Free, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued)
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			lower := pull(3, issueAt("ACME", 50), layerOf(7, "main"))
			upper := pull(4, issueAt("ACME", 10), queued, layerOf(7, lower.HeadRef), row.stack)
			s := capped(8, inQueue(1, 4), q, sibling, lower, upper)
			s.Bot = botTakes(2, 3)
			e := evaluate(s, conflictEdges(q.Head, lower.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, lower.Number)
		})
	}
}

// The replay tries the rank that a queued upper layer lends at a head that the queue does not hold
// too. Under a cap of 8, ready #1 at rank 90, the lower layer of stack 7, shares its head with ready
// #2 at rank 30, the upper layer of stack 8 above queued #5 at rank 90. Queued #4, whose rank is
// unread, is the layer above #1, and the landing of #5 conflicts only with ready #3 at rank 10. Where
// #4 reads at rank 5, #1 takes it and is a top of the head, so both are Free; where #4 reads at rank
// 95, #2 is the head's only ready top and #3 holds both. So both are Not judged and neither has a
// free admission. Controls: #4's rank read each way.
//
// Fails where the replay leaves out the facts of a queued layer: both are Free and admitted as free.
func TestTheReplayTriesTheRankThatAQueuedUpperLayerLendsAtAHeadTheQueueDoesNotHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		want mergewindow.VerdictKind
	}{
		{"the rank of #4 unread", mergewindow.DeliveryRank{Unread: "the Dispatch issue of #4"}, mergewindow.NotJudged},
		{"#4 read at rank 95", issueAt("ACME", 95), mergewindow.Held},
		{"#4 read at rank 5", issueAt("ACME", 5), mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bottom := pull(1, issueAt("ACME", 90), layerOf(7, "main"))
			queuedLower := pull(5, issueAt("ACME", 90), queued, layerOf(8, "main"))
			top := pull(2, issueAt("ACME", 30), atHead(bottom.Head), layerOf(8, queuedLower.HeadRef))
			peer := pull(3, issueAt("ACME", 10))
			upper := pull(4, row.rank, queued, layerOf(7, bottom.HeadRef))
			s := capped(8, inQueue(4, 5), bottom, top, peer, upper, queuedLower)
			s.Bot = botTakes(1, 2, 3)
			e := evaluate(s, edge{queuedLower.Head, peer.Head})
			for _, n := range []int{bottom.Number, top.Number} {
				_, v := verdictOf(t, e.Heads, n)
				if v.Kind != row.want || row.want == mergewindow.Held && !slices.Contains(holders(v), 3) ||
					row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, "the Dispatch issue of #4") {
					t.Fatalf("#%d = kind %d on %q held by %v; want kind %d", n, v.Kind, v.Unread, holders(v), row.want)
				}
				if free := admittedFree(e, n); free != (row.want == mergewindow.Free) {
					t.Fatalf("#%d admitted as free: %t, want %t; admissions %+v", n, free, row.want == mergewindow.Free, e.Admissions)
				}
			}
		})
	}
}

// The queue, or a merge group in flight, holds what a pull request conflicts with whatever rank the
// queued layers above it lend it, so the replay does not try those ranks for such a peer. Under a cap
// of 8, ready #1 at rank 30 shares its head with ready #5 at rank 40; #2 at rank 20 is the lower layer
// of stack 9, queued or in a merge group in flight, and queued #3 and #4, whose ranks are unread, are
// the layers above it; and the shared head conflicts only with #2. #2 holds #1 and #5 in every
// outcome.
//
// Fails where the replay tries the ranks that #3 and #4 lend #2: they are more than it tries, so #1
// and #5 are Not judged.
func TestAQueuedHolderHoldsWhateverRankTheQueuedLayersAboveItLend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{{"#2 in the queue", true}, {"#2 in a merge group in flight", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first := pull(1, issueAt("ACME", 30))
			mate := pull(5, issueAt("ACME", 40), atHead(first.Head))
			holder := pull(2, issueAt("ACME", 20), layerOf(9, "main"))
			middle := pull(3, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3"}, queued, layerOf(9, holder.HeadRef))
			top := pull(4, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #4"}, queued, layerOf(9, middle.HeadRef))
			bot := botTakes(1, 5)
			entries := inQueue(3, 4)
			if row.queued {
				queued(&holder)
				entries = inQueue(2, 3, 4)
			} else {
				bot.Takes[2] = mergewindow.BotTake{Take: true}
				bot.InFlight = []mergewindow.HeadRef{{Number: holder.Number, Head: holder.Head}}
			}
			s := capped(8, entries, first, holder, middle, top, mate)
			s.Bot = bot
			e := evaluate(s, conflictEdges(first.Head, holder.Head)...)
			for _, n := range []int{first.Number, mate.Number} {
				if _, v := verdictOf(t, e.Heads, n); v.Kind != mergewindow.Held || !slices.Contains(holders(v), holder.Number) {
					t.Fatalf("#%d = kind %d on %q held by %v; want Held by #2", n, v.Kind, v.Unread, holders(v))
				}
			}
		})
	}
}

// A pull request at the head of one on its way into the queue competes for a place under the queue
// cap by rank where the one on its way in takes no place for it, so the replay tries the ranks that
// the queued layers above it lend it. Under a cap of 4 with #4 and #5 in the queue, ready #2 at rank
// 50 is the lower layer of stack 7, and queued #4, whose rank the row gives, is the layer above it.
// Ready #1 at rank 90 shares #2's head, its queue place is unread, and it is the upper layer of stack
// 8 above queued #5 at rank 90; its change conflicts with the base where it lands on #5. Ready #3 at
// rank 30 is at a head of its own. One place is left for #2 or #3: where #4 lends #2 rank 5, #2 takes
// it and #3 waits, and where #4 is at rank 95, #3 takes it.
//
// Fails where the replay leaves out the rank that #4 lends #2 because the cap counts #1 at #2's head:
// #3 is then Free while #4's rank is unread.
func TestAPullRequestBesideOneOnItsWayInCompetesByTheRankThatQueuedLayersAboveItLend(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		rank   mergewindow.DeliveryRank
		want   func(mergewindow.VerdictKind) bool
		says   string
		unread string
	}{
		{"the rank of #4 unread", mergewindow.DeliveryRank{Unread: "the Dispatch issue of #4"},
			func(k mergewindow.VerdictKind) bool { return k == mergewindow.NotJudged }, "Not judged on the Dispatch issue of #4", "the Dispatch issue of #4"},
		{"control: #4 at rank 5", issueAt("ACME", 5), func(k mergewindow.VerdictKind) bool { return k != mergewindow.Free }, "not Free", ""},
		{"control: #4 at rank 95", issueAt("ACME", 95), func(k mergewindow.VerdictKind) bool { return k == mergewindow.Free }, "Free", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bottom := pull(2, issueAt("ACME", 50), layerOf(7, "main"))
			lender := pull(4, c.rank, queued, layerOf(7, bottom.HeadRef))
			trunk := pull(5, issueAt("ACME", 90), queued, layerOf(8, "main"))
			moving := pull(1, issueAt("ACME", 90), atHead(bottom.Head), layerOf(8, trunk.HeadRef), func(p *mergewindow.PullRequest) {
				p.Unread = append(p.Unread, mergewindow.UnreadQueue)
			})
			other := pull(3, issueAt("ACME", 30))
			s := capped(4, inQueue(4, 5), moving, bottom, other, lender, trunk)
			a := answer(s)
			based := false
			for key, given := range a {
				if key.Below == trunk.Head && key.Head == bottom.Head {
					given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
					a[key], based = given, true
				}
			}
			if !based {
				t.Fatal("the window asks no question of #1's landing on #5")
			}
			e := mergewindow.Evaluate(s, a)
			if _, v := verdictOf(t, e.Heads, moving.Number); v.Kind != mergewindow.ConflictsWithBase {
				t.Fatalf("#1 = kind %d on %q; want Conflicts with the base", v.Kind, v.Unread)
			}
			if _, v := verdictOf(t, e.Heads, other.Number); !c.want(v.Kind) || c.unread != "" && !slices.Contains(v.Unread, c.unread) {
				t.Fatalf("#3 = kind %d on %q; want %s", v.Kind, v.Unread, c.says)
			}
		})
	}
}

// TestTheReplayReadsTheStackThatLendsRankBelowADraft covers two runs above ready #6 at rank 50.
// Under cap 8, queued #1 at rank 90 shares its head with ready #2 at rank 30. In stack 7, #2 lands
// through draft #7 at rank 70 and then #6. In stack 8, queued #5 at rank 5 lands through draft #4
// at rank 60 and then #6. Ready #3 at rank 10 conflicts only with #2's landing. If #4 is in stack
// 8, #6 takes rank 5 from #5 and #2 is Free. If #4 is in another stack, #3 holds #2 because #6
// loses that rank. With #4's stack unread, #2 is Not judged on that stack and has no free
// admission, also where draft #4 has no approval, which leaves it no index entry of its own.
func TestTheReplayReadsTheStackThatLendsRankBelowADraft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		stack      int
		unapproved bool
		want       mergewindow.VerdictKind
		unread     string
	}{
		{"the stack of #4 unread", 0, false, mergewindow.NotJudged, "the stack of #4"},
		{"the stack of #4 unread, #4 not approved", 0, true, mergewindow.NotJudged, "the stack of #4"},
		{"#4 in the lender's stack", 8, false, mergewindow.Free, ""},
		{"#4 in a different stack", 9, false, mergewindow.Held, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued)
			lower := pull(6, issueAt("ACME", 50))
			draft := pull(7, issueAt("ACME", 70), layerOf(7, lower.HeadRef), func(p *mergewindow.PullRequest) {
				p.Draft = true
			})
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head), layerOf(7, draft.HeadRef))
			peer := pull(3, issueAt("ACME", 10))
			middle := pull(4, issueAt("ACME", 60), layerOf(row.stack, lower.HeadRef), func(p *mergewindow.PullRequest) {
				p.Draft = true
				if row.stack == 0 {
					p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
				}
				if row.unapproved {
					p.Approvals = nil
				}
			})
			lender := pull(5, issueAt("ACME", 5), queued, layerOf(8, middle.HeadRef))
			s := capped(8, inQueue(1, 5), q, sibling, peer, middle, lender, lower, draft)
			s.Bot = botTakes(2, 3, 6)
			e := evaluate(s, conflictEdges(sibling.Head, peer.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, peer.Number)
		})
	}
}

// TestTheReplayReadsQueuePlacesWhenAQueuedHeadCanLeaveTheWindow covers cap 3 with #1 in the queue.
// Queued #1 at rank 90 targets draft #5's branch and shares its head with ready #2 at rank 30.
// Standalone #3 and #4 at ranks 10 and 20 have no approval. All changes commute, and the merge bot
// is off.
// If #1's stack is unread, the replay must account for #1 leaving the default-branch window.
// With no stack, #1 leaves the window but still occupies its recorded queue place.
// If #3 and #4 are outside the queue, #2 is Free. If both are queued, #2 waits for the cap.
// While #1's stack and both queue places are unread, #2 is Not judged on #1's stack.
func TestTheReplayReadsQueuePlacesWhenAQueuedHeadCanLeaveTheWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread bool
		full   bool
		want   mergewindow.VerdictKind
	}{
		{"the stack and queue places are unread", true, false, mergewindow.NotJudged},
		{"#1 has no stack and #3 and #4 are outside the queue", false, false, mergewindow.Free},
		{"#1 has no stack and #3 and #4 fill the queue", false, true, mergewindow.WaitsForCap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bottom := pull(5, issueAt("ACME", 50), func(p *mergewindow.PullRequest) {
				p.Draft = true
			})
			q := pull(1, issueAt("ACME", 90), queued, layerOf(7, bottom.HeadRef), func(p *mergewindow.PullRequest) {
				p.Stack = nil
				if row.unread {
					p.Unread = []string{mergewindow.UnreadStack}
				}
			})
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			queuePlace := func(p *mergewindow.PullRequest) {
				p.Approvals = nil
				switch {
				case row.unread:
					p.Unread = []string{mergewindow.UnreadQueue}
				case row.full:
					queued(p)
				}
			}
			first := pull(3, issueAt("ACME", 10), queuePlace)
			second := pull(4, issueAt("ACME", 20), queuePlace)
			entries := inQueue(1)
			if row.full {
				entries = inQueue(1, 3, 4)
			}
			s := capped(3, entries, q, sibling, first, second, bottom)
			e := evaluate(s)
			_, v := verdictOf(t, e.Heads, sibling.Number)
			if v.Kind != row.want {
				t.Fatalf("#2 = kind %d on %q. Want kind %d.", v.Kind, v.Unread, row.want)
			}
			if v.Kind == mergewindow.NotJudged && !slices.Contains(v.Unread, "the stack of #1") {
				t.Fatalf("#2 is Not judged on %q. Want the stack of #1.", v.Unread)
			}
		})
	}
}

// TestAHeadMateStaysFreeWhenTwoQueuedLayersLendUnreadRanks covers cap 8 with #1, #3 and #4 queued.
// Queued #1 at rank 90 shares its head with ready #2 at rank 30. Queued #3 and #4 are the layers
// above #1 in stack 7, and both ranks are unread. All changes commute, so each reading leaves #2
// Free with a free admission.
func TestAHeadMateStaysFreeWhenTwoQueuedLayersLendUnreadRanks(t *testing.T) {
	t.Parallel()
	q := pull(1, issueAt("ACME", 90), queued, layerOf(7, "main"))
	sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
	first := pull(3, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3"}, queued, layerOf(7, q.HeadRef))
	second := pull(4, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #4"}, queued, layerOf(7, first.HeadRef))
	s := capped(8, inQueue(1, 3, 4), q, sibling, first, second)
	s.Bot = botTakes(2)
	requireBesideQueued(t, evaluate(s), q.Number, sibling.Number, mergewindow.Free, "")
}

// TestTheWindowReadsConflictsBeforeReplayCanRemoveALentRank covers cap 8 with #1 and #5 queued.
// Queued #1 at rank 90 shares its head with ready #2 at rank 30, the bottom of stack 7. Queued #5
// at rank 5 lends to #2 through draft #4 at rank 60 while #4's stack is unread. Ready #3 at rank 10
// outranks #2 only in a reading where #2 loses that loan. All changes commute, so #2 is Free with a
// free admission in either reading.
func TestTheWindowReadsConflictsBeforeReplayCanRemoveALentRank(t *testing.T) {
	t.Parallel()
	q := pull(1, issueAt("ACME", 90), queued)
	sibling := pull(2, issueAt("ACME", 30), atHead(q.Head), layerOf(7, "main"))
	peer := pull(3, issueAt("ACME", 10))
	middle := pull(4, issueAt("ACME", 60), layerOf(7, sibling.HeadRef), func(p *mergewindow.PullRequest) {
		p.Draft = true
		p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
	})
	lender := pull(5, issueAt("ACME", 5), queued, layerOf(7, middle.HeadRef))
	s := capped(8, inQueue(1, 5), q, sibling, peer, middle, lender)
	s.Bot = botTakes(2, 3)
	requireBesideQueued(t, evaluate(s), q.Number, sibling.Number, mergewindow.Free, "")
}

// TestTheWindowAsksTheConflictOfALayerThatAnUnreadStackMayCutFromAQueuedRun covers cap 8 with #1
// and #3 queued. Queued #1 at rank 90 shares its head with ready #2 at rank 30, which targets main.
// #1 is the upper layer of stack 7 above draft #4 at rank 70 and queued #3 at rank 10, and only #1's
// head conflicts with #3. Where #4 is in stack 7, #3 lands in #1's run and #2 is Free. Where #4 is
// in stack 8, #1's run breaks and #3 holds #2. With #4's stack unread, the window asks the question
// of #2 and #3, and #2 is Held by #3 with no free admission: the replay leaves alone a pull request
// at a queued head whose verdict does not pass.
//
// Fails where the window takes #3 as a layer of #1's run while #4's stack is unread: it asks no
// question of #2 and #3, and #2 is Free.
func TestTheWindowAsksTheConflictOfALayerThatAnUnreadStackMayCutFromAQueuedRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stack   int
		want    mergewindow.VerdictKind
		unread  string
		holding []int
	}{
		{"the stack of #4 unread", 0, mergewindow.Held, "", []int{3}},
		{"#4 in stack 7", 7, mergewindow.Free, "", nil},
		{"#4 in stack 8", 8, mergewindow.Held, "", []int{3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bottom := pull(3, issueAt("ACME", 10), queued)
			middle := pull(4, issueAt("ACME", 70), layerOf(row.stack, bottom.HeadRef), func(p *mergewindow.PullRequest) {
				p.Draft = true
				if row.stack == 0 {
					p.Stack, p.Unread = nil, []string{mergewindow.UnreadStack}
				}
			})
			q := pull(1, issueAt("ACME", 90), queued, layerOf(7, middle.HeadRef))
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			s := capped(8, inQueue(1, 3), q, sibling, middle, bottom)
			s.Bot = botTakes(2)
			e := evaluate(s, conflictEdges(q.Head, bottom.Head)...)
			requireBesideQueued(t, e, q.Number, sibling.Number, row.want, row.unread, row.holding...)
		})
	}
}

// TestTheReplayTriesTheStackOfAQueuedPullRequestWhoseBaseHasNoOpenPullRequest covers cap 1 with #1
// in the queue. Queued #1 at rank 90 targets b5, the head branch of no open pull request, and shares
// its head with ready #2 at rank 30, which targets main. All changes commute. Where #1 has no stack,
// it leaves the default-branch window while its queue entry fills the cap, so #2 waits for the cap.
// With #1's stack unread, #2 is Not judged on that stack and has no free admission.
//
// Fails where the window takes #1 as a member that keeps its head's place because its lower layer is
// not open: #2 is Free and admitted as free.
func TestTheReplayTriesTheStackOfAQueuedPullRequestWhoseBaseHasNoOpenPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread bool
		want   mergewindow.VerdictKind
	}{
		{"the stack of #1 unread", true, mergewindow.NotJudged},
		{"#1 has no stack", false, mergewindow.WaitsForCap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued, func(p *mergewindow.PullRequest) {
				p.BaseRef = "b5"
				if row.unread {
					p.Unread = []string{mergewindow.UnreadStack}
				}
			})
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			s := capped(1, inQueue(1), q, sibling)
			s.Bot = botTakes(2)
			e := evaluate(s)
			_, v := verdictOf(t, e.Heads, sibling.Number)
			if v.Kind != row.want || row.unread && !slices.Contains(v.Unread, "the stack of #1") {
				t.Fatalf("#2 = kind %d on %q; want kind %d, and where Not judged, on the stack of #1", v.Kind, v.Unread, row.want)
			}
			if admittedFree(e, sibling.Number) {
				t.Fatalf("#2 is admitted as free: %+v", e.Admissions)
			}
		})
	}
}

// TestTheReplayTriesTheStackOfAQueuedPullRequestAtALowerLayersHead covers two windows. In the first,
// under cap 8 with #1 and #6 queued, queued #1 at rank 1 is above draft #7 at rank 80 and shares its
// head with #2 at rank 90, the bottom of stack 7, and with #4 at rank 2, the top of stack 8 above #5
// at rank 60. #3 at rank 5 is above #2 in stack 7, the merge bot takes #2 to #5, and only #5
// conflicts, with queued #6 at rank 10. Where #1 reads in a stack on main, the queue holds that head
// and #3 is Free. Where #1 reads in no stack, it leaves the default-branch window, #4 is the head's
// ready top and #6 holds it, and #3 waits for #2. In the second, under cap 4 with #1 and #4 queued,
// queued #1 targets a branch that no open pull request heads and shares its head with #2 alone, #3
// is above #2 in stack 7, and queued #4 in stack 7 conflicts with #2, so the readings of #1's stack
// give the same verdicts of #3. The cap has room in every reading. With #1's stack unread, #3 is Not
// judged on it and has no free admission.
//
// Fails where the replay of #3 reads #2's run and lenders but not the queued pull request at #2's
// head: #3 is Free and admitted as free.
func TestTheReplayTriesTheStackOfAQueuedPullRequestAtALowerLayersHead(t *testing.T) {
	t.Parallel()
	queuedOne := func(stack int, edit ...func(*mergewindow.PullRequest)) mergewindow.PullRequest {
		return pull(1, issueAt("ACME", 1), queued, func(p *mergewindow.PullRequest) {
			for _, e := range edit {
				e(p)
			}
			p.Stack = nil
			switch {
			case stack < 0:
				p.Unread = []string{mergewindow.UnreadStack}
			case stack > 0:
				p.Stack = &mergewindow.StackPlace{Number: stack, Trunk: "main"}
			}
		})
	}
	windows := []struct {
		name  string
		build func(stack int) (mergewindow.Snapshot, []edge)
	}{
		{"a head of three", func(stack int) (mergewindow.Snapshot, []edge) {
			draft := pull(7, issueAt("ACME", 80), func(p *mergewindow.PullRequest) { p.Draft = true })
			q := queuedOne(stack, func(p *mergewindow.PullRequest) { p.BaseRef = draft.HeadRef })
			lower := pull(2, issueAt("ACME", 90), atHead(q.Head), layerOf(7, "main"))
			subject := pull(3, issueAt("ACME", 5), layerOf(7, lower.HeadRef))
			otherLower := pull(5, issueAt("ACME", 60), layerOf(8, "main"))
			top := pull(4, issueAt("ACME", 2), atHead(q.Head), layerOf(8, otherLower.HeadRef))
			holder := pull(6, issueAt("ACME", 10), queued)
			s := capped(8, inQueue(1, 6), q, lower, subject, top, otherLower, holder, draft)
			s.Bot = botTakes(2, 3, 4, 5)
			return s, conflictEdges(otherLower.Head, holder.Head)
		}},
		{"a head of two", func(stack int) (mergewindow.Snapshot, []edge) {
			q := queuedOne(stack, func(p *mergewindow.PullRequest) { p.BaseRef = "unopened" })
			lower := pull(2, issueAt("ACME", 90), atHead(q.Head))
			subject := pull(3, issueAt("ACME", 5), layerOf(7, lower.HeadRef))
			holder := pull(4, issueAt("ACME", 10), queued, layerOf(7, "main"))
			s := capped(4, inQueue(1, 4), q, lower, subject, holder)
			s.Bot = botTakes(2, 3)
			return s, conflictEdges(lower.Head, holder.Head)
		}},
	}
	for _, shape := range windows {
		for _, row := range []struct {
			name  string
			stack int
			want  mergewindow.VerdictKind
			lower int
		}{
			{"the stack of #1 unread", -1, mergewindow.NotJudged, 0},
			{"#1 in a stack on main", 9, mergewindow.Free, 0},
			{"#1 in no stack", 0, mergewindow.WaitsForLayer, 2},
		} {
			t.Run(shape.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				s, edges := shape.build(row.stack)
				e := evaluate(s, edges...)
				_, v := verdictOf(t, e.Heads, 3)
				if v.Kind != row.want || v.LowerLayer != row.lower || row.stack < 0 && !slices.Contains(v.Unread, "the stack of #1") {
					t.Fatalf("#3 = kind %d on %q waiting for #%d; want kind %d waiting for #%d, and where Not judged, on the stack of #1",
						v.Kind, v.Unread, v.LowerLayer, row.want, row.lower)
				}
				if free := admittedFree(e, 3); free != (row.want == mergewindow.Free) {
					t.Fatalf("#3 admitted as free: %t, want %t; admissions %+v", free, row.want == mergewindow.Free, e.Admissions)
				}
			})
		}
	}
}

// TestTheReplayTriesTheQueuedOnesRankWhereAHeadMatesRunCannotBeRead covers cap 8 with #1 queued.
// Queued #1 and ready #2 at rank 30 target main, and ready #3 at rank 10 shares their head as a
// layer of stack 7 on main based on a branch that no open pull request heads, so its run cannot be
// read. The merge bot takes #2 and #3, and nothing conflicts. Where #1 reads at rank 1, #1 is the
// head's only ready top and #2 is Free. Where #1 reads at rank 95, #3 is the only ready top, and its
// run, which cannot be read, makes #2 Not judged. So while #1's rank is unread, #2 is Not judged on it
// and has no free admission, though no pull request at that head has a conflict question.
//
// Fails where the replay tries the queued pull request's rank only where a pull request at its head
// has a conflict question: #2 is Free and admitted as free.
func TestTheReplayTriesTheQueuedOnesRankWhereAHeadMatesRunCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rank   mergewindow.DeliveryRank
		want   mergewindow.VerdictKind
		unread string
	}{
		{"the rank of #1 unread", mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, mergewindow.NotJudged, "the Dispatch issue of #1"},
		{"#1 read at rank 95", issueAt("ACME", 95), mergewindow.NotJudged, "the stack of #3"},
		{"#1 read at rank 1", issueAt("ACME", 1), mergewindow.Free, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, row.rank, queued)
			sibling := pull(2, issueAt("ACME", 30), atHead(q.Head))
			mate := pull(3, issueAt("ACME", 10), atHead(q.Head), layerOf(7, "unopened"))
			s := capped(8, inQueue(1), q, sibling, mate)
			s.Bot = botTakes(2, 3)
			requireBesideQueued(t, evaluate(s), q.Number, sibling.Number, row.want, row.unread)
		})
	}
}

// TestQueuedLayersLendNoFactWhereNoConflictOrPlaceTurnsOnTheirRanks covers cap 8 with queued #3 and
// #4 as the layers of stack 7 above ready #2 at rank 30, which the merge bot takes, and their ranks
// unread. All changes commute and the cap has room, so the ranks that #3 and #4 lend #2 decide no
// verdict: #2 is Free with a free admission, beside queued #1 at rank 90 or alone at its head, and
// also where #3 and #4 are the layers above #1 instead. Controls: the two ranks read as 5 and 95,
// and as 95 and 5.
//
// Fails where the replay of #2 tries the ranks that queued layers lend its run while no conflict
// question is open and the cap has room: the two ranks are more than the replay tries, and #2 is Not
// judged.
func TestQueuedLayersLendNoFactWhereNoConflictOrPlaceTurnsOnTheirRanks(t *testing.T) {
	t.Parallel()
	unread := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
	}
	for _, row := range []struct {
		name          string
		beside, toOne bool
		ranks         [2]mergewindow.DeliveryRank
	}{
		{"beside #1, the ranks unread", true, false, [2]mergewindow.DeliveryRank{unread(3), unread(4)}},
		{"beside #1, the ranks read as 5 and 95", true, false, [2]mergewindow.DeliveryRank{issueAt("ACME", 5), issueAt("ACME", 95)}},
		{"beside #1, the ranks read as 95 and 5", true, false, [2]mergewindow.DeliveryRank{issueAt("ACME", 95), issueAt("ACME", 5)}},
		{"alone at its head, the ranks unread", false, false, [2]mergewindow.DeliveryRank{unread(3), unread(4)}},
		{"#3 and #4 above #1, the ranks unread", true, true, [2]mergewindow.DeliveryRank{unread(3), unread(4)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := pull(1, issueAt("ACME", 90), queued)
			sibling := pull(2, issueAt("ACME", 30))
			if row.beside {
				atHead(q.Head)(&sibling)
			}
			base := sibling.HeadRef
			if row.toOne {
				base = q.HeadRef
			}
			first := pull(3, row.ranks[0], queued, layerOf(7, base))
			second := pull(4, row.ranks[1], queued, layerOf(7, first.HeadRef))
			s := capped(8, inQueue(3, 4), sibling, first, second)
			if row.beside {
				s = capped(8, inQueue(1, 3, 4), q, sibling, first, second)
			}
			s.Bot = botTakes(2)
			e := evaluate(s)
			if row.beside {
				requireBesideQueued(t, e, q.Number, sibling.Number, mergewindow.Free, "")
				return
			}
			if _, v := verdictOf(t, e.Heads, sibling.Number); v.Kind != mergewindow.Free || !admittedFree(e, sibling.Number) {
				t.Fatalf("#2 = kind %d on %q, admitted as free: %t; want Free and admitted as free", v.Kind, v.Unread, admittedFree(e, sibling.Number))
			}
		})
	}
}

func TestUnreadQueueMoveDoesNotAdmitSiblingAtUnjudgedHead(t *testing.T) {
	t.Parallel()
	moving := pull(50, issueAt("ACME", 35), func(p *mergewindow.PullRequest) {
		p.Unread = []string{mergewindow.UnreadQueue}
	})
	sibling := pull(51, issueAt("ACME", 25), atHead(moving.Head))
	unread := pull(52, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #52"}, atHead(moving.Head))
	s := capped(4, nil, moving, sibling, unread)
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{50: {Take: true}, 51: {Take: true}}}
	e := evaluate(s)
	head, verdict := verdictOf(t, e.Heads, sibling.Number)
	if verdict.Kind != mergewindow.Free || head.Conclusion != "action_required" {
		t.Fatalf("sibling verdict = %v, shared check = %q; want own Free and action_required shared check", verdict.Kind, head.Conclusion)
	}
	i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == sibling.Number })
	if i < 0 || e.Admissions[i].Kind != mergewindow.NotJudged {
		t.Fatalf("unread queue move admitted its sibling at the unjudged head: %+v", e.Admissions)
	}
}

// A queue at its cap frees no ready pull request, however high its rank.
func TestQueueCapFreesNoReadyPullRequestWhileTheQueueIsAtItsCap(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3), pull(10, issueAt("ACME", 10)))
	v := evaluate(capped(3, inQueue(1, 2, 3), prs...)).Heads
	requireWait(t, v, 10, 3, 3, 0)
	requireWaitPlaces(t, v, 10, nil, 0, 1)
}

// When an entry leaves the queue, the next ready pull request by rank gets a success, and the
// others still wait, each counting the ones above it.
func TestQueueCapFreesTheNextByRankWhenAnEntryLeaves(t *testing.T) {
	t.Parallel()
	waiting := []mergewindow.PullRequest{pull(10, issueAt("ACME", 35)), pull(11, issueAt("ACME", 25)), pull(12, issueAt("ACME", 45))}
	full := evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3), waiting...)...)).Heads
	requireWait(t, full, 11, 3, 3, 0)
	requireWait(t, full, 10, 3, 3, 1)
	requireWait(t, full, 12, 3, 3, 2)

	oneLeft := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), waiting...)...)).Heads
	requireKind(t, oneLeft, 11, mergewindow.Free, freeTitle(11))
	requireWait(t, oneLeft, 10, 2, 3, 0)
	requireWait(t, oneLeft, 12, 2, 3, 1)

	twoLeft := evaluate(capped(3, inQueue(1), append(queuedPulls(1), waiting...)...)).Heads
	requireKind(t, twoLeft, 11, mergewindow.Free, freeTitle(11))
	requireKind(t, twoLeft, 10, mergewindow.Free, freeTitle(10))
	requireWait(t, twoLeft, 12, 1, 3, 0)
}

// A pull request already in the queue keeps its success, even when the queue holds more than its
// cap, as it may the first time a cap applies.
func TestQueueCapKeepsTheSuccessOfAPullRequestInTheQueue(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3, 4, 5), pull(10, issueAt("ACME", 10)))
	v := evaluate(capped(3, inQueue(1, 2, 3, 4, 5), prs...)).Heads
	for n := 1; n <= 5; n++ {
		requireKind(t, v, n, mergewindow.Queued, queuedTitle(n))
	}
	requireWait(t, v, 10, 5, 3, 0)
}

// The cap frees by delivery rank, never by arrival: a lower-ranked pull request that became
// ready first waits while a higher-ranked one that became ready later takes the free place, in
// one project as across projects.
func TestQueueCapRanksByDeliveryRankNotByArrival(t *testing.T) {
	t.Parallel()
	early, late := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		high mergewindow.DeliveryRank
	}{{"one project", issueAt("ACME", 25)}, {"across projects", issueAt("OTHER", 25)}} {
		t.Run(row.name, func(t *testing.T) {
			prs := append(queuedPulls(1, 2), pull(20, issueAt("ACME", 45), approvedAt(early)), pull(21, row.high, approvedAt(late)))
			v := evaluate(capped(3, inQueue(1, 2), prs...)).Heads
			requireKind(t, v, 21, mergewindow.Free, freeTitle(21))
			requireWait(t, v, 20, 2, 3, 0)
		})
	}
}

// At equal rank, the pull request that became ready first, by the time of the approval that
// makes it ready, takes the place; at the same time the lower number does; a time no record holds
// comes after every time one does. Two different issues always have an order, so equal ranks are
// of one issue, or of no issue.
func TestQueueCapBreaksATieAtEqualRankByReadySinceThenNumber(t *testing.T) {
	t.Parallel()
	nine, ten := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	same := issueAt("ACME", 25)
	for _, row := range []struct {
		name       string
		a, b       mergewindow.PullRequest
		free, wait int
	}{
		{"the earlier approval", pull(30, same, approvedAt(ten)), pull(31, same, approvedAt(nine)), 31, 30},
		{"the earlier approval with no issue", pull(30, noIssue, approvedAt(ten)), pull(31, noIssue, approvedAt(nine)), 31, 30},
		{"the lower number at one time", pull(30, same, approvedAt(nine)), pull(31, same, approvedAt(nine)), 30, 31},
		{"a known time before an unknown one", pull(30, same), pull(31, same, approvedAt(ten)), 31, 30},
	} {
		t.Run(row.name, func(t *testing.T) {
			v := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), row.a, row.b)...)).Heads
			requireKind(t, v, row.free, mergewindow.Free, freeTitle(row.free))
			requireKind(t, v, row.wait, mergewindow.WaitsForCap, "")
		})
	}
}

// Every entry of the queue counts against the cap: one a client put in against a held verdict,
// and one GitHub names no pull request for, as much as one the window freed.
func TestQueueCapCountsAnEntryPutInAgainstAHeldVerdict(t *testing.T) {
	t.Parallel()
	entries := inQueue(1, 2, 3)
	entries[2].AgainstHeld = true
	prs := append(queuedPulls(1, 2, 3), pull(10, issueAt("ACME", 10)))
	v := evaluate(capped(3, entries, prs...)).Heads
	requireWait(t, v, 10, 3, 3, 0)

	unnamed := append(inQueue(1, 2), mergewindow.QueueEntry{Head: "h99"})
	v = evaluate(capped(3, unnamed, append(queuedPulls(1, 2), pull(10, issueAt("ACME", 10)))...)).Heads
	requireWait(t, v, 10, 3, 3, 0)
}

// With a cap and no read of the queue recorded, the queue's length is not known, so no ready pull
// request is freed for it: each is Not judged, naming the queue.
func TestQueueCapNotJudgesWhileTheQueueWasNeverRead(t *testing.T) {
	t.Parallel()
	s := capped(3, nil, pull(10, issueAt("ACME", 10)))
	s.QueueUnread = "the merge queue of acme/widgets"
	requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: #10 waits for the merge queue of acme/widgets")
}

// A snapshot holds the queue its last recorded read found, and names the queue as not read where
// no read of it is recorded, as before the first one: an empty queue read and a queue never read
// are not one fact. A recorded read older than the repository's last complete read, which a
// replica of an older release can make without recording the queue, or older than
// GitHubReadBound, is not read either; nor is one older than a queue fact written after it, as a
// replica of an older release writes in a refresh of the queue alone: a pull request queued by a
// read of its queue place that the recorded queue does not hold; nor one whose order and GitHub's
// positions disagree, which the tail removal refuses for the same reason.
func TestQueueCapReadsTheQueueTheSnapshotRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	in := mergewindow.SnapshotInput{Repo: "acme/widgets", ReadAt: &now, DefaultBranch: "main", BaseSHA: "base", Queue: inQueue(1, 2)}
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with no read of the queue recorded, QueueUnread = %q", s.QueueUnread)
	}
	in.QueueReadAt = &now
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "" || !slices.Equal(s.Queue, inQueue(1, 2)) {
		t.Fatalf("with a read of the queue recorded, the snapshot's queue is %+v, unread %q; want %+v", s.Queue, s.QueueUnread, inQueue(1, 2))
	}
	before := now.Add(-time.Second)
	in.QueueReadAt = &before
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with the queue read before the last complete read, QueueUnread = %q", s.QueueUnread)
	}
	old := now.Add(-mergewindow.GitHubReadBound - time.Second)
	in.ReadAt, in.QueueReadAt = &old, &old
	if s := mergewindow.BuildSnapshot(in, now.Add(-mergewindow.GitHubReadBound/2)); s.QueueUnread != "" {
		t.Fatalf("with the queue read within the bound, QueueUnread = %q", s.QueueUnread)
	}
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with the queue read past the bound, QueueUnread = %q", s.QueueUnread)
	}
	in.ReadAt, in.QueueReadAt, in.Queue = &now, &now, nil
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "" || len(s.Queue) != 0 {
		t.Fatalf("with an empty queue read, the snapshot's queue is %+v, unread %q; want none, read", s.Queue, s.QueueUnread)
	}
	queuedAt := func(numbers ...int) []mergewindow.SnapshotPullRequest {
		var prs []mergewindow.SnapshotPullRequest
		for _, p := range queuedPulls(numbers...) {
			prs = append(prs, mergewindow.SnapshotPullRequest{PullRequest: p, CheckedAt: &now})
		}
		return prs
	}
	in.Queue, in.PullRequests = inQueue(1, 2), queuedAt(1, 2)
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "" {
		t.Fatalf("with every queued pull request in the recorded queue, QueueUnread = %q", s.QueueUnread)
	}
	in.Queue = inQueue(1)
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with #2 queued by its facts and missing from the recorded queue, QueueUnread = %q", s.QueueUnread)
	}
	in.Queue = inQueue(1, 2)
	in.Queue[1].Position = 3
	if s := mergewindow.BuildSnapshot(in, now); s.QueueUnread != "the merge queue of acme/widgets" {
		t.Fatalf("with the recorded order and GitHub's positions disagreeing, QueueUnread = %q", s.QueueUnread)
	}
}

// A recorded queue read older than the repository's last complete read is a length the window
// cannot trust: under a cap, a ready pull request is Not judged rather than freed on it.
func TestQueueCapNotJudgesOnAQueueReadOlderThanTheLastCompleteRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	stale := now.Add(-time.Minute)
	s := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: "acme/widgets", ReadAt: &now, DefaultBranch: "main", BaseSHA: "base",
		RequiredChecks: []string{"ci-ok", checknames.MergeWindowCheck}, Queue: inQueue(), QueueReadAt: &stale,
		PullRequests: []mergewindow.SnapshotPullRequest{{PullRequest: pull(10, mergewindow.DeliveryRank{}), CheckedAt: &now}}}, now)
	s.QueueCap = 3
	requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: #10 waits for the merge queue of acme/widgets")
}

// In a repository with no cap, every ready pull request the other rules free gets a success,
// however long its queue.
func TestQueueCapLeavesARepositoryWithNoCapAsItWas(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2, 3, 4), pull(10, issueAt("ACME", 35)), pull(11, issueAt("ACME", 25)))
	e := evaluate(capped(0, inQueue(1, 2, 3, 4), prs...))
	requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
	requireKind(t, e.Heads, 11, mergewindow.Free, freeTitle(11))
	for _, a := range e.Admissions {
		if a.Kind != mergewindow.Free {
			t.Fatalf("admission %+v with no cap, want every candidate freed", a)
		}
	}
}

// The cap judges what every other rule leaves free: a held pull request stays held and takes no
// place, so the free place goes to the next ready one.
func TestQueueCapAppliesAfterEveryOtherRule(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(50, issueAt("ACME", 25)), pull(51, issueAt("ACME", 15)), pull(52, issueAt("ACME", 35)))
	v := evaluate(capped(3, inQueue(1, 2), prs...), edge{headOf(50), headOf(51)}).Heads
	requireKind(t, v, 50, mergewindow.Held, "Held by #51", 51)
	requireKind(t, v, 51, mergewindow.Free, freeTitle(51))
	requireWait(t, v, 52, 2, 3, 0)
}

func TestQueueCapReplaysAnUnreadContendingStack(t *testing.T) {
	t.Parallel()
	s := capped(2, nil, pull(1, issueAt("ACME", 50)),
		pull(3, issueAt("ACME", 60), layerOf(9, "main")),
		pull(2, issueAt("ACME", 1), layerOf(9, "b3"), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadStack}
		}))
	requireKind(t, evaluate(s).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for the stack of #2")
	s.PullRequests[2].Unread = nil
	s.PullRequests[2].StackKnown = false
	requireKind(t, evaluate(s).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for the stack of #2")
	s.PullRequests[2].StackKnown = true
	requireKind(t, evaluate(s).Heads, 1, mergewindow.WaitsForCap, "")
	s.PullRequests[2].Stack = nil
	requireKind(t, evaluate(s).Heads, 1, mergewindow.Free, freeTitle(1))

	s.PullRequests = s.PullRequests[:2]
	var want []string
	for n := 4; n <= 7; n++ {
		s.PullRequests = append(s.PullRequests, pull(n, issueAt("ACME", n), layerOf(9, "b3"), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadStack}
		}))
		want = append(want, fmt.Sprintf("the stack of #%d", n))
	}
	_, verdict := verdictOf(t, evaluate(s).Heads, 1)
	if verdict.Kind != mergewindow.NotJudged || !slices.Equal(verdict.Unread, want) {
		t.Fatalf("#1 = kind %d on %q; want Not judged on all stacks %q", verdict.Kind, verdict.Unread, want)
	}
}

func TestQueueCapReplayRelevance(t *testing.T) {
	t.Parallel()
	t.Run("a pending draft move reserves a place", func(t *testing.T) {
		s := capped(2, nil, pull(1, issueAt("ACME", 50)),
			pull(2, issueAt("ACME", 1), capReviewsUnread.apply),
			pull(3, issueAt("ACME", 60), func(p *mergewindow.PullRequest) {
				p.Draft, p.Queued, p.Unread = true, true, []string{mergewindow.UnreadQueue}
			}))
		requireKind(t, evaluate(s).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for the reviews of #2")
		s.PullRequests[1].Unread = nil
		requireKind(t, evaluate(s).Heads, 1, mergewindow.WaitsForCap, "")
		changesRequested(&s.PullRequests[1])
		requireKind(t, evaluate(s).Heads, 1, mergewindow.Free, freeTitle(1))
	})
	t.Run("a kept head reserves its other member's place", func(t *testing.T) {
		s := capped(2, inQueue(5),
			pull(1, issueAt("ACME", 1)),
			pull(5, issueAt("ACME", 80), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }),
			pull(6, issueAt("ACME", 90), atHead(headOf(5)), capReviewsUnread.apply))
		s.Published = []string{headOf(5)}
		requireKind(t, evaluate(s).Heads, 1, mergewindow.WaitsForCap, "")
		s.PullRequests[2].Unread = nil
		requireKind(t, evaluate(s).Heads, 1, mergewindow.WaitsForCap, "")
		changesRequested(&s.PullRequests[2])
		requireKind(t, evaluate(s).Heads, 1, mergewindow.WaitsForCap, "")
	})
	t.Run("unrelated ranks do not exhaust the limit", func(t *testing.T) {
		s := window(pull(1, issueAt("ACME", 10), layerOf(5, "main")),
			pull(2, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, layerOf(5, "b1")),
			pull(30, issueAt("ACME", 30)), pull(31, issueAt("ACME", 31)),
			pull(32, issueAt("ACME", 32)), pull(33, issueAt("ACME", 33)))
		requireKind(t, evaluate(s).Heads, 1, mergewindow.Free, freeTitle(1))
		for _, place := range []int{1, 10, 99} {
			s.PullRequests[1].Rank = issueAt("ACME", place)
			requireKind(t, evaluate(s).Heads, 1, mergewindow.Free, freeTitle(1))
		}
	})
	t.Run("lower-ranked contenders cannot take the leader's place", func(t *testing.T) {
		prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 1))}
		for n := 2; n <= 6; n++ {
			prs = append(prs, pull(n, issueAt("ACME", 10*n), capOwnersUnread.apply))
		}
		s := capped(1, nil, prs...)
		requireKind(t, evaluate(s).Heads, 1, mergewindow.Free, freeTitle(1))
		s.PullRequests[5].Rank = issueAt("ACME", 0)
		requireKind(t, evaluate(s).Heads, 1, mergewindow.NotJudged, "Not judged: #1 waits for changed files or CODEOWNERS data for #6")
	})
	t.Run("room does not authorize a request with its own rank or approval unread", func(t *testing.T) {
		for _, p := range []mergewindow.PullRequest{
			pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}),
			pull(1, issueAt("ACME", 10), capOwnersUnread.apply),
			pull(1, issueAt("ACME", 10), capReviewsUnread.apply),
		} {
			requireKind(t, evaluate(capped(3, nil, p, pull(2, issueAt("ACME", 20)))).Heads, 1, mergewindow.NotJudged, "")
		}
	})
}

func TestQueueCapIgnoresTheRankOfABlockedKnownCandidate(t *testing.T) {
	t.Parallel()
	s := capBlockedRankSnapshot(2, 20, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #12"}, capOwnersUnread.apply)
	heads := evaluate(s).Heads
	requireKind(t, heads, 20, mergewindow.Free, freeTitle(20))
	requireKind(t, heads, 21, mergewindow.Free, freeTitle(21))
	requireKind(t, heads, 11, mergewindow.WaitsForLayer, "")
}

func TestQueueCapIncludesRankOnlyCandidatesInEveryCompletion(t *testing.T) {
	t.Parallel()
	t.Run("the inherited rank cannot displace its own read rank", func(t *testing.T) {
		s := capped(1, nil,
			pull(30, issueAt("ACME", 35), layerOf(7, "main")),
			pull(31, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #31"}, layerOf(7, "b30")),
			pull(40, issueAt("ACME", 45)),
		)
		requireKind(t, evaluate(s).Heads, 40, mergewindow.WaitsForCap, "")
		for _, rank := range []int{1, 100} {
			s.PullRequests[1].Rank = issueAt("ACME", rank)
			requireKind(t, evaluate(s).Heads, 40, mergewindow.WaitsForCap, "")
		}
	})
	t.Run("a lower layer lacking only its own rank still takes a place", func(t *testing.T) {
		s := capped(2, nil,
			pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, layerOf(5, "main")),
			pull(2, issueAt("ACME", 5), layerOf(5, "b1")),
			pull(10, issueAt("ACME", 30)),
		)
		heads := evaluate(s).Heads
		requireKind(t, heads, 2, mergewindow.Free, freeTitle(2))
		requireKind(t, heads, 10, mergewindow.WaitsForCap, "")
	})
}

func TestQueueCapCountsUnreadRanksTowardTheCompletionLimit(t *testing.T) {
	t.Parallel()
	s := capped(3, inQueue(90),
		pull(90, issueAt("ACME", 1), queued),
		pull(10, issueAt("ACME", 30), layerOf(5, "main")),
		pull(11, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #11"}, layerOf(5, "b10")),
		pull(12, issueAt("ACME", 35), layerOf(6, "main")),
		pull(13, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #13"}, layerOf(6, "b12")),
	)
	edges := []edge{{"h11", "h90"}, {"h13", "h90"}}
	for n := 14; n <= 16; n++ {
		s.PullRequests = append(s.PullRequests, pull(n, issueAt("ACME", 50+n), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadCodeOwners}
		}))
	}
	_, verdict := verdictOf(t, evaluate(s, edges...).Heads, 10)
	want := []string{"the Dispatch issue of #11", "the Dispatch issue of #13"}
	if verdict.Kind != mergewindow.NotJudged || !slices.Equal(verdict.Unread, want) {
		t.Errorf("the two relevant ranks exceed the completion limit: #10 = kind %d on %q; want Not judged on %q", verdict.Kind, verdict.Unread, want)
	}
}

func TestQueueCapCompletesUnreadFacts(t *testing.T) {
	t.Parallel()
	codeOwnersUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }
	t.Run("the subject could free its own run", func(t *testing.T) {
		s := capped(2, nil,
			pull(1, issueAt("ACME", 50), layerOf(5, "main")),
			pull(2, issueAt("ACME", 5), layerOf(5, "b1"), codeOwnersUnread),
			pull(3, issueAt("ACME", 20)),
		)
		x := edge{headOf(2), headOf(3)}
		requireKind(t, evaluate(s, x).Heads, 2, mergewindow.NotJudged, "Not judged: #2 waits for changed files or CODEOWNERS data for it")
		s.PullRequests[1].Unread = nil
		requireKind(t, evaluate(s, x).Heads, 2, mergewindow.Free, freeTitle(2))
		changesRequested(&s.PullRequests[1])
		requireKind(t, evaluate(s, x).Heads, 2, mergewindow.Held, "", 3)
	})
	t.Run("rank of a known candidate could move it past a possible head", func(t *testing.T) {
		s := capped(1, nil,
			pull(1, issueAt("ACME", 3), layerOf(9, "main")),
			pull(2, issueAt("ACME", 1), codeOwnersUnread),
			pull(3, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3"}, layerOf(9, "b1")),
		)
		_, v := verdictOf(t, evaluate(s).Heads, 1)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the Dispatch issue of #3") {
			t.Fatalf("#1 = kind %d on %q; want Not judged on the unread rank", v.Kind, v.Unread)
		}
	})
	t.Run("an unread readiness time could precede a missing time", func(t *testing.T) {
		s := capped(1, nil,
			pull(10, noIssue),
			pull(11, noIssue, approvedAt(time.Unix(1, 0)), codeOwnersUnread),
		)
		requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: #10 waits for changed files or CODEOWNERS data for #11")
		s.PullRequests[1].Unread = nil
		requireKind(t, evaluate(s).Heads, 10, mergewindow.WaitsForCap, "")
		changesRequested(&s.PullRequests[1])
		requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
	})
	t.Run("an unread readiness time could win an equal-rank tie", func(t *testing.T) {
		early := time.Unix(1, 0)
		s := capped(1, nil,
			pull(10, noIssue, approvedAt(early.Add(time.Hour))),
			pull(11, noIssue, approvedAt(early), codeOwnersUnread),
		)
		requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: #10 waits for changed files or CODEOWNERS data for #11")
		s.PullRequests[1].Unread = nil
		requireKind(t, evaluate(s).Heads, 10, mergewindow.WaitsForCap, "")
		changesRequested(&s.PullRequests[1])
		requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
	})
	t.Run("another member of the moving head could take a place", func(t *testing.T) {
		for _, rank := range []int{6, 60} {
			s := capped(2, nil,
				pull(7, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }),
				pull(8, issueAt("ACME", rank), atHead(headOf(7)), codeOwnersUnread),
				pull(10, issueAt("ACME", 30)),
			)
			requireKind(t, evaluate(s).Heads, 10, mergewindow.WaitsForCap, "")
			s.PullRequests[1].Unread = nil
			requireKind(t, evaluate(s).Heads, 10, mergewindow.WaitsForCap, "")
			changesRequested(&s.PullRequests[1])
			requireKind(t, evaluate(s).Heads, 10, mergewindow.WaitsForCap, "")
		}
	})
	t.Run("a recorded member cannot take its place again", func(t *testing.T) {
		s := capped(2, inQueue(5),
			pull(5, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				p.Unread = []string{mergewindow.UnreadQueue, mergewindow.UnreadCodeOwners}
			}),
			pull(10, issueAt("ACME", 30)),
		)
		requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
	})
	t.Run("an impossible candidate does not count toward the completion limit", func(t *testing.T) {
		prs := []mergewindow.PullRequest{
			pull(1, issueAt("ACME", 10), layerOf(9, "main"), func(p *mergewindow.PullRequest) { p.Approvals = nil }),
			pull(20, issueAt("ACME", 40)),
			pull(21, issueAt("ACME", 50)),
		}
		for n := 11; n <= 15; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n), layerOf(9, "b1"), codeOwnersUnread))
		}
		heads := evaluate(capped(2, nil, prs...)).Heads
		requireKind(t, heads, 20, mergewindow.Free, freeTitle(20))
		requireKind(t, heads, 21, mergewindow.Free, freeTitle(21))
	})
}

func TestQueueCapDoesNotFreeAMemberOfAPossibleHeadOutsideTheCap(t *testing.T) {
	t.Parallel()
	s := capped(2, inQueue(1),
		pull(1, issueAt("ACME", 4), queued),
		pull(2, issueAt("ACME", 2), layerOf(5, "main")),
		pull(3, issueAt("ACME", 3), layerOf(5, "b2")),
		pull(4, issueAt("ACME", 1), atHead(headOf(3))),
	)
	answers := answer(s)
	requireHeadKind(t, mergewindow.Evaluate(s, answers).Heads, 4, "failure", mergewindow.WaitsForCap, "")
	key := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(2), Protected: headOf(1)}
	if _, ok := answers[key]; !ok {
		t.Fatalf("the window did not ask %+v", key)
	}
	delete(answers, key)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answers).Heads, 4)
	if v.Kind == mergewindow.Free || h.Conclusion != "action_required" {
		t.Fatalf("#4 = kind %d, head %s %q; an unanswered lower layer cannot give it a pass", v.Kind, h.Conclusion, h.Title)
	}

	s = capped(1, nil,
		pull(10, issueAt("ACME", 30), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }),
		pull(11, issueAt("ACME", 20), atHead(headOf(10))),
		pull(12, issueAt("ACME", 1)),
	)
	requireHeadKind(t, evaluate(s).Heads, 11, "failure", mergewindow.WaitsForCap, "")
	s.PullRequests[0].Unread = nil
	requireHeadKind(t, evaluate(s).Heads, 11, "failure", mergewindow.WaitsForCap, "")
	changesRequested(&s.PullRequests[0])
	requireHeadKind(t, evaluate(s).Heads, 11, "failure", mergewindow.WaitsForCap, "")
}

func TestQueueCapAccountsForHeadsNotJudged(t *testing.T) {
	t.Parallel()
	t.Run("competing entrants depend on the same unread reviews", func(t *testing.T) {
		edges := conflictEdges(headOf(1), headOf(4))
		for _, row := range []struct {
			name string
			edit func(*mergewindow.PullRequest)
			kind mergewindow.VerdictKind
			want []string
		}{
			{"reviews unread", func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadReviews} }, mergewindow.WaitsForCap, nil},
			{"read ready", func(*mergewindow.PullRequest) {}, mergewindow.WaitsForCap, nil},
			{"read not ready", changesRequested, mergewindow.WaitsForCap, nil},
		} {
			t.Run(row.name, func(t *testing.T) {
				s := capped(1, nil,
					pull(1, issueAt("ACME", 3), layerOf(9, "main")),
					pull(2, issueAt("ACME", 4)),
					pull(3, issueAt("ACME", 1), layerOf(9, "b1"), row.edit),
					pull(4, issueAt("ACME", 2)),
				)
				e := evaluate(s, edges...)
				h, v := verdictOf(t, e.Heads, 2)
				if v.Kind != row.kind || h.Conclusion != "failure" || !slices.Equal(v.Unread, row.want) {
					t.Errorf("#2 = kind %d, %s on %q; want kind %d, failure, on %q", v.Kind, h.Conclusion, v.Unread, row.kind, row.want)
				}
			})
		}
	})
	t.Run("a higher subject's own readiness is unread", func(t *testing.T) {
		s := capped(1, nil,
			pull(1, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }),
			pull(2, issueAt("ACME", 10)),
		)
		requireKind(t, evaluate(s).Heads, 2, mergewindow.NotJudged, "Not judged: #2 waits for changed files or CODEOWNERS data for #1")
		s.QueueCap = 2
		requireKind(t, evaluate(s).Heads, 2, mergewindow.Free, freeTitle(2))
	})
	t.Run("a stack layer is free only in a middle completion", func(t *testing.T) {
		unread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }
		s := capped(2, nil,
			pull(1, issueAt("ACME", 2), layerOf(5, "main"), unread),
			pull(2, issueAt("ACME", 3), layerOf(5, "b1")),
			pull(3, issueAt("ACME", 1), unread),
		)
		requireKind(t, evaluate(s).Heads, 2, mergewindow.NotJudged, "Not judged: #2 waits for changed files or CODEOWNERS data for #1")
		s.PullRequests[0].Unread, s.PullRequests[2].Unread = nil, nil
		requireKind(t, evaluate(s).Heads, 2, mergewindow.WaitsForCap, "")
		changesRequested(&s.PullRequests[2])
		requireKind(t, evaluate(s).Heads, 2, mergewindow.Free, freeTitle(2))
		s.PullRequests[0].Approvals = nil
		requireKind(t, evaluate(s).Heads, 2, mergewindow.WaitsForLayer, "")
	})
	t.Run("five possible heads exceed the completion limit", func(t *testing.T) {
		var prs []mergewindow.PullRequest
		var want []string
		for _, n := range []int{1, 2, 3, 5, 6} {
			prs = append(prs, pull(n, issueAt("ACME", n), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }))
			want = append(want, fmt.Sprintf("changed files or CODEOWNERS data for #%d", n))
		}
		prs = append(prs, pull(4, issueAt("ACME", 10)))
		s := capped(1, nil, prs...)
		_, v := verdictOf(t, evaluate(s).Heads, 4)
		if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
			t.Errorf("#4 = kind %d on %q; want Not judged on all five facts %q", v.Kind, v.Unread, want)
		}
		s.PullRequests = prs[1:]
		_, v = verdictOf(t, evaluate(s).Heads, 4)
		if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want[1:]) {
			t.Errorf("#4 with four possible heads = kind %d on %q; want Not judged on %q", v.Kind, v.Unread, want[1:])
		}
	})
	t.Run("a possible head and a rank loan jointly change who enters", func(t *testing.T) {
		unread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }
		s := capped(3, nil,
			pull(1, issueAt("ACME", 40), layerOf(5, "main")),
			pull(2, issueAt("ACME", 5), layerOf(5, "b1"), unread),
			pull(3, issueAt("ACME", 20)),
			pull(4, issueAt("ACME", 25)),
			pull(5, issueAt("ACME", 10), unread),
			pull(6, issueAt("ACME", 1)),
		)
		edge := edge{headOf(2), headOf(6)}
		_, v := verdictOf(t, evaluate(s, edge).Heads, 3)
		want := []string{"changed files or CODEOWNERS data for #2", "changed files or CODEOWNERS data for #5"}
		if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
			t.Errorf("#3 = kind %d on %q; want Not judged on %q", v.Kind, v.Unread, want)
		}
		t.Run("the combined limit counts heads and loans", func(t *testing.T) {
			bounded := s
			bounded.PullRequests = slices.Clone(s.PullRequests)
			for n := 7; n <= 9; n++ {
				bounded.PullRequests = append(bounded.PullRequests, pull(n, issueAt("ACME", n), unread))
			}
			_, v := verdictOf(t, evaluate(bounded, edge).Heads, 3)
			allFacts := []string{"changed files or CODEOWNERS data for #2", "changed files or CODEOWNERS data for #5", "changed files or CODEOWNERS data for #7", "changed files or CODEOWNERS data for #8", "changed files or CODEOWNERS data for #9"}
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, allFacts) {
				t.Errorf("#3 with four possible heads and a loan = kind %d on %q; want Not judged on %q", v.Kind, v.Unread, allFacts)
			}
			bounded.PullRequests = bounded.PullRequests[:len(bounded.PullRequests)-1]
			_, v = verdictOf(t, evaluate(bounded, edge).Heads, 3)
			if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, allFacts[:4]) {
				t.Errorf("#3 with three possible heads and a loan = kind %d on %q; want Not judged on %q", v.Kind, v.Unread, allFacts[:4])
			}
		})
		s.PullRequests[1].Unread, s.PullRequests[4].Unread = nil, nil
		changesRequested(&s.PullRequests[4])
		requireKind(t, evaluate(s, edge).Heads, 3, mergewindow.Free, freeTitle(3))
		changesRequested(&s.PullRequests[1])
		s.PullRequests[4].ChangesRequested = nil
		requireKind(t, evaluate(s, edge).Heads, 3, mergewindow.Free, freeTitle(3))
		s.PullRequests[1].ChangesRequested = nil
		requireKind(t, evaluate(s, edge).Heads, 3, mergewindow.WaitsForCap, "")
	})
}

// Under a cap, a pull request that is not ready but that every other rule frees takes a place
// only after every ready one has one, by rank, then number, and else waits: a success it held
// while a ready pull request waited would let it in the moment it turns ready, ahead of the ready
// one and past the cap.
func TestQueueCapGivesAPullRequestThatIsNotReadyOnlyAPlaceNoReadyOneTakes(t *testing.T) {
	t.Parallel()
	notReady := func(n, place int) mergewindow.PullRequest {
		return pull(n, issueAt("ACME", place), changesRequested)
	}
	full := evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3), notReady(60, 15), pull(61, issueAt("ACME", 35)))...)).Heads
	requireWait(t, full, 61, 3, 3, 0)
	requireWait(t, full, 60, 3, 3, 1)

	one := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 15), pull(61, issueAt("ACME", 35)))...)).Heads
	requireKind(t, one, 61, mergewindow.Free, freeTitle(61))
	requireWait(t, one, 60, 2, 3, 0)

	two := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 35), notReady(62, 25), pull(61, issueAt("ACME", 45)))...)).Heads
	requireKind(t, two, 61, mergewindow.Free, freeTitle(61))
	requireKind(t, two, 62, mergewindow.Free, freeTitle(62))
	requireWait(t, two, 60, 2, 4, 0)

	room := evaluate(capped(5, inQueue(1, 2), append(queuedPulls(1, 2), notReady(60, 15), pull(61, issueAt("ACME", 35)))...)).Heads
	requireKind(t, room, 60, mergewindow.Free, freeTitle(60))
	requireKind(t, room, 61, mergewindow.Free, freeTitle(61))
}

func TestQueueCapDoesNotGiveBacklogOrOldApprovalPriority(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup func(*mergewindow.PullRequest)
		first int
		next  int
	}{
		{"current approval", func(*mergewindow.PullRequest) {}, 60, 61},
		{"backlog", func(p *mergewindow.PullRequest) { p.IssueBacklog = true }, 61, 60},
		{"older approval", func(p *mergewindow.PullRequest) { p.Approvals[0].Commit = "older" }, 61, 60},
	} {
		t.Run(row.name, func(t *testing.T) {
			high := pull(60, issueAt("ACME", 15), row.setup)
			low := pull(61, issueAt("ACME", 35))
			got := evaluate(capped(1, nil, high, low)).Heads
			requireKind(t, got, row.first, mergewindow.Free, freeTitle(row.first))
			requireWait(t, got, row.next, 0, 1, 0)
		})
	}
}

func TestIneligibleHolderKeepsTheRankOfItsOwnCheck(t *testing.T) {
	t.Parallel()
	olderApproval := func(p *mergewindow.PullRequest) { p.Approvals[0].Commit = "older" }
	t.Run("shared head", func(t *testing.T) {
		high := pull(1, issueAt("ACME", 10), olderApproval)
		shared := pull(2, issueAt("ACME", 50), atHead(high.Head))
		middle := pull(3, issueAt("ACME", 30))
		got := evaluate(window(high, shared, middle), conflictEdges(high.Head, middle.Head)...).Heads
		requireHeadKind(t, got, 1, "success", mergewindow.Free, "")
		requireHeadKind(t, got, 2, "success", mergewindow.Free, "")
		requireKind(t, got, 3, mergewindow.Free, "")
	})
	for _, bottomConflict := range []bool{false, true} {
		name := "conflict with upper layer"
		if bottomConflict {
			name = "conflict with lower layer"
		}
		t.Run(name, func(t *testing.T) {
			bottom := pull(1, issueAt("ACME", 90), layerOf(7, "main"))
			top := pull(2, issueAt("ACME", 10), layerOf(7, "b1"), olderApproval)
			middle := pull(3, issueAt("ACME", 30))
			conflicted := top.Head
			if bottomConflict {
				conflicted = bottom.Head
			}
			s := window(bottom, top, middle)
			got := evaluate(s, conflictEdges(conflicted, middle.Head)...).Heads
			requireKind(t, got, 1, mergewindow.Free, "")
			requireKind(t, got, 2, mergewindow.Free, "")
			requireKind(t, got, 3, mergewindow.Free, "")
			if lending := mergewindow.StackLendingOf(s); len(lending) != 0 {
				t.Fatalf("the ineligible upper layer lent rank for holds: %+v", lending)
			}
		})
	}
}

// Two ready pull requests at one head share its check, so the head takes a place for each, and
// waits whole while fewer places are free; a lower-ranked head behind it waits too, though one
// place is free.
func TestQueueCapGivesASharedHeadAPlaceForEachReadyPullRequestAtIt(t *testing.T) {
	t.Parallel()
	shared := []mergewindow.PullRequest{pull(40, issueAt("ACME", 25)), pull(41, issueAt("ACME", 25), atHead(headOf(40))), pull(42, issueAt("ACME", 35))}
	short := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), shared...)...)).Heads
	requireWait(t, short, 40, 2, 3, 0)
	requireHeadKind(t, short, 41, "failure", mergewindow.WaitsForCap, "")
	requireWait(t, short, 42, 2, 3, 2)
	requireWaitPlaces(t, short, 40, nil, 0, 2)
	requireWaitPlaces(t, short, 41, nil, 0, 2)
	requireLine(t, short, 41, "head needs 2 places")
	requireWaitPlaces(t, short, 42, nil, 0, 1)

	room := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), shared...)...)).Heads
	requireHeadKind(t, room, 40, "success", mergewindow.Free, freeTitle(40))
	requireHeadKind(t, room, 41, "success", mergewindow.Free, "")
	requireWait(t, room, 42, 2, 4, 0)
	requireWaitPlaces(t, room, 42, nil, 2, 1)
}

// A rank not read is above none and below none in the actual allocation. A head whose own
// verdict is Not judged can still take a place in the hypothetical allocation.
func TestQueueCapNotJudgesARankNotReadOnlyWhilePlacesAreShort(t *testing.T) {
	t.Parallel()
	lower := pull(30, issueAt("ACME", 35), layerOf(7, "main"))
	upper := pull(31, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #31"}, layerOf(7, "b30"))
	other := pull(40, issueAt("ACME", 45))
	short := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads
	requireKind(t, short, 30, mergewindow.Free, freeTitle(30))
	requireKind(t, short, 40, mergewindow.WaitsForCap, "")

	room := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads
	requireKind(t, room, 30, mergewindow.Free, freeTitle(30))
	requireKind(t, room, 40, mergewindow.NotJudged, "Not judged: #40 waits for the Dispatch issue of #31")

	ample := evaluate(capped(5, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads
	requireKind(t, ample, 30, mergewindow.Free, freeTitle(30))
	requireKind(t, ample, 40, mergewindow.Free, freeTitle(40))
}

// Evaluate answers the admission list beside the verdicts: every pull request the other rules
// free, freed ones first, in the order the cap gives places while places are short, each with its
// effective rank, board rank included, its readiness, when it became ready and its reason, and
// none already in the queue.
func TestQueueCapAnswersTheRankedAdmissionList(t *testing.T) {
	t.Parallel()
	prs := append(queuedPulls(1, 2), pull(10, issueAt("ACME", 35)), pull(11, issueAt("ACME", 25)), pull(12, issueAt("ACME", 45)))
	got := evaluate(capped(3, inQueue(1, 2), prs...)).Admissions
	want := []struct {
		number int
		kind   mergewindow.VerdictKind
		reason string
	}{
		{11, mergewindow.Free, "the queue holds 2 entries and its cap is 3"},
		{10, mergewindow.WaitsForCap, "no pull request waits above it"},
		{12, mergewindow.WaitsForCap, "1 pull request waits above it"},
	}
	if len(got) != len(want) {
		t.Fatalf("admissions %+v, want %d of them", got, len(want))
	}
	for k, w := range want {
		if got[k].Number != w.number || got[k].Kind != w.kind || got[k].Head != headOf(w.number) || !strings.Contains(got[k].Reason, w.reason) {
			t.Fatalf("admission %d = %+v, want #%d kind %d at %s, its reason saying %q", k, got[k], w.number, w.kind, headOf(w.number), w.reason)
		}
	}
	if a := got[0]; !strings.Contains(a.Rank, "ACME-25 at board rank 0025") || a.Readiness != "approved at h11" || !a.Since.IsZero() {
		t.Fatalf("admission %+v, want its rank with its board rank, approved at h11, with no time recorded", a)
	}
	if slices.ContainsFunc(got, func(a mergewindow.Admission) bool { return a.Number == 1 || a.Number == 2 }) {
		t.Fatalf("admissions %+v name a pull request already in the queue", got)
	}
}

// A wait's title names nothing that moves as the queue does: as the queue grows and more pull
// requests wait above it, a waiting head keeps its title, so the evaluator patches its summary
// rather than creating a new run, which would wake its merger; the summary names the new numbers.
func TestQueueCapKeepsAWaitsTitleAsTheQueueMoves(t *testing.T) {
	t.Parallel()
	waiting := []mergewindow.PullRequest{pull(10, issueAt("ACME", 25)), pull(12, issueAt("ACME", 45))}
	before := evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3), waiting...)...)).Heads
	after := evaluate(capped(3, inQueue(1, 2, 3, 4), append(queuedPulls(1, 2, 3, 4), append(waiting, pull(11, issueAt("ACME", 35)))...)...)).Heads
	requireWait(t, before, 12, 3, 3, 1)
	requireWait(t, after, 12, 4, 3, 2)
	b, _ := verdictOf(t, before, 12)
	a, _ := verdictOf(t, after, 12)
	if b.Title != a.Title || b.Summary == a.Summary {
		t.Fatalf("#12's head went from %q / %q to %q / %q; want one title and a new summary", b.Title, b.Summary, a.Title, a.Summary)
	}
}

// A pull request whose queue place waits for a read after a move of it, and that the recorded
// queue does not name, is on its way in and may already be in the queue: it takes a place first
// and keeps its verdict, as a pull request at a queued one's head does, so a pull request ranked
// above it cannot take a place it may hold. One the recorded queue names, its move waiting for a
// read and a run published at its head, keeps that run until the read answers, and its entry in
// the record counts.
func TestQueueCapKeepsThePlaceOfAPullRequestOnItsWayIntoTheQueue(t *testing.T) {
	t.Parallel()
	moving := pull(50, issueAt("ACME", 35), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), moving, pull(51, issueAt("ACME", 25)))...))
	requireKind(t, e.Heads, 50, mergewindow.Free, freeTitle(50))
	requireWait(t, e.Heads, 51, 2, 3, 0)
	requireWaitPlaces(t, e.Heads, 51, []int{50}, 0, 1)
	if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 50 }); k < 0 || e.Admissions[k].Kind != mergewindow.Free || !strings.Contains(e.Admissions[k].Reason, "may already be in the merge queue") {
		t.Fatalf("admissions %+v, want #50 freed as one that may already be in the queue", e.Admissions)
	}

	s := capped(3, inQueue(1, 50), append(queuedPulls(1), moving, pull(51, issueAt("ACME", 25)))...)
	s.Published = []string{headOf(50)}
	recorded := evaluate(s)
	requireKind(t, recorded.Heads, 51, mergewindow.Free, freeTitle(51))
	requireKept(t, recorded, 50)
}

// A pull request with no approval is no subject of the window without the merge bot, so the cap
// gives it no place even while its queue move waits for a read and the recorded queue does not
// name it, as after GitHub queued it. Where one place is left, #10 is Not judged, naming #11's
// queue place: read as not queued, #10 passes, and read as queued, #11 fills the queue and #10
// waits. With room for #10 whatever #11's queue place reads, and with no cap, #10 passes and the
// replay tries nothing. Forty such queue places are one replayed fact, all of them queued against
// none: #10 keeps the place it has in both, and #20, below it, is Not judged, naming each.
// A queue place at #10's own head or in a lower layer of its stack is tried alone, since read as
// queued it frees #10, which waits for the cap or for its layer while the place reads as outside.
func TestQueueCapReadsTheUnreadQueuePlaceOfAPullRequestWithNoPlace(t *testing.T) {
	t.Parallel()
	subject := pull(10, issueAt("ACME", 25))
	other := func(n int, edit func(*mergewindow.PullRequest)) mergewindow.PullRequest {
		return pull(n, issueAt("ACME", n), func(p *mergewindow.PullRequest) { p.Approvals = nil }, edit)
	}
	moving := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
	replays := func(t *testing.T, s mergewindow.Snapshot, want ...string) {
		t.Helper()
		if got := mergewindow.ReplayedFacts(s, answer(s), 10); !slices.Equal(got, want) {
			t.Fatalf("the replay for #10 tries %q, want %q", got, want)
		}
	}
	t.Run("one place left", func(t *testing.T) {
		s := capped(1, nil, subject, other(11, moving))
		requireKind(t, evaluate(s).Heads, 10, mergewindow.NotJudged, "Not judged: #10 waits for the queue of #11")
		replays(t, s, "the queue of #11")
	})
	t.Run("read as not queued", func(t *testing.T) {
		requireKind(t, evaluate(capped(1, nil, subject, other(11, func(*mergewindow.PullRequest) {}))).Heads, 10, mergewindow.Free, freeTitle(10))
	})
	t.Run("read as queued", func(t *testing.T) {
		requireWait(t, evaluate(capped(1, inQueue(11), subject, other(11, queued))).Heads, 10, 1, 1, 0)
	})
	t.Run("room for every reading", func(t *testing.T) {
		s := capped(2, nil, subject, other(11, moving))
		requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
		replays(t, s)
	})
	t.Run("no cap", func(t *testing.T) {
		s := window(subject, other(11, moving))
		requireKind(t, evaluate(s).Heads, 10, mergewindow.Free, freeTitle(10))
		replays(t, s)
	})
	t.Run("forty unread queue places", func(t *testing.T) {
		prs := []mergewindow.PullRequest{subject, pull(20, issueAt("ACME", 45))}
		var want []string
		for n := 31; n <= 70; n++ {
			prs = append(prs, other(n, moving))
			want = append(want, fmt.Sprintf("the queue of #%d", n))
		}
		s := capped(41, nil, prs...)
		e := evaluate(s)
		requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
		if _, v := verdictOf(t, e.Heads, 20); v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) {
			t.Fatalf("#20 = kind %d on %q; want Not judged on the queue places of #31 to #70", v.Kind, v.Unread)
		}
		replays(t, s, "the queue of #31")
	})
	unread := func(t *testing.T, s mergewindow.Snapshot, want string) {
		t.Helper()
		if _, v := verdictOf(t, evaluate(s).Heads, 10); v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, []string{want}) {
			t.Fatalf("#10 = kind %d on %q; want Not judged on %s", v.Kind, v.Unread, want)
		}
		replays(t, s, want)
	}
	kind := func(t *testing.T, s mergewindow.Snapshot, want mergewindow.VerdictKind) {
		t.Helper()
		if _, v := verdictOf(t, evaluate(s).Heads, 10); v.Kind != want {
			t.Fatalf("#10 = kind %d on %q; want kind %d", v.Kind, v.Unread, want)
		}
	}
	t.Run("a place at its own head", func(t *testing.T) {
		shared := func(edit func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return other(30, func(p *mergewindow.PullRequest) { atHead(headOf(10))(p); edit(p) })
		}
		unread(t, capped(1, nil, subject, pull(11, issueAt("ACME", 10)), shared(moving)), "the queue of #30")
		kind(t, capped(1, nil, subject, pull(11, issueAt("ACME", 10)), shared(func(*mergewindow.PullRequest) {})), mergewindow.WaitsForCap)
		entries := []mergewindow.QueueEntry{{Number: 30, Head: headOf(10), Position: 1}}
		kind(t, capped(1, entries, subject, pull(11, issueAt("ACME", 10)), shared(queued)), mergewindow.Free)
	})
	t.Run("a place in a lower layer", func(t *testing.T) {
		top := pull(10, issueAt("ACME", 20), layerOf(9, "b30"))
		lower := func(edit func(*mergewindow.PullRequest)) mergewindow.PullRequest {
			return other(30, func(p *mergewindow.PullRequest) { layerOf(9, "main")(p); edit(p) })
		}
		unread(t, capped(2, nil, top, lower(moving)), "the queue of #30")
		kind(t, capped(2, nil, top, lower(func(*mergewindow.PullRequest) {})), mergewindow.WaitsForLayer)
		kind(t, capped(2, inQueue(30), top, lower(queued)), mergewindow.Free)
	})
}

// A pull request at a queued one's head takes a place first, so another head waits even though
// the recorded queue is below its cap. The wait names that charged pull request, not the queued one.
func TestQueueCapNamesThePlaceTakenAtAQueuedHead(t *testing.T) {
	t.Parallel()
	shared := pull(5, issueAt("ACME", 35), atHead(headOf(1)))
	prs := append(queuedPulls(1, 2), shared, pull(10, issueAt("ACME", 25)))
	e := evaluate(capped(3, inQueue(1, 2), prs...))
	requireHeadKind(t, e.Heads, 1, "success", mergewindow.Queued, queuedTitle(1))
	requireKind(t, e.Heads, 2, mergewindow.Queued, queuedTitle(2))
	requireHeadKind(t, e.Heads, 5, "success", mergewindow.Free, queuedTitle(1))
	requireWait(t, e.Heads, 10, 2, 3, 0)
	requireWaitPlaces(t, e.Heads, 10, []int{5}, 0, 1)
	if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 5 }); k < 0 || e.Admissions[k].Kind != mergewindow.Free ||
		!strings.Contains(e.Admissions[k].Reason, "shares its head with #1, in the merge queue") {
		t.Fatalf("admissions %+v, want #5 freed at queued #1's head", e.Admissions)
	}
}

func TestQueuedSiblingDoesNotAdmitAStagedHeadWithPendingConflicts(t *testing.T) {
	t.Parallel()
	shared := pull(5, issueAt("ACME", 35), atHead(headOf(1)))
	s := capped(3, inQueue(1), append(queuedPulls(1), shared, pull(6, issueAt("ACME", 45)))...)
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 5, Head: headOf(1)}, {Number: 6, Head: headOf(6)}}}
	answers := answer(s)
	missing := mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(6)}
	clear, found := answers[missing]
	if !found {
		t.Fatal("the fixture did not ask the staged member's conflict question")
	}
	delete(answers, missing)
	e := mergewindow.Evaluate(s, answers)
	h, v := verdictOf(t, e.Heads, 5)
	if h.Conclusion != "success" || v.Kind != mergewindow.NotJudged || !v.ConflictReadPending {
		t.Fatalf("queued sibling changed pending verdict or lost its successful check: %+v", h)
	}
	admitted := func(e mergewindow.Evaluation) bool {
		return slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
			return a.Number == 5 && a.Kind == mergewindow.Free
		})
	}
	if admitted(e) {
		t.Fatalf("pending staged pull request got Free admission from its queued sibling: %+v", e.Admissions)
	}
	answers[missing] = clear
	if ready := mergewindow.Evaluate(s, answers); !admitted(ready) {
		t.Fatalf("clean staged pull request no longer gets an admission: %+v", ready.Admissions)
	}
}

// requireKept fails the test unless the head of #n is kept as it was published, nothing posted
// there, and #n is neither freed nor given a wait by the cap: no admission names it.
func requireKept(t *testing.T, e mergewindow.Evaluation, n int) {
	t.Helper()
	v, p := verdictOf(t, e.Heads, n)
	if !v.Kept || p.Kind == mergewindow.WaitsForCap || p.Kind == mergewindow.WaitsForLayer {
		t.Fatalf("#%d's head = %+v, #%d %+v; want the head kept as published and no wait for the cap or a layer", n, v, n, p)
	}
	if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == n }) {
		t.Fatalf("admissions %+v name #%d, which the cap does not judge while its move waits for a read", e.Admissions, n)
	}
}

// keeping is the window of moved #3 with the record's three entries under a cap of limit, a run
// published at #3's head, beside #10 at place 15 and #11 at place 65.
func keeping(limit int, moved mergewindow.PullRequest) mergewindow.Snapshot {
	s := capped(limit, inQueue(1, 2, 3), append(queuedPulls(1, 2), moved, pull(10, issueAt("ACME", 15)), pull(11, issueAt("ACME", 65)))...)
	s.Published = []string{headOf(3)}
	return s
}

// A pull request the recorded queue names, with a queue move that waits for a read and a run
// published at its head, keeps that run until the queue read answers, whatever the move was: a
// dequeue or an ejection (its facts still say queued), a late delivery of an enqueue the read
// already found, or a re-enqueue after a push (its facts no longer say queued). It is neither
// freed nor given a wait for the cap, so it gets no success ahead of its rank and no failure while
// it may be in the queue, and it counts against the cap as the record says: with the record's
// three entries under a cap of 4, the one free place goes to #10, and #11 waits with no pull
// request above it. In a repository with no cap, its head is not kept.
func TestQueueCapKeepsTheRunOfAPullRequestTheRecordNamesWhileItsMoveWaitsForARead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{{"its facts still say queued", true}, {"its facts no longer say queued", false}} {
		t.Run(row.name, func(t *testing.T) {
			moved := pull(3, issueAt("ACME", 45), func(p *mergewindow.PullRequest) {
				p.Queued, p.Unread = row.queued, []string{mergewindow.UnreadQueue}
			})
			e := evaluate(keeping(4, moved))
			requireKept(t, e, 3)
			requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
			requireWait(t, e.Heads, 11, 3, 4, 0)

			full := evaluate(keeping(3, moved))
			requireKept(t, full, 3)
			requireWait(t, full.Heads, 10, 3, 3, 0)

			uncapped := evaluate(keeping(0, moved)).Heads
			if v, _ := verdictOf(t, uncapped, 3); v.Kept {
				t.Fatalf("with no cap, #3's head = %+v; want it judged as before, not kept", v)
			}
		})
	}
}

// The keep is only against the cap: a head keeps its published run only where a run is
// published there, its own verdict is one the cap alone decides, and the queue record and
// GitHub's facts are read. Otherwise the head gets the window's own verdict: a conflict holds the
// dequeued #3 (Held by #10); at a head pushed since, with no run published there, the cap judges
// it and it waits behind #10; with the queue record or GitHub not read, it is Not judged.
func TestQueueCapKeepsARunOnlyWhereTheCapAloneDecides(t *testing.T) {
	t.Parallel()
	moved := pull(3, issueAt("ACME", 45), func(p *mergewindow.PullRequest) {
		p.Queued, p.Unread = true, []string{mergewindow.UnreadQueue}
	})
	notKept := func(t *testing.T, e mergewindow.Evaluation) {
		t.Helper()
		if v, _ := verdictOf(t, e.Heads, 3); v.Kept {
			t.Fatalf("#3's head = %+v; want it given the window's own verdict, not kept", v)
		}
	}
	t.Run("a conflict holds it", func(t *testing.T) {
		e := evaluate(keeping(4, moved), edge{headOf(3), headOf(10)})
		notKept(t, e)
		requireKind(t, e.Heads, 3, mergewindow.Held, "Held by #10", 10)
	})
	t.Run("no run is published at its head", func(t *testing.T) {
		s := keeping(4, moved)
		s.Published = nil
		e := evaluate(s)
		notKept(t, e)
		requireKind(t, e.Heads, 10, mergewindow.Free, freeTitle(10))
		requireWait(t, e.Heads, 3, 3, 4, 0)
	})
	t.Run("the queue record is not read", func(t *testing.T) {
		s := keeping(4, moved)
		s.QueueUnread = "the merge queue of acme/widgets"
		e := evaluate(s)
		notKept(t, e)
		requireKind(t, e.Heads, 3, mergewindow.NotJudged, "Not judged: #3 waits for the merge queue of acme/widgets")
	})
	t.Run("GitHub is not read", func(t *testing.T) {
		s := keeping(4, moved)
		s.Unread = "GitHub not read since 2026-12-05T12:00:00Z"
		e := evaluate(s)
		notKept(t, e)
		requireKind(t, e.Heads, 3, mergewindow.NotJudged, "")
	})
}

// A lower layer the recorded queue names, its queue move waiting for a read and a run published at
// its head, keeps that run and counts against the cap as the record says, so for the layers above
// it, it is settled as a layer in the queue is: a ready top layer is freed while that layer's queue
// place is unread as it is once the place is read, and the read that answers it posts no new run
// that would wake a merger.
func TestQueueCapFreesALayerAboveALowerLayerKeptAsRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread []string
	}{{"its queue place unread", []string{mergewindow.UnreadQueue}}, {"its queue place read", nil}} {
		t.Run(row.name, func(t *testing.T) {
			bottom := pull(30, issueAt("ACME", 35), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Queued, p.Unread = true, row.unread })
			top := pull(31, issueAt("ACME", 35), layerOf(7, "b30"))
			s := capped(3, inQueue(1, 30), append(queuedPulls(1), bottom, top)...)
			s.Published = []string{headOf(30)}
			e := evaluate(s)
			requireKind(t, e.Heads, 31, mergewindow.Free, freeTitle(31))
			if row.unread != nil {
				requireKept(t, e, 30)
			} else {
				requireKind(t, e.Heads, 30, mergewindow.Queued, queuedTitle(30))
			}
		})
	}
}

// A moving head keeps its reservation, but an unread rank cannot authorize
// a new success for another member of that head.
func TestQueueCapChargesAPullRequestAtAMovingHeadByItsOwnVerdict(t *testing.T) {
	t.Parallel()
	moving := pull(50, issueAt("ACME", 35), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
	unread := pull(52, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #52"}, atHead(headOf(50)))
	e := evaluate(capped(4, inQueue(1, 2), append(queuedPulls(1, 2), moving, unread, pull(51, issueAt("ACME", 25)))...))
	requireHeadKind(t, e.Heads, 52, "action_required", mergewindow.NotJudged, "Not judged: #52 waits for its Dispatch issue")
	requireKind(t, e.Heads, 51, mergewindow.WaitsForCap, "")
	if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 52 && a.Kind == mergewindow.Free }) {
		t.Fatalf("admissions %+v log #52 free despite its unread rank", e.Admissions)
	}
	if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 50 }); k < 0 || e.Admissions[k].Kind != mergewindow.NotJudged ||
		!strings.Contains(e.Admissions[k].Reason, "may already be in the merge queue") {
		t.Fatalf("admissions %+v, want #50 logged Not judged as one that may already be in the merge queue", e.Admissions)
	}
	room := capped(5, inQueue(1, 2), append(queuedPulls(1, 2), moving, unread, pull(51, issueAt("ACME", 25)))...)
	requireKind(t, evaluate(room).Heads, 51, mergewindow.Free, freeTitle(51))
}

// requireBelow fails the test unless #n waits for #below, a layer under it that is neither queued
// nor freed, and not for the cap: its verdict carries that layer and no wait for the cap, its title
// names that layer alone, stable as the queue moves, and its line names the layer and that #n
// cannot enter the queue before it, and names no queue length, cap or count above, so it never
// moves as the queue does.
func requireBelow(t *testing.T, verdicts []mergewindow.HeadVerdict, n, below int) {
	t.Helper()
	requireHeadKind(t, verdicts, n, "failure", mergewindow.WaitsForLayer, fmt.Sprintf("Waiting for #%d, a layer below it, to enter first", below))
	requireLine(t, verdicts, n, fmt.Sprintf("waits for #%d, a layer below it, to enter first", below), "cannot enter the merge queue before that layer")
	_, v := verdictOf(t, verdicts, n)
	if v.LowerLayer != below || !reflect.DeepEqual(v.Wait, mergewindow.CapWait{}) {
		t.Fatalf("#%d waits for layer #%d on %+v, want layer #%d and no wait for the cap", n, v.LowerLayer, v.Wait, below)
	}
	for _, word := range []string{"queue holds", "cap"} {
		if strings.Contains(v.Line, word) {
			t.Fatalf("#%d's line %q says %q: a wait for a layer below it names nothing of the queue cap", n, v.Line, word)
		}
	}
}

// A layer of a stack enters the queue only after every layer below it, so the cap never frees an
// upper layer while a lower layer of its landing run is neither queued nor freed in the same pass.
// Where the lower layer cannot be freed at all, here one with no approval, the upper layer waits
// for that layer, not for the cap, holds no place and stops no one: the place goes to the next
// pull request, and the upper layer's admission names the layer and no queue cap. In a repository
// with no cap, the upper layer is freed.
func TestQueueCapNeverFreesAnUpperLayerWhoseLowerLayerCannotEnter(t *testing.T) {
	t.Parallel()
	lower := pull(30, issueAt("ACME", 35), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Approvals = nil })
	upper := pull(31, issueAt("ACME", 25), layerOf(7, "b30"))
	other := pull(40, issueAt("ACME", 45))
	for _, limit := range []int{3, 5} {
		e := evaluate(capped(limit, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...))
		requireBelow(t, e.Heads, 31, 30)
		requireKind(t, e.Heads, 40, mergewindow.Free, freeTitle(40))
		if k := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 31 }); k < 0 || e.Admissions[k].Kind != mergewindow.WaitsForLayer ||
			!strings.HasPrefix(e.Admissions[k].Reason, "waits for #30, a layer below it, to enter first") || strings.Contains(e.Admissions[k].Reason, "queue cap") {
			t.Fatalf("at a cap of %d, admissions %+v; want #31 waiting for #30, its reason starting \"waits for #30, a layer below it, to enter first\" and naming no queue cap", limit, e.Admissions)
		}
	}
	requireKind(t, evaluate(capped(0, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, other)...)).Heads, 31, mergewindow.Free, freeTitle(31))
}

// A stack whose bottom layer is not ready while its top is ready takes places only after every
// ready pull request has one: the bottom cannot enter before it is ready, and the top cannot
// enter before the bottom. The bottom then takes a place left over, and the top one more. While
// the bottom waits, the top's wait names the bottom, so the log shows why a ready top waits.
func TestQueueCapPlacesAStackWhoseBottomIsNotReadyAfterEveryReadyPullRequest(t *testing.T) {
	t.Parallel()
	bottom := pull(30, issueAt("ACME", 35), layerOf(7, "main"), changesRequested)
	top := pull(31, issueAt("ACME", 35), layerOf(7, "b30"))
	other := pull(40, issueAt("ACME", 45))
	prs := append(queuedPulls(1, 2), bottom, top, other)
	one := evaluate(capped(3, inQueue(1, 2), prs...)).Heads
	requireKind(t, one, 40, mergewindow.Free, freeTitle(40))
	requireWait(t, one, 30, 2, 3, 0)
	requireBelow(t, one, 31, 30)
	two := evaluate(capped(4, inQueue(1, 2), prs...)).Heads
	requireKind(t, two, 40, mergewindow.Free, freeTitle(40))
	requireKind(t, two, 30, mergewindow.Free, freeTitle(30))
	requireWait(t, two, 31, 2, 4, 0)
	three := evaluate(capped(5, inQueue(1, 2), prs...)).Heads
	for _, n := range []int{30, 31, 40} {
		requireKind(t, three, n, mergewindow.Free, freeTitle(n))
	}
}

// The count of pull requests that wait above one that waits for the cap leaves out a layer that
// waits for a lower layer that cannot be freed at all, here one with no approval: that layer does
// not wait for the cap and does not take the next place. With one free place, the ready top layer
// #31, at place 15, waits for #30, #40, at place 45, takes the place, and #41, at place 55, waits
// with no pull request above it.
func TestQueueCapCountsNoLayerAboveAWaitWhoseLowerLayerCannotEnter(t *testing.T) {
	t.Parallel()
	lower := pull(30, issueAt("ACME", 35), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Approvals = nil })
	upper := pull(31, issueAt("ACME", 15), layerOf(7, "b30"))
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), lower, upper, pull(40, issueAt("ACME", 45)), pull(41, issueAt("ACME", 55)))...))
	requireBelow(t, e.Heads, 31, 30)
	requireKind(t, e.Heads, 40, mergewindow.Free, freeTitle(40))
	requireWait(t, e.Heads, 41, 2, 3, 0)
}

// After the line stops, a layer whose lower layer cannot be freed at all is left out of the count
// too: #50, at place 25, takes the one free place, #51, at place 35, waits for the cap, the top
// layer #31, at place 36, waits for #30, which has no approval, and #41, at place 55, waits with
// #51 alone above it.
func TestQueueCapCountsNoLayerAfterTheStopWhoseLowerLayerCannotEnter(t *testing.T) {
	t.Parallel()
	lower := pull(30, issueAt("ACME", 35), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Approvals = nil })
	upper := pull(31, issueAt("ACME", 36), layerOf(7, "b30"))
	prs := append(queuedPulls(1, 2), pull(50, issueAt("ACME", 25)), pull(51, issueAt("ACME", 35)), lower, upper, pull(41, issueAt("ACME", 55)))
	e := evaluate(capped(3, inQueue(1, 2), prs...))
	requireKind(t, e.Heads, 50, mergewindow.Free, freeTitle(50))
	requireWait(t, e.Heads, 51, 2, 3, 0)
	requireBelow(t, e.Heads, 31, 30)
	requireWait(t, e.Heads, 41, 2, 3, 1)
}

// A layer whose lower layer itself waits for the cap still counts above a later wait for the cap,
// since it takes a place right after that layer: #50, at place 25, takes the one free place, the
// stack's bottom #30 waits for the cap, its top #31 waits for #30, the top layer #61, at place 45,
// waits for #60, which has no approval, and #41, at place 55, waits with #30 and #31 above it,
// not #61.
func TestQueueCapCountsALayerAboveAWaitWhoseLowerLayerWaitsForTheCap(t *testing.T) {
	t.Parallel()
	bottom := pull(30, issueAt("ACME", 35), layerOf(7, "main"))
	top := pull(31, issueAt("ACME", 35), layerOf(7, "b30"))
	unapproved := pull(60, issueAt("ACME", 45), layerOf(8, "main"), func(p *mergewindow.PullRequest) { p.Approvals = nil })
	blocked := pull(61, issueAt("ACME", 45), layerOf(8, "b60"))
	prs := append(queuedPulls(1, 2), pull(50, issueAt("ACME", 25)), bottom, top, unapproved, blocked, pull(41, issueAt("ACME", 55)))
	e := evaluate(capped(3, inQueue(1, 2), prs...))
	requireKind(t, e.Heads, 50, mergewindow.Free, freeTitle(50))
	requireWait(t, e.Heads, 30, 2, 3, 0)
	requireBelow(t, e.Heads, 31, 30)
	requireBelow(t, e.Heads, 61, 60)
	requireWait(t, e.Heads, 41, 2, 3, 2)
}

// A head that takes more places than the cap, here two pull requests at one head under a cap of
// 1, is freed when it is first in the cap's order and the queue is empty, so it stops the line no
// longer than any head that does not fit; behind a pull request that takes the one place, it
// waits.
func TestQueueCapFreesAHeadLargerThanTheCapFirstIntoAnEmptyQueue(t *testing.T) {
	t.Parallel()
	shared := []mergewindow.PullRequest{pull(40, issueAt("ACME", 25)), pull(41, issueAt("ACME", 25), atHead(headOf(40))), pull(42, issueAt("ACME", 35))}
	empty := evaluate(capped(1, nil, shared...)).Heads
	requireHeadKind(t, empty, 40, "success", mergewindow.Free, freeTitle(40))
	requireHeadKind(t, empty, 41, "success", mergewindow.Free, "")
	requireWait(t, empty, 42, 0, 1, 0)

	full := evaluate(capped(1, inQueue(1), append(queuedPulls(1), shared...)...)).Heads
	requireWait(t, full, 40, 1, 1, 0)
	requireWait(t, full, 42, 1, 1, 2)

	behind := evaluate(capped(1, nil, append(shared, pull(39, issueAt("ACME", 15)))...)).Heads
	requireKind(t, behind, 39, mergewindow.Free, freeTitle(39))
	requireWait(t, behind, 40, 0, 1, 0)
}

// A pass judges a snapshot again only when what its verdicts read changed: under a cap, the
// queue's length and the numbers its entries name; with no cap, nothing of the queue. A change of
// an entry's state, position, merge group or held mark alone, or of the queue of a repository with
// no cap, leaves the fingerprint as it was.
func TestQueueCapFingerprintHashesOnlyTheQueueFactsAVerdictReads(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 3} {
		s := capped(limit, inQueue(1, 2), queuedPulls(1, 2)...)
		moved := capped(limit, inQueue(1, 2), queuedPulls(1, 2)...)
		moved.Queue[0].State, moved.Queue[0].Position, moved.Queue[0].Group, moved.Queue[1].AgainstHeld = "AWAITING_CHECKS", 5, "g1", true
		if mergewindow.FingerprintOf("build", s) != mergewindow.FingerprintOf("build", moved) {
			t.Fatalf("at a cap of %d, a change of an entry's state, position, group and held mark moved the fingerprint", limit)
		}
	}
	longer, other := capped(3, inQueue(1, 2, 99), queuedPulls(1, 2)...), capped(3, inQueue(1, 3), queuedPulls(1, 2)...)
	for _, changed := range []mergewindow.Snapshot{longer, other} {
		if mergewindow.FingerprintOf("build", capped(3, inQueue(1, 2), queuedPulls(1, 2)...)) == mergewindow.FingerprintOf("build", changed) {
			t.Fatalf("under a cap, the queue %+v kept the fingerprint of the queue of #1 and #2", changed.Queue)
		}
	}
	uncapped := capped(0, inQueue(1, 2, 99), queuedPulls(1, 2)...)
	uncapped.QueueUnread = "the merge queue of acme/widgets"
	if mergewindow.FingerprintOf("build", capped(0, inQueue(1, 2), queuedPulls(1, 2)...)) != mergewindow.FingerprintOf("build", uncapped) {
		t.Fatal("with no cap, a change of the queue moved the fingerprint")
	}
}

// Each admission's line in the pass's log carries its verdict, its effective rank with its board
// rank, its readiness, when it became ready and its reason, so the log alone shows whether a
// higher-ranked ready pull request waited for the cap while another was freed.
func TestQueueCapLogsEachAdmissionWithItsRankReadinessAndReason(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	e := evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(10, issueAt("ACME", 36)), pull(11, issueAt("ACME", 25), approvedAt(nine)))...))
	lines := mergewindow.AdmissionLog(e.Admissions)
	if len(lines) != 2 {
		t.Fatalf("logged %q, want two admissions", lines)
	}
	for k, want := range [][]string{
		{"#11 free", "rank ACME-25 at board rank 0025 made 0001-01-01T00:00:00Z", "approved at h11", "ready since 2026-12-05T09:00:00Z", "a free place goes to it at its rank"},
		{"#10 waits", "rank ACME-36 at board rank 0036 made 0001-01-01T00:00:00Z", "approved at h10", "ready since unknown", "no pull request waits above it"},
	} {
		for _, said := range want {
			if !strings.Contains(lines[k], said) {
				t.Fatalf("logged admission %q does not say %q", lines[k], said)
			}
		}
	}
}
