package mergewindow_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func checksReadAtOlderHead(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks.Commit = "h0" }

func rulesUnread(p *mergewindow.PullRequest) { p.GitHubReadiness.Rules = nil }

func answeredConflicting(p *mergewindow.PullRequest) {
	p.GitHubReadiness.Conflict = mergewindow.MergeableConflicting
}

// TestANotJudgedCheckSaysWhyItNamesAnotherPullRequest: #1's change conflicts with #2, which ranks
// ahead of it and whose required checks GitHub reported only at an older head, so the window
// judges #1 Not judged on #2's checks. The title and the line say that the window cannot tell
// whether #2 holds #1. Without that, both name a fact of #2 and no relation, and a reader of #1
// takes it for a fault of #1's own.
//
// Two controls, each a pull request Not judged on a fact that decides no hold. One is its own
// stack. The other is the queue cap: with one place, #2 is Not judged on the required checks of
// #1, which decide whether #1 takes the place, not whether #1 holds #2. Both keep the words they
// had.
func TestANotJudgedCheckSaysWhyItNamesAnotherPullRequest(t *testing.T) {
	t.Parallel()
	const asked = "is not judged: the window cannot tell whether #2 holds it."
	t.Run("the checks of a pull request that ranks ahead of it", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30)),
			pull(2, issueAt("ACME", 20), checksReadAtOlderHead),
		)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
		if v.Kind != mergewindow.NotJudged || len(v.Unread) != 1 || v.Unread[0] != "the required checks of #2" {
			t.Fatalf("#1 = kind %v on %q, want Not judged on the required checks of #2", v.Kind, v.Unread)
		}
		if want := "Not judged: #1 waits for whether #2 holds it; the required checks of #2"; h.Title != want {
			t.Fatalf("#1's head title = %q, want %q", h.Title, want)
		}
		if !strings.Contains(v.Line, asked) {
			t.Fatalf("#1's line = %q, want it to hold %q", v.Line, asked)
		}
	})
	t.Run("its own fact alone", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30), func(p *mergewindow.PullRequest) { p.BaseRef, p.StackKnown = "feature", false }),
			pull(2, issueAt("ACME", 20)),
		)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
		if v.Kind != mergewindow.NotJudged || len(v.Unread) == 0 || v.Unread[0] != "the stack of #1" {
			t.Fatalf("#1 = kind %v on %q, want Not judged on its own stack first", v.Kind, v.Unread)
		}
		if h.Title != "Not judged: #1 waits for its stack" || strings.Contains(v.Line, "cannot tell whether") {
			t.Fatalf("#1's title = %q and line = %q, want neither to name another pull request", h.Title, v.Line)
		}
	})
	t.Run("a fact that decides a queue place", func(t *testing.T) {
		t.Parallel()
		s := capped(1, nil,
			pull(1, issueAt("ACME", 5), unreadChecks),
			pull(2, issueAt("ACME", 10)),
		)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s)).Heads, 2)
		if v.Kind != mergewindow.NotJudged {
			t.Fatalf("#2 = kind %v on %q, want Not judged on the required checks of #1", v.Kind, v.Unread)
		}
		if h.Title != "Not judged: #2 waits for the required checks of #1" || strings.Contains(v.Line, "cannot tell whether") {
			t.Fatalf("#2's title = %q and line = %q, want neither to say #1 may hold it: with two places #2 is free", h.Title, v.Line)
		}
	})
	t.Run("a fact that decides the rank of a pull request that conflicts with it", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30)),
			pull(2, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2", LinkUnread: true}),
		)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
		if v.Kind != mergewindow.NotJudged || !strings.Contains(h.Title, "the Dispatch issue of #2") {
			t.Fatalf("#1 = kind %v, title %q; want Not judged on the Dispatch issue of #2", v.Kind, h.Title)
		}
		if want := "Not judged: #1 waits for whether #2 holds it; the Dispatch issue of #2"; h.Title != want {
			t.Fatalf("#1's title = %q, want %q: an unread rank decides whether #2 outranks #1 and holds it", h.Title, want)
		}
	})
	t.Run("a fact another pull request at the same head brought", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30)),
			pull(2, issueAt("ACME", 40), atHead(headOf(1)), func(p *mergewindow.PullRequest) { p.HeadRef = "b1" }),
			pull(3, issueAt("ACME", 20), checksReadAtOlderHead),
		)
		heads := mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(3)})).Heads
		lines := 0
		for _, n := range []int{1, 2} {
			h, v := verdictOf(t, heads, n)
			if v.Kind != mergewindow.NotJudged {
				t.Fatalf("#%d = kind %v on %q, want Not judged on the required checks of #3", n, v.Kind, v.Unread)
			}
			if want := "Not judged: #1 waits for whether #3 holds it; the required checks of #3"; h.Title != want {
				t.Fatalf("the title of the head #%d shares = %q, want %q", n, h.Title, want)
			}
			if strings.Contains(v.Line, "cannot tell whether #3 holds it") {
				lines++
			} else if strings.Contains(v.Line, "cannot tell whether") {
				t.Fatalf("#%d's line = %q, want it to name #3 or no pull request at all", n, v.Line)
			}
		}
		if lines == 0 {
			t.Fatalf("neither member's line named #3, want the member whose judgement asked about #3 to name it")
		}
	})
	t.Run("a number in the text of a fact", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30)),
			pull(2, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2, which #9 names", LinkUnread: true}),
			pull(9, issueAt("ACME", 40)),
		)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
		if v.Kind != mergewindow.NotJudged || len(v.Unread) != 1 || v.Unread[0] != "the Dispatch issue of #2, which #9 names" {
			t.Fatalf("#1 = kind %v on %q, want Not judged on the Dispatch issue of #2", v.Kind, v.Unread)
		}
		if want := "Not judged: #1 waits for whether #2 holds it; the Dispatch issue of #2, which #9 names"; h.Title != want {
			t.Fatalf("#1's title = %q, want %q: #9 is text inside the fact here, and #9 itself holds nothing", h.Title, want)
		}
	})
}

// TestARefusedPullRequestGetsNoWaitForAPeerRead: the only fact #1 is not judged on is the required
// checks of #2, which conflicts with it, ranks ahead and pushed a head GitHub has not reported
// those checks at. A ready #1 waits for that read. A refusal that Dispatch read gets no wait for
// the peer's read: GitHub reports that #1 conflicts with its base, a required check of #1's own
// failed, or the merge bot excluded #1's head, and the label follows the refusal. The control of
// the last is #1 that the merge bot takes, which waits: the bot's answer of #1 stands, and only its
// exclusion of #1's head refuses #1. The bot takes #2 in both, so #2's checks stay the one fact.
func TestARefusedPullRequestGetsNoWaitForAPeerRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		change   func(*mergewindow.PullRequest)
		bot      bool
		excluded bool
		wait     bool
	}{
		{"ready", func(*mergewindow.PullRequest) {}, false, false, true},
		{"GitHub reports a conflict with its base", answeredConflicting, false, false, false},
		{"its own required check failed", failedChecks, false, false, false},
		{"the merge bot takes it", func(*mergewindow.PullRequest) {}, true, false, true},
		{"the merge bot excluded its head", func(*mergewindow.PullRequest) {}, true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30), row.change),
				pull(2, issueAt("ACME", 20), checksReadAtOlderHead),
			)
			if row.bot {
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}}
				if row.excluded {
					s.Bot.Excluded = []mergewindow.HeadRef{{Number: 1, Head: headOf(1)}}
				}
			}
			a := answer(s, edge{headOf(1), headOf(2)})
			_, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			if v.Kind != mergewindow.NotJudged || len(v.Unread) != 1 || v.Unread[0] != "the required checks of #2" {
				t.Fatalf("#1 = kind %v on %q, want Not judged on the required checks of #2", v.Kind, v.Unread)
			}
			if got := mergewindow.PeerReadDeferred(s, a)[1]; got != row.wait {
				t.Errorf("#1 waits for the peer read = %v, want %v", got, row.wait)
			}
		})
	}
}

// TestTheDecisionJournalRecordsTheJudgementOfARelabelledRun: #2's own change conflicts with main,
// and peer #3, which conflicts with #1's change below it, owes the read of its Dispatch issue.
// The window judges #2 Not judged on that unread fact and the check publishes it as a conflict
// with main, so the decision journal records the judgement, not the published verdict.
//
// The control reads #3 below #1: the window then judges #2 a conflict with main itself and the
// journal records free, as it did before this change. A journal that recorded the published
// verdict would record free in both rows, and one that recorded unread in both would fail the
// control.
func TestTheDecisionJournalRecordsTheJudgementOfARelabelledRun(t *testing.T) {
	t.Parallel()
	build := func(peerRank mergewindow.DeliveryRank) (mergewindow.Snapshot, mergewindow.Answers) {
		s := window(
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 30), layerOf(5, "b1")),
			pull(3, peerRank),
			pull(9, issueAt("ACME", 5)),
		)
		a := answer(s, edge{headOf(1), headOf(3)})
		for key, given := range a {
			if key.Below == headOf(1) && key.Head == headOf(2) {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				a[key] = given
			}
		}
		return s, a
	}
	for _, row := range []struct {
		name       string
		peer       mergewindow.DeliveryRank
		journal    string
		lower      mergewindow.VerdictKind
		conclusion string
	}{
		{"#3's Dispatch issue is unread: #2 is judged Not judged and journalled unread",
			mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3", LinkUnread: true},
			"unread", mergewindow.NotJudged, "action_required"},
		{"#3 is read below #1: #2 is judged a conflict with main and journalled free",
			issueAt("ACME", 50), "free", mergewindow.Free, "success"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, a := build(row.peer)
			e := mergewindow.Evaluate(s, a)
			head, v := verdictOf(t, e.Heads, 2)
			if v.Kind != mergewindow.ConflictsWithBase {
				t.Fatalf("published #2 = kind %v on %q; want a conflict with main in both rows", v.Kind, v.Unread)
			}
			if head.Conclusion != row.conclusion {
				t.Fatalf("published #2 = %s, want %s with its %s journal verdict", head.Conclusion, row.conclusion, row.journal)
			}
			if _, v := verdictOf(t, e.Heads, 1); v.Kind != row.lower {
				t.Fatalf("#1 = kind %v; want %v, which makes #2's judgement what this row tests", v.Kind, row.lower)
			}
			if got := mergewindow.JournalVerdicts(s, e); got[2] != row.journal {
				t.Fatalf("the journal of #2 = %q; want %q (every row: %+v)", got[2], row.journal, got)
			}
		})
	}
}

// TestANotJudgedCheckNamesNoPullRequestAReadCannotMakeReady: the clause claims that a read this
// pass owes could make the named pull request a holder. Peers that no read can make ready
// must stay unnamed, and each row has the same peer without its refusal as its control, which
// must be named in the same run.
//
//   - GitHub answered a refusal of #2 at its current head and base, while the effective rules of
//     #2's base are unread: a conflict, a required review, or changes requested. Reading those
//     rules never clears the refusal, so #2 holds nothing and the window does not ask about it.
//     Where GitHub's facts of #2 were read only at an older head, the refusal may be of that
//     head, so #2 is named: a read at its head can clear it.
//   - #2 is a draft, while its required checks are unread. A draft the queue does not hold
//     never lands, so it holds nothing.
//   - #2's head branch is in a fork while its checks are unread, in a repository the merge bot
//     decides. Reading the checks gives the bot a settled refusal, since it takes only branches
//     of the repository, so no read makes #2 a holder, and the window does not ask about it.
//   - #2's body declares an issue key that names no issue of the repository, read and settled,
//     while its checks are unread: the merge bot leaves such a pull request out, so it never
//     holds, and the window does not ask about it.
//   - The merge bot refused #2 on every fact it reads (Take false, nothing unread) while its
//     checks are unread: a read of the checks changes none of those facts, so #2 holds nothing,
//     and the window does not ask about it. Beside #3, which the bot takes while its checks are
//     unread and which conflicts with #1 too, #1 is Not judged and its line names #3 alone as a
//     pull request that may hold it. The control is #2 the bot takes.
//   - The merge bot excluded #2 at its head while its checks and the worker's answer about #1 and
//     #2 are unread: the bot takes no head it excluded, so the window does not ask about #2. The
//     control is an exclusion of an older head of #2, which does not bind this one.
//
// Two rows run the other way. A fork whose queue place is unread is named while the worker's
// answer is pending, since it may be in the merge queue, which lands it whatever the bot does; the
// title names its queue place, the one fact that can make it a holder, not its checks. Its control
// is #2 of this repository with the same facts unread, whose title names its required checks. A
// merge group the bot has in flight holds what it conflicts with whatever GitHub says of its
// review, so the window still asks about #2 in flight while GitHub reports changes requested at
// its head, and #1 is Not judged on that conflict while the worker's answer is pending, which names
// #2. No read clears the request for changes, so no fact of #2's own is listed after the conflict.
// Its control is #2 in flight with its effective rules and checks unread, which is named and lists
// one fact of #2 after the conflict.
func TestANotJudgedCheckNamesNoPullRequestAReadCannotMakeReady(t *testing.T) {
	t.Parallel()
	conflict := []conflicts.Question{{Head: headOf(1), Protected: headOf(2)}}
	conflicting := edge{headOf(1), headOf(2)}
	named := func(t *testing.T, s mergewindow.Snapshot, pending bool) bool {
		t.Helper()
		var a mergewindow.Answers
		if !pending {
			a = answerOf(s.BaseSHA, conflict, conflicting)
		}
		h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
		if v.Kind != mergewindow.NotJudged {
			t.Fatalf("#1 = kind %v on %q, title %q; want Not judged on a fact of #2", v.Kind, v.Unread, h.Title)
		}
		inTitle := strings.Contains(h.Title, "whether #2 holds it")
		inLine := strings.Contains(v.Line, "cannot tell whether #2 holds it")
		if inTitle != inLine {
			t.Fatalf("the title %q and the line %q disagree about naming #2", h.Title, v.Line)
		}
		return inTitle
	}
	holdsNothing := func(t *testing.T, s mergewindow.Snapshot) {
		t.Helper()
		requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.Free, freeTitle(1))
		a := answerOf(s.BaseSHA, conflict, conflicting)
		requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.Free, freeTitle(1))
		if asks(s, headOf(1), headOf(2)) {
			t.Fatal("the window asks about a conflict with a pull request that cannot hold")
		}
	}
	t.Run("a refusal GitHub answered beside unread effective rules", func(t *testing.T) {
		t.Parallel()
		control := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), rulesUnread))
		if !named(t, control, false) {
			t.Error("the control, #2 with its effective rules unread and no refusal, is not named: a read of those rules can make it a holder")
		}
		for _, refusal := range []struct {
			name   string
			change func(*mergewindow.PullRequest)
		}{
			{"a conflict", answeredConflicting},
			{"a required review", reviewRequired},
			{"changes requested", changesRequested},
		} {
			t.Run(refusal.name, func(t *testing.T) {
				t.Parallel()
				holdsNothing(t, window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), rulesUnread, refusal.change)))
			})
		}
	})
	t.Run("a request for changes read at an older head", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), changesRequested, func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Head = "h0"
		}))
		if !named(t, s, false) {
			t.Error("#2 is not named while GitHub's facts at its head are unread: the request for changes may be of an older head, and a read at its head can clear it")
		}
	})
	t.Run("a draft whose checks are unread", func(t *testing.T) {
		t.Parallel()
		peer := func(draft bool) mergewindow.Snapshot {
			return window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
				p.Draft = draft
			}))
		}
		if !named(t, peer(false), false) {
			t.Error("the control, an open #2 with its checks unread, is not named: a read of those checks can make it a holder")
		}
		holdsNothing(t, peer(true))
	})
	t.Run("a fork whose checks are unread", func(t *testing.T) {
		t.Parallel()
		peer := func(fork bool) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
				p.CrossRepository = fork
			}))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
			return s
		}
		if !named(t, peer(false), true) {
			t.Error("the control, #2 of this repository with its checks unread, is not named: a read of those checks can make it a holder")
		}
		holdsNothing(t, peer(true))
	})
	t.Run("an issue key that names no issue, beside unread checks", func(t *testing.T) {
		t.Parallel()
		peer := func(missing bool) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
				p.ClaimIssueMissing = missing
			}))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
			return s
		}
		for _, pending := range []bool{false, true} {
			if !named(t, peer(false), pending) {
				t.Errorf("the control, #2 whose issue key names an issue, with its checks unread (answer pending %t), is not named: a read of those checks can make it a holder", pending)
			}
		}
		holdsNothing(t, peer(true))
	})
	t.Run("a fork whose queue place is unread", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			fork bool
			fact string
		}{{false, "the required checks of #2"}, {true, "the queue of #2"}} {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
				p.CrossRepository, p.Unread = row.fork, append(p.Unread, mergewindow.UnreadQueue)
			}))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
			if !named(t, s, true) {
				t.Fatalf("#2 with its queue place unread (a fork %t) is not named: it may be in the merge queue, which lands it", row.fork)
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 1)
			if want := "Not judged: #1 waits for whether #2 holds it; " + row.fact; h.Title != want || len(v.Asked) != 1 || v.Asked[row.fact] != 2 {
				t.Errorf("a fork %t: the title %q and the possible holders %v; want the title %q, and only %q naming #2",
					row.fork, h.Title, v.Asked, want, row.fact)
			}
		}
	})
	t.Run("a pull request the merge bot refused on facts it read, beside unread checks", func(t *testing.T) {
		t.Parallel()
		peer := func(take bool) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: take}}}
			return s
		}
		if !named(t, peer(true), false) {
			t.Error("the control, #2 the merge bot takes, with its checks unread, is not named: a read of those checks can make it a holder")
		}
		holdsNothing(t, peer(false))
		beside := func(t *testing.T, take bool) string {
			t.Helper()
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead), pull(3, issueAt("ACME", 10), checksReadAtOlderHead))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: take}, 3: {Take: true}}}
			_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)}, edge{headOf(1), headOf(3)})).Heads, 1)
			_, after, found := strings.Cut(v.Line, "tell whether ")
			if v.Kind != mergewindow.NotJudged || !found {
				t.Fatalf("#1 = kind %v, line %q; want Not judged on whether a peer holds it", v.Kind, v.Line)
			}
			holders, _, _ := strings.Cut(after, " holds it")
			return holders
		}
		if holders := beside(t, true); !strings.Contains(holders, "#2") || !strings.Contains(holders, "#3") {
			t.Errorf("the control, #2 and #3 the merge bot takes with their checks unread, names %q as holders: a read of either can make it a holder", holders)
		}
		if holders := beside(t, false); strings.Contains(holders, "#2") || !strings.Contains(holders, "#3") {
			t.Errorf("#1's line names %q as holders, want #3 alone: no read makes #2, which the merge bot refused, a holder", holders)
		}
	})
	t.Run("a head the merge bot excluded, beside unread checks", func(t *testing.T) {
		t.Parallel()
		peer := func(excluded string) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), checksReadAtOlderHead))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}},
				Excluded: []mergewindow.HeadRef{{Number: 2, Head: excluded}}}
			return s
		}
		if !named(t, peer("older"), true) {
			t.Error("the control, #2 excluded at an older head, with its checks unread, is not named: that exclusion does not bind its head")
		}
		holdsNothing(t, peer(headOf(2)))
	})
	t.Run("a request for changes on a pull request the merge bot has in flight", func(t *testing.T) {
		t.Parallel()
		peer := func(refused bool) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), rulesUnread, checksReadAtOlderHead, func(p *mergewindow.PullRequest) {
				if refused {
					changesRequested(p)
				}
			}))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}},
				InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}}
			return s
		}
		if !named(t, peer(false), true) {
			t.Error("the control, #2 in flight with no request for changes, is not named: the pending answer can make it a holder")
		}
		s := peer(true)
		if !asks(s, headOf(1), headOf(2)) {
			t.Fatal("the window does not ask about #2 in flight: a group in flight holds what it conflicts with whatever GitHub says of its review")
		}
		if !named(t, s, true) {
			t.Error("#2 is not named while the merge bot has it in flight: a group in flight holds what it conflicts with whatever GitHub says of its review, so the pending answer can make it a holder")
		}
		for _, refused := range []bool{false, true} {
			// A request for changes GitHub answered at #2's head and base is settled: no read of #2
			// clears it, so #2 owes no fact of its own after the conflict.
			own := 1
			if refused {
				own = 0
			}
			_, v := verdictOf(t, mergewindow.Evaluate(peer(refused), nil).Heads, 1)
			if fact := "the conflict of #1 with #2"; len(v.Asked) != 1 || v.Asked[fact] != 2 || len(v.Unread) != 1+own || v.Unread[0] != fact {
				t.Errorf("a request for changes %t: #1 names %v as possible holders by fact, on %q; want %q alone to name #2, listed first, and %d facts of #2 after it",
					refused, v.Asked, v.Unread, fact, own)
			}
		}
	})
	t.Run("a pull request the merge bot has in flight, its required check failed at its head", func(t *testing.T) {
		t.Parallel()
		peer := func(flying bool) mergewindow.Snapshot {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), failedChecks))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
			if flying {
				s.Bot.InFlight = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
			}
			return s
		}
		if !named(t, peer(true), true) {
			t.Error("#2 is not named while the merge bot has it in flight: a group in flight holds what it conflicts with whatever its checks say")
		}
		if _, v := verdictOf(t, mergewindow.Evaluate(peer(true), nil).Heads, 1); len(v.Asked) != 1 || v.Asked["the conflict of #1 with #2"] != 2 {
			t.Errorf("#1 names %v as possible holders by fact; want the conflict of #1 with #2 alone to name #2", v.Asked)
		}
		if h, v := verdictOf(t, mergewindow.Evaluate(peer(false), nil).Heads, 1); v.Kind != mergewindow.Free {
			t.Errorf("the control, #2 out of flight with its check failed, leaves #1 = kind %v, title %q; want free: #2 holds nothing", v.Kind, h.Title)
		}
	})
}

// TestAPullRequestTheMergeBotLeavesOutHoldsNothingWhileItsChecksAreUnread: each peer ranks above
// #99, conflicts with it, and has its required checks reported only at an older head. Only a pull
// request that the merge bot would take, or a member of a group in test or merges, holds another
// (R12). The bot takes no head that it excluded, no pull request whose head branch is in a fork,
// and none that it answered it does not take. It takes the layers of a stack from the lowest one
// up and stops at the first one it does not take (R14), so it takes no layer above a lower layer
// whose head it excluded, whose issue key names no issue, or that it answered it does not take.
// In the stacked rows each peer is the upper layer of a stack whose lower layer the bot takes in
// the control. The same conflict answers are used before and after the bot leaves the peers out.
// The control waits on unread checks with one unanswered conflict and with five answered
// conflicts, since five unread check facts exceed the replay limit. After the refusal, no peer can
// hold #99, and the conflict questions move from the verdict to the information pass.
func TestAPullRequestTheMergeBotLeavesOutHoldsNothingWhileItsChecksAreUnread(t *testing.T) {
	t.Parallel()
	const subject = 99
	pullOf := func(s *mergewindow.Snapshot, n int) *mergewindow.PullRequest {
		return &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })]
	}
	for _, how := range []struct {
		name    string
		stacked bool
		leave   func(s *mergewindow.Snapshot, peer int)
	}{
		{"the merge bot excluded its head", false, func(s *mergewindow.Snapshot, peer int) {
			s.Bot.Excluded = append(s.Bot.Excluded, mergewindow.HeadRef{Number: peer, Head: headOf(peer)})
		}},
		{"its head branch is in a fork", false, func(s *mergewindow.Snapshot, peer int) { pullOf(s, peer).CrossRepository = true }},
		{"the merge bot answered that it does not take it", false, func(s *mergewindow.Snapshot, peer int) {
			s.Bot.Takes[peer] = mergewindow.BotTake{}
		}},
		{"the merge bot excluded the head of the layer below it", true, func(s *mergewindow.Snapshot, peer int) {
			s.Bot.Excluded = append(s.Bot.Excluded, mergewindow.HeadRef{Number: peer - 1, Head: headOf(peer - 1)})
		}},
		{"the issue key of the layer below it names no issue", true, func(s *mergewindow.Snapshot, peer int) {
			lower := pullOf(s, peer-1)
			lower.ClaimIssueMissing, lower.Rank = true, mergewindow.DeliveryRank{Known: true}
		}},
		{"the merge bot answered that it does not take the layer below it", true, func(s *mergewindow.Snapshot, peer int) {
			s.Bot.Takes[peer-1] = mergewindow.BotTake{}
		}},
	} {
		for _, row := range []struct {
			name     string
			peers    int
			answered bool
		}{
			{"one peer, its conflict answer still out", 1, false},
			{"five peers, every conflict answered", 5, true},
		} {
			t.Run(how.name+": "+row.name, func(t *testing.T) {
				t.Parallel()
				prs := []mergewindow.PullRequest{pull(subject, issueAt("ACME", 50))}
				takes := map[int]mergewindow.BotTake{subject: {Take: true}}
				var questions []conflicts.Question
				var edges []edge
				var peers []int
				for k := range row.peers {
					lower, peer := 10*k+1, 10*k+2
					if how.stacked {
						prs = append(prs, pull(lower, issueAt("ACME", 2*k+1), layerOf(100+k, "main")),
							pull(peer, issueAt("ACME", 2*k+2), layerOf(100+k, fmt.Sprintf("b%d", lower)), checksReadAtOlderHead))
						takes[lower] = mergewindow.BotTake{Take: true}
						questions = append(questions, conflicts.Question{Head: headOf(subject), Protected: headOf(lower)})
					} else {
						prs = append(prs, pull(peer, issueAt("ACME", 2*k+2), checksReadAtOlderHead))
					}
					if row.answered {
						questions = append(questions, conflicts.Question{Head: headOf(subject), Protected: headOf(peer)})
						edges = append(edges, edge{headOf(subject), headOf(peer)})
					}
					peers = append(peers, peer)
				}
				s := window(prs...)
				s.Bot = &mergewindow.BotFacts{Takes: takes}
				a := answerOf(s.BaseSHA, questions, edges...)
				_, control := verdictOf(t, mergewindow.Evaluate(s, a).Heads, subject)
				if control.Kind != mergewindow.NotJudged {
					t.Fatalf("the control: #%d = kind %v, want Not judged", subject, control.Kind)
				}
				before := mergewindow.InformationQuestions(s)
				for _, peer := range peers {
					fact := fmt.Sprintf("the required checks of #%d", peer)
					q := conflicts.Question{Head: headOf(subject), Protected: headOf(peer)}
					if !slices.Contains(control.Unread, fact) || !asks(s, q.Head, q.Protected) || slices.Contains(before, q) {
						t.Errorf("the control: #%d waits on %q and asks %+v for its verdict; unread %q, information questions %+v",
							subject, fact, q, control.Unread, before)
					}
				}
				for _, peer := range peers {
					how.leave(&s, peer)
				}
				requireKind(t, mergewindow.Evaluate(s, a).Heads, subject, mergewindow.Free, freeTitle(subject))
				after := mergewindow.InformationQuestions(s)
				for _, peer := range peers {
					q := conflicts.Question{Head: headOf(subject), Protected: headOf(peer)}
					if asks(s, q.Head, q.Protected) || !slices.Contains(after, q) {
						t.Errorf("the conflict of #%d with #%d should be asked only for information: information questions %+v", subject, peer, after)
					}
				}
			})
		}
	}
}

// TestTheQueueAndInFlightDecideWhetherAnExcludedPeerHolds: the merge bot excluded the head of #2,
// which conflicts with #1 and has its required checks reported only at an older head. Outside the
// queue and out of flight, no read makes #2 a holder, so #1 is Free and its verdict asks nothing
// about #2. The queue still lands a pull request the bot refuses, and a group in flight lands its
// members at any rank, so #2 confirmed in the queue or in flight holds #1 once the worker answers
// the conflict, and #1 waits on that answer until then. With #2's queue place unread, or #2 a
// queued draft whose state is unread, #1 is Not judged on that fact. A queued draft whose state
// was read holds nothing.
func TestTheQueueAndInFlightDecideWhetherAnExcludedPeerHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		change   func(*mergewindow.PullRequest)
		inFlight bool
		fact     string
		answered mergewindow.VerdictKind
	}{
		{"outside the queue and out of flight", func(*mergewindow.PullRequest) {}, false, "", mergewindow.Free},
		{"confirmed in the queue", queued, false, "the conflict of #1 with #2", mergewindow.Held},
		{"queue place unread", func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadQueue}
		}, false, "the queue of #2", mergewindow.NotJudged},
		{"queued draft", func(p *mergewindow.PullRequest) {
			queued(p)
			p.Draft = true
		}, false, "", mergewindow.Free},
		{"queued draft whose state is unread", func(p *mergewindow.PullRequest) {
			queued(p)
			p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
		}, false, "the GitHub facts of #2 at its current head and base", mergewindow.NotJudged},
		{"in flight below the subject's rank", func(*mergewindow.PullRequest) {}, true, "the conflict of #1 with #2", mergewindow.Held},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rank := 20
			excluded := mergewindow.HeadRef{Number: 2, Head: headOf(2)}
			bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}, Excluded: []mergewindow.HeadRef{excluded}}
			if row.inFlight {
				rank = 40
				bot.InFlight = []mergewindow.HeadRef{excluded}
			}
			s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", rank), checksReadAtOlderHead, row.change))
			s.Bot = bot
			_, pending := verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 1)
			if row.fact == "" {
				if pending.Kind != mergewindow.Free {
					t.Fatalf("pending verdict = %v on %q, want Free", pending.Kind, pending.Unread)
				}
			} else if pending.Kind != mergewindow.NotJudged || !slices.Contains(pending.Unread, row.fact) {
				t.Fatalf("pending verdict = %v on %q, want Not judged on %q", pending.Kind, pending.Unread, row.fact)
			}
			if got := asks(s, headOf(1), headOf(2)); got != (row.fact != "") {
				t.Fatalf("asks about the excluded #2 = %t with pending fact %q", got, row.fact)
			}
			a := answerOf(s.BaseSHA, []conflicts.Question{{Head: headOf(1), Protected: headOf(2)}}, edge{headOf(1), headOf(2)})
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			requireHolderOrFact(t, row.name, h, v, row.answered, 2, row.fact)
		})
	}
}

// TestAnUnreadStackHoldsOnlyWhenTheMergeBotMayTakeIt: #2 is the upper layer of a stack whose run
// its stack does not show, since its lower layer #3 is of another stack, and the worker answers
// that #1 adds a conflict to #2. Where the merge bot takes #2, a read of the stack can make #2 a
// holder, so the window asks about the conflict and #1 is Not judged on the stack of #2. Where the
// bot refused #2 on every fact it reads (Take false, nothing unread), no read makes #2 a holder:
// the verdict asks nothing about #2 and #1 is Free. The bot has no answer for #3, so no refusal
// of the layer below leaves #2 out in either row.
func TestAnUnreadStackHoldsOnlyWhenTheMergeBotMayTakeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		take bool
	}{
		{"the merge bot takes #2", true},
		{"the merge bot refuses #2", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 20), layerOf(22, "b3")),
				pull(3, issueAt("ACME", 40), layerOf(33, "main")),
			)
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: row.take}}}
			if got := asks(s, headOf(1), headOf(2)); got != row.take {
				t.Fatalf("the window asks about #2's unread stack = %t, want %t", got, row.take)
			}
			a := answerOf(s.BaseSHA, []conflicts.Question{{Head: headOf(1), Protected: headOf(2)}}, edge{headOf(1), headOf(2)})
			if row.take {
				requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.NotJudged,
					"Not judged: #1 waits for whether #2 holds it; the stack of #2")
			} else {
				requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.Free, freeTitle(1))
			}
		})
	}
}

// TestAnExcludedLayerInAnIncompleteStackHoldsNobody: #2 is based on the branch of #3, which is
// based on a branch no open pull request has, so the window cannot walk #2's stack down to main.
// #2 conflicts with #1, ranks above it and has its checks reported only at an older head. While
// the stack is unread, a read of it can make #2 a holder, so #1 is Not judged on the stack of #2.
// Once the merge bot excludes #3's head, #2 can land only with #3, so no read makes #2 a holder:
// #1 is Free and the verdict asks nothing about #2.
func TestAnExcludedLayerInAnIncompleteStackHoldsNobody(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 30)),
		pull(2, issueAt("ACME", 20), layerOf(5, "b3"), checksReadAtOlderHead),
		pull(3, issueAt("ACME", 40), layerOf(5, "b4")),
	)
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
	requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged,
		"Not judged: #1 waits for whether #2 holds it; the stack of #2")
	if !asks(s, headOf(1), headOf(2)) {
		t.Fatal("the control does not ask about #2, which could hold if its stack were read")
	}
	s.Bot.Excluded = []mergewindow.HeadRef{{Number: 3, Head: headOf(3)}}
	requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.Free, freeTitle(1))
	if asks(s, headOf(1), headOf(2)) {
		t.Fatal("the verdict asks about #2, which lands only through excluded #3")
	}
}

// TestAnExcludedUpperLayerLendsNoRankInReplay: #3 ranks below #1 and conflicts with it, and #2,
// stacked on #3, ranks above #1. A ready #2 that the merge bot takes lends #3 its rank, so a read
// of #2's stack or of #3's checks can make #3 hold #1, and #1 is Not judged on that fact. Once the
// bot excludes #2's head, #2 lends no rank, so #3 cannot rank above #1: #1 is Free with the same
// answers, and the verdict asks nothing about #3.
func TestAnExcludedUpperLayerLendsNoRankInReplay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		cap  int
		fact string
	}{
		{"the upper layer's stack is unread", 10, "the stack of #2"},
		{"the lower layer's checks are unread", 0, "the required checks of #3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			upper := pull(2, issueAt("ACME", 10), layerOf(5, "b3"))
			lower := pull(3, issueAt("ACME", 30), layerOf(5, "main"))
			if row.cap > 0 {
				upper.Unread = []string{mergewindow.UnreadStack}
			} else {
				checksReadAtOlderHead(&lower)
			}
			s := window(pull(1, issueAt("ACME", 20)), upper, lower)
			s.QueueCap = row.cap
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {Take: true}}}
			a := answerOf(s.BaseSHA, []conflicts.Question{
				{Head: headOf(1), Protected: headOf(2)},
				{Head: headOf(1), Protected: headOf(3)},
			}, edge{headOf(1), headOf(3)})

			_, control := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			if control.Kind != mergewindow.NotJudged || control.Asked[row.fact] != 3 || !asks(s, headOf(1), headOf(3)) {
				t.Fatalf("the control: #1 = kind %v, waits on %q and names %v; want Not judged on %q, which may let #3 hold",
					control.Kind, control.Unread, control.Asked, row.fact)
			}
			s.Bot.Excluded = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
			requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.Free, freeTitle(1))
			requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.Free, freeTitle(1))
			if asks(s, headOf(1), headOf(3)) {
				t.Fatal("the verdict asks about #3, whose only possible source of higher rank was excluded")
			}
		})
	}
}

// TestAnExcludedUpperLayersUnreadStackKeepsNobodyNotJudged: #3 ranks below #1 and its checks are
// reported only at an older head, and #2, stacked on #3 with its stack unread, ranks above #1.
// Nobody has answered whether #1 conflicts with #3 or #2. While the merge bot takes #2, a read of
// #2's stack and #3's checks can let #3 hold #1 at #2's rank, so #1 is Not judged. Once the bot
// excludes #2's head, #2 lends no rank and its stack decides nothing, so #1 is Free and its
// verdict asks nothing about #3.
func TestAnExcludedUpperLayersUnreadStackKeepsNobodyNotJudged(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 20)),
		pull(2, issueAt("ACME", 10), layerOf(5, "b3"), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }),
		pull(3, issueAt("ACME", 30), layerOf(5, "main"), checksReadAtOlderHead),
	)
	s.QueueCap = 10
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {Take: true}}}
	requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.NotJudged, "")
	s.Bot.Excluded = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
	requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, mergewindow.Free, freeTitle(1))
	if asks(s, headOf(1), headOf(3)) {
		t.Fatal("the verdict asks about #3, whose only source of higher rank is the excluded #2")
	}
}

// TestAnUpperLayerHoldsOnlyWhileTheMergeBotTakesTheLayerBelowIt: #2 ranks above #1 and conflicts
// with it, and the merge bot takes #2 on its own facts. #2 is stacked on #3, whose conflict
// answer with #1 is clean. The bot takes a stack's layers from the lowest one up (R14), so #2
// holds #1 only while the bot takes #3 or the merge queue holds it. #1 is Held by #2 where the bot
// takes #3 or the queue holds it, whatever the bot last answered for #3, and Free where the bot
// answered that it does not take #3 and #3 is read outside the queue. While the bot's answer for
// #3 is unread, the window has not asked the bot about #3 because a read of #3's checks or of its
// queue place is out, or the bot does not take #3 and #3's queue place is unread, #1 is Not
// judged, with #2 named as the pull request that may hold it. Where GitHub refuses #3 outside the
// queue, the bot's answer for #3 decides nothing, so only #3's queue place is tried, and both of
// its outcomes hold #1.
func TestAnUpperLayerHoldsOnlyWhileTheMergeBotTakesTheLayerBelowIt(t *testing.T) {
	t.Parallel()
	const results = "the Dispatch results of #3's issue"
	const offer = "whether the merge bot takes #3"
	take, no, unread := mergewindow.BotTake{Take: true}, mergewindow.BotTake{}, mergewindow.BotTake{Unread: results, ResultsUnread: true}
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name  string
		lower []func(*mergewindow.PullRequest)
		take  *mergewindow.BotTake
		kind  mergewindow.VerdictKind
		fact  string
	}{
		{"the merge bot takes #3", nil, &take, mergewindow.Held, ""},
		{"the merge bot answered that it does not take #3", nil, &no, mergewindow.Free, ""},
		{"the merge bot's answer for #3 is unread", nil, &unread, mergewindow.NotJudged, results},
		{"#3's required checks are reported at an older head", []func(*mergewindow.PullRequest){checksReadAtOlderHead}, nil, mergewindow.NotJudged, offer},
		{"#3's required checks and its queue place are unread", []func(*mergewindow.PullRequest){checksReadAtOlderHead, queueUnread}, nil, mergewindow.NotJudged, offer},
		{"the merge bot does not take #3, whose queue place is unread", []func(*mergewindow.PullRequest){queueUnread}, &no, mergewindow.NotJudged, "the queue of #3"},
		{"GitHub refuses #3 outside the queue, whose queue place is unread", []func(*mergewindow.PullRequest){changesRequested, queueUnread}, nil, mergewindow.Held, ""},
		{"the merge queue holds #3", []func(*mergewindow.PullRequest){queued}, nil, mergewindow.Held, ""},
		{"the merge queue holds #3, which the bot last answered it does not take", []func(*mergewindow.PullRequest){queued}, &no, mergewindow.Held, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 20)),
				pull(2, issueAt("ACME", 10), layerOf(7, "b3")),
				pull(3, issueAt("ACME", 40), append([]func(*mergewindow.PullRequest){layerOf(7, "main")}, row.lower...)...),
			)
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: take, 2: take}}
			if row.take != nil {
				s.Bot.Takes[3] = *row.take
			}
			a := answerOf(s.BaseSHA, []conflicts.Question{
				{Head: headOf(1), Protected: headOf(2)},
				{Head: headOf(1), Protected: headOf(3)},
			}, edge{headOf(1), headOf(2)})
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			requireHolderOrFact(t, row.name, h, v, row.kind, 2, row.fact)
			if row.kind == mergewindow.NotJudged && h.Conclusion != "action_required" {
				t.Errorf("%s: #1's check is %s titled %q; want action_required, with no hold published", row.name, h.Conclusion, h.Title)
			}
		})
	}
}

// TestALowerLayersQueuePlaceAtAnOlderHeadStaysNamedBesideAReplay: #2 ranks above #1, conflicts with
// it, and the merge bot takes #2. #2 is stacked on #3, whose head the bot excluded, and the queue
// has #3 at an older commit, a place that the replay of unread facts does not try. #4 ranks above
// #1 too, conflicts with it, and its required checks are unread, so the replay runs. #1 is Not
// judged, and its line still names the queue of #3 with #2 as the pull request it may make hold
// #1, beside the required checks of #4.
func TestALowerLayersQueuePlaceAtAnOlderHeadStaysNamedBesideAReplay(t *testing.T) {
	t.Parallel()
	olderPlace := func(p *mergewindow.PullRequest) {
		queued(p)
		p.Unread, p.QueueHead = []string{mergewindow.UnreadQueue}, "older"
	}
	s := window(
		pull(1, issueAt("ACME", 30)),
		pull(2, issueAt("ACME", 10), layerOf(7, "b3")),
		pull(3, issueAt("ACME", 40), layerOf(7, "main"), olderPlace),
		pull(4, issueAt("ACME", 20), unreadChecks),
	)
	s.Bot = &mergewindow.BotFacts{
		Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 4: {Take: true}},
		Excluded: []mergewindow.HeadRef{{Number: 3, Head: headOf(3)}},
	}
	edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(4))...)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
	requireHolderOrFact(t, "the queue of #3 at an older commit", h, v, mergewindow.NotJudged, 2, "the queue of #3")
	requireHolderOrFact(t, "the required checks of #4", h, v, mergewindow.NotJudged, 4, "the required checks of #4")
}

// TestAStackNamesTheQueuePlaceOfEachLowerLayerAtOnce: #2 ranks above #1, conflicts with it, and
// the merge bot takes #2. #2 is stacked on two lower layers. The merge bot answered that it does
// not take the lowest one, whose queue place is unread. The queue has the other at an older
// commit, whose head the bot excluded, a place that the replay of unread facts does not try. Each
// read decides whether the bot takes #2, so #1 is Not judged, and its line names both queue places
// with #2 as the pull request they may make hold #1, whichever of the two layers has the lower
// number. A line that names one place, and the other only once the first is read, tells a reader
// of the second wait late.
func TestAStackNamesTheQueuePlaceOfEachLowerLayerAtOnce(t *testing.T) {
	t.Parallel()
	unreadPlace := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name          string
		unread, older int
	}{
		{"the layer whose place is unread is below the other and has the lower number", 3, 4},
		{"the layer whose place is unread is below the other and has the higher number", 4, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, fmt.Sprintf("b%d", row.older))),
				pull(row.older, issueAt("ACME", 50), layerOf(7, fmt.Sprintf("b%d", row.unread)), olderQueuePlace),
				pull(row.unread, issueAt("ACME", 40), layerOf(7, "main"), unreadPlace),
			)
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, row.unread: {}},
				Excluded: []mergewindow.HeadRef{{Number: row.older, Head: headOf(row.older)}},
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
			requireHolderOrFact(t, row.name+", the unread place", h, v, mergewindow.NotJudged, 2, fmt.Sprintf("the queue of #%d", row.unread))
			requireHolderOrFact(t, row.name+", the place at an older commit", h, v, mergewindow.NotJudged, 2, fmt.Sprintf("the queue of #%d", row.older))
		})
	}
}

// TestAStackKeepsALowerLayerThatMayHoldAmongThePossibleHolders: #2 ranks above #1, conflicts with
// it, and the merge bot takes #2, and the worker has not answered the conflict of #1 with #2. #2 is
// stacked on two lower layers: the bot answered that it does not take the lowest one, whose queue
// place is unread, and the queue has the other at an older commit, whose head the bot excluded.
// That other layer ranks above #1 too and conflicts with it, so whether it holds #1 waits on its
// own queue place, and whether #2 does waits on both places. #1's line names the unread place with
// #2 and the older place with the layer it belongs to, and says that the window cannot tell
// whether #2 or that layer holds it, whichever of the two layers has the lower number.
func TestAStackKeepsALowerLayerThatMayHoldAmongThePossibleHolders(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		unread, older int
	}{
		{"the layer that may hold has the higher number", 3, 4},
		{"the layer that may hold has the lower number", 4, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, fmt.Sprintf("b%d", row.older))),
				pull(row.older, issueAt("ACME", 20), layerOf(7, fmt.Sprintf("b%d", row.unread)), olderQueuePlace),
				pull(row.unread, issueAt("ACME", 40), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }),
			)
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, row.unread: {}},
				Excluded: []mergewindow.HeadRef{{Number: row.older, Head: headOf(row.older)}},
			}
			a := withoutConflictOf(answer(s, conflictEdges(headOf(1), headOf(row.older))...), headOf(1), headOf(2))
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			unread, older := fmt.Sprintf("the queue of #%d", row.unread), fmt.Sprintf("the queue of #%d", row.older)
			requireHolderOrFact(t, row.name+", the unread place", h, v, mergewindow.NotJudged, 2, unread)
			requireHolderOrFact(t, row.name+", the place at an older commit", h, v, mergewindow.NotJudged, row.older, older)
			if want := fmt.Sprintf("whether #2 or #%d holds it", row.older); !strings.Contains(v.Line, want) {
				t.Errorf("%s: #1's line = %q; want it to say %q", row.name, v.Line, want)
			}
		})
	}
}

// TestALowerLayersQueuePlaceIsNoPeerRead: #2 ranks above #1, conflicts with it, and the merge bot
// takes #2, but GitHub reports #2's required checks only at an older head, another pull request's
// GitHub read that a ready #1 waits for under a bound (PeerReadDeferred). Where #2 is stacked on two
// layers whose heads the bot excluded and whose queue places are at older commits, whether #2 holds
// #1 waits on those queue places too, which are no GitHub read of #2, so #1 gets no such wait. The
// control, #2 on main, waits for the read.
func TestALowerLayersQueuePlaceIsNoPeerRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stacked bool
	}{
		{"#2 is stacked on two lower layers", true},
		{"control: #2 is on main", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := excludedOlderPlacesStack(mergewindow.BotTake{Take: true})
			checksReadAtOlderHead(&s.PullRequests[1])
			if !row.stacked {
				s = window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 10), checksReadAtOlderHead))
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}}
			}
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, 2, "the required checks of #2")
			if got := mergewindow.PeerReadDeferred(s, a)[1]; got == row.stacked {
				t.Errorf("%s: #1 waits for the peer read = %t, want %t; unread %q", row.name, got, !row.stacked, v.Unread)
			}
		})
	}
}

// TestAStackNamesItsLowerLayersQueuePlacesBesideTheUpperLayersGitHubRead: #2 ranks above #1 and
// conflicts with it, and #2 is stacked on #4 and #4 on #3. The queue has #3 and #4 at older
// commits, and the merge bot excluded both their heads. GitHub still owes #2's conflict result, and
// the bot's answer for #2 waits on it. Once GitHub answers and the bot takes #2, #2 still waits on
// both lower queue places, so #1's line names them beside #2's conflict result, each with #2 as the
// pull request it may make hold #1.
func TestAStackNamesItsLowerLayersQueuePlacesBesideTheUpperLayersGitHubRead(t *testing.T) {
	t.Parallel()
	s := excludedOlderPlacesStack(mergewindow.BotTake{Unread: fmt.Sprintf("the %s of #2", mergewindow.UnreadMergeability)})
	s.PullRequests[1].GitHubReadiness.Conflict = mergewindow.MergeableUnknown
	a := withoutConflictOf(answer(s), headOf(1), headOf(2))
	h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	for _, fact := range []string{"GitHub's conflict result for #2", "the queue of #3", "the queue of #4"} {
		requireHolderOrFact(t, fact, h, v, mergewindow.NotJudged, 2, fact)
	}
}

func withoutConflictOf(a mergewindow.Answers, head, other string) mergewindow.Answers {
	for key := range a {
		if key.Head == head && key.Protected == other || key.Head == other && key.Protected == head {
			delete(a, key)
		}
	}
	return a
}

func olderQueuePlace(p *mergewindow.PullRequest) {
	queued(p)
	p.Unread, p.QueueHead = []string{mergewindow.UnreadQueue}, "older"
}

func excludedOlderPlacesStack(take2 mergewindow.BotTake) mergewindow.Snapshot {
	s := window(
		pull(1, issueAt("ACME", 30)),
		pull(2, issueAt("ACME", 10), layerOf(7, "b4")),
		pull(3, issueAt("ACME", 40), layerOf(7, "main"), olderQueuePlace),
		pull(4, issueAt("ACME", 50), layerOf(7, "b3"), olderQueuePlace),
	)
	s.Bot = &mergewindow.BotFacts{
		Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: take2},
		Excluded: []mergewindow.HeadRef{{Number: 3, Head: headOf(3)}, {Number: 4, Head: headOf(4)}},
	}
	return s
}

// TestAStackNamesItsLowerLayersQueuePlacesWhileTheBotIsNotAskedAboutTheUpperLayer: the stack of
// excludedOlderPlacesStack, but GitHub read #2's required checks at an older commit, so the window
// has not asked the merge bot about #2. Once the checks are read and the bot says yes, #2 still
// waits on both lower queue places, so #1's check names them now beside #2's checks, whether the
// worker answered the conflict or not. A bot answer that declines #2 frees #1.
func TestAStackNamesItsLowerLayersQueuePlacesWhileTheBotIsNotAskedAboutTheUpperLayer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		upper     *mergewindow.BotTake
		oldChecks bool
		conflict  bool
		kind      mergewindow.VerdictKind
		facts     []string
	}{
		{
			name: "checks not read and conflict confirmed", oldChecks: true, conflict: true,
			kind: mergewindow.NotJudged, facts: []string{"the required checks of #2", "the queue of #3", "the queue of #4"},
		},
		{
			name: "checks not read and conflict unanswered", oldChecks: true,
			kind: mergewindow.NotJudged, facts: []string{"the required checks of #2", "the queue of #3", "the queue of #4"},
		},
		{
			name: "control with checks and a take read", upper: &mergewindow.BotTake{Take: true}, conflict: true,
			kind: mergewindow.NotJudged, facts: []string{"the queue of #3", "the queue of #4"},
		},
		{
			name: "control with checks unread and a decline read", upper: &mergewindow.BotTake{}, oldChecks: true, conflict: true,
			kind: mergewindow.Free,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := excludedOlderPlacesStack(mergewindow.BotTake{})
			if row.upper == nil {
				delete(s.Bot.Takes, 2)
			} else {
				s.Bot.Takes[2] = *row.upper
			}
			if row.oldChecks {
				checksReadAtOlderHead(&s.PullRequests[1])
			}
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			if !row.conflict {
				a = withoutConflictOf(a, headOf(1), headOf(2))
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			if v.Kind != row.kind {
				t.Fatalf("#1 = kind %v, title %q, line %q, want kind %v", v.Kind, h.Title, v.Line, row.kind)
			}
			for _, fact := range row.facts {
				requireHolderOrFact(t, row.name, h, v, row.kind, 2, fact)
			}
			if row.kind == mergewindow.Free && len(v.Unread) != 0 {
				t.Errorf("free #1 still names %q", v.Unread)
			}
		})
	}
}

// TestALowerLayersQueuePlaceKeepsItsReadCause: #2 ranks above #1, conflicts with it, and the merge
// bot takes #2, which is stacked on #4 and #4 on #3, and each lower queue read failed for a
// recorded cause. #1's line names each lower queue place with its cause, as it names a pull
// request's own unread place: where the bot excluded both lower heads, whose places are at older
// commits (excludedOlderPlacesStack), and where the bot declines #3, whose place is unread at its
// head, and its answer for #4 names #4's queue place at an older commit as the read it waits on,
// whether the snapshot marks that place unread or only the older commit of the entry says so.
// The control records no cause, and the line gives none.
func TestALowerLayersQueuePlaceKeepsItsReadCause(t *testing.T) {
	t.Parallel()
	const (
		thirdCause  = "the queue read failed"
		fourthCause = "the queue observation timed out"
	)
	for _, row := range []struct {
		name        string
		answersFour bool
		headOnly    bool
		causes      bool
	}{
		{"the bot excluded both lower heads", false, false, true},
		{"the bot declines #3 and its answer for #4 names #4's queue place", true, false, true},
		{"the same, with only the older commit of #4's queue entry", true, true, true},
		{"control: no cause recorded", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := excludedOlderPlacesStack(mergewindow.BotTake{Take: true})
			if row.answersFour {
				s = window(
					pull(1, issueAt("ACME", 30)),
					pull(2, issueAt("ACME", 10), layerOf(7, "b4")),
					pull(3, issueAt("ACME", 40), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }),
					pull(4, issueAt("ACME", 50), layerOf(7, "b3"), func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, "older" }),
				)
				if !row.headOnly {
					s.PullRequests[3].Unread = []string{mergewindow.UnreadQueue}
				}
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {}, 4: {Unread: "the queue of #4"}}}
			}
			if row.causes {
				s.PullRequests[2].UnreadCauses = map[string]string{mergewindow.UnreadQueue: thirdCause}
				s.PullRequests[3].UnreadCauses = map[string]string{mergewindow.UnreadQueue: fourthCause}
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
			for _, place := range []struct{ fact, cause string }{{"the queue of #3", thirdCause}, {"the queue of #4", fourthCause}} {
				requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, 2, place.fact)
				if withCause := strings.Contains(v.Line, place.fact+" ("+place.cause+")"); withCause != row.causes {
					t.Errorf("%s: #1's line = %q, names %q with its cause %t, want %t", row.name, v.Line, place.fact, withCause, row.causes)
				}
			}
		})
	}
}

// TestALowerLayerWhoseRankIsUnreadStaysAPossibleHolder: the stack of excludedOlderPlacesStack, with
// the bot taking #2, and #4 also conflicts with #1. Where #4 ranks below #1, only #2 may hold #1,
// and both lower queue places are #2's. Where #4 ranks above #1, #4 may hold #1 itself, and its
// queue place is #4's. Where #4's rank is unread, every reading of it leaves #1 Not judged, and
// #4 stays a possible holder with its own queue place.
func TestALowerLayerWhoseRankIsUnreadStaysAPossibleHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		want int
	}{
		{"control with known lower rank", issueAt("ACME", 50), 2},
		{"control with known higher rank", issueAt("ACME", 20), 4},
		{"unread rank may put the lower layer ahead", mergewindow.DeliveryRank{}, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := excludedOlderPlacesStack(mergewindow.BotTake{Take: true})
			s.PullRequests[3].Rank = row.rank
			a := answer(s, append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(4))...)...)
			if replayed := mergewindow.ReplayedFacts(s, a, 1); !row.rank.Known && !slices.Contains(replayed, "the delivery rank of #4") {
				t.Fatalf("the replay of #1 should try #4's rank, tries %q", replayed)
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, 2, "the queue of #3")
			requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, row.want, "the queue of #4")
			if row.want == 4 && !strings.Contains(v.Line, "whether #2 or #4 holds it") {
				t.Errorf("#1's line = %q, want #2 and #4 named as possible holders", v.Line)
			}
		})
	}
}

// TestAStackNamesItsLowerLayersQueuePlacesBesideTheUpperLayersUnreadAnswer: #2 ranks above #1 and
// conflicts with it, and #2 is stacked on #4 and #4 on #3. The queue has #3 and #4 at older
// commits, and the merge bot excluded both their heads. While the bot's own answer for #2 waits on
// the results of #2's issue, a yes would still leave #2 waiting on both lower queue places, so #1
// is Not judged and its line names that answer and both places, each with #2 as the pull request
// it may make hold #1, whether the worker answered the conflict of #1 with #2 or not. The control
// row, where the bot takes #2, names both places.
func TestAStackNamesItsLowerLayersQueuePlacesBesideTheUpperLayersUnreadAnswer(t *testing.T) {
	t.Parallel()
	const results = "the Dispatch results of #2's issue"
	unread := mergewindow.BotTake{Unread: results, ResultsUnread: true}
	places := []string{"the queue of #3", "the queue of #4"}
	for _, row := range []struct {
		name     string
		take     mergewindow.BotTake
		answered bool
		facts    []string
	}{
		{"the bot's answer for #2 is unread, the conflict with #2 answered", unread, true, append([]string{results}, places...)},
		{"the bot's answer for #2 is unread, the conflict with #2 unanswered", unread, false, append([]string{results}, places...)},
		{"control: the bot takes #2", mergewindow.BotTake{Take: true}, true, places},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := excludedOlderPlacesStack(row.take)
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			if !row.answered {
				a = withoutConflictOf(a, headOf(1), headOf(2))
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			for _, fact := range row.facts {
				requireHolderOrFact(t, row.name+", "+fact, h, v, mergewindow.NotJudged, 2, fact)
			}
		})
	}
}

// TestARunningOnlyTakeWaitsOnNoLowerLayerWhereTheWindowHasNoRunningHolds: #2 ranks above #1 and
// conflicts with it, and #2 is stacked on #4 and #4 on #3, whose heads the merge bot excluded and
// whose queue places are at older commits. The bot answered that it lets #2 hold only while its
// checks run. The window takes no running holds (no running holder limit), so no read of the lower
// layers' queue places can let #2 hold #1: #1 is Free.
func TestARunningOnlyTakeWaitsOnNoLowerLayerWhereTheWindowHasNoRunningHolds(t *testing.T) {
	t.Parallel()
	s := excludedOlderPlacesStack(mergewindow.BotTake{Running: true, Checks: []string{"ci-ok"}})
	requireKind(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1, mergewindow.Free, freeTitle(1))
}

// TestARunningTakeWaitsOnEachLowerLayerWhileItsChecksRun: the stack of
// TestARunningOnlyTakeWaitsOnNoLowerLayerWhereTheWindowHasNoRunningHolds, where the window takes
// running holds and #2's required check runs, so #2 may hold #1 as a running holder once both
// lower queue places are read. #1's line names both places, each with #2 as the pull request it
// may make hold #1.
func TestARunningTakeWaitsOnEachLowerLayerWhileItsChecksRun(t *testing.T) {
	t.Parallel()
	s := excludedOlderPlacesStack(mergewindow.BotTake{Running: true, Checks: []string{"ci-ok"}})
	s.RunningHolderLimit = 90 * time.Minute
	two := &s.PullRequests[1]
	two.GitHubReadiness.HeadChecks.Contexts[0].State, two.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
	two.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
	for _, fact := range []string{"the queue of #3", "the queue of #4"} {
		requireHolderOrFact(t, fact, h, v, mergewindow.NotJudged, 2, fact)
	}
}

// TestAStackNamesALowerLayersPlaceWhereEveryReplayWorldWaitsOnAnother: #2 ranks above #1 and
// conflicts with it, and #2 is stacked on #4 and #4 on #3. The merge bot takes #2 and declines #3,
// and it excluded the head of #4, which the queue has. #5 ranks above #1 too, conflicts with it,
// and the queue has it at an older commit, whose head the bot excluded, so every world the replay
// tries waits on #5's place. With #4 in the queue at its head, #3's place decides whether #2 holds
// #1 (the controls). Where the queue has #4 at an older commit too, every world the replay tries
// is Not judged, and #1's line still names #3's and #4's places with #2 as the pull request they
// may make hold #1, beside #5's place, not only once #5's place is read.
func TestAStackNamesALowerLayersPlaceWhereEveryReplayWorldWaitsOnAnother(t *testing.T) {
	t.Parallel()
	const three, four, five = "the queue of #3", "the queue of #4", "the queue of #5"
	for _, row := range []struct {
		name                   string
		fourAtHead             bool
		threeRead, threeQueued bool
		kind                   mergewindow.VerdictKind
		facts                  map[string]int
	}{
		{"control: #4 in the queue at its head, #3 read outside the queue", true, true, false, mergewindow.NotJudged, map[string]int{five: 5}},
		{"control: #4 and #3 in the queue at their heads", true, true, true, mergewindow.Held, nil},
		{"control: #4 in the queue at its head, #3's place unread", true, false, false, mergewindow.NotJudged, map[string]int{three: 2, five: 5}},
		{"#4 at an older commit, #3's place unread", false, false, false, mergewindow.NotJudged, map[string]int{three: 2, four: 2, five: 5}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, "b4")),
				pull(3, issueAt("ACME", 40), layerOf(7, "main")),
				pull(4, issueAt("ACME", 50), layerOf(7, "b3")),
				pull(5, issueAt("ACME", 20)),
			)
			p3, p4, p5 := &s.PullRequests[2], &s.PullRequests[3], &s.PullRequests[4]
			p3.Queued = row.threeQueued
			if !row.threeRead {
				p3.Unread = []string{mergewindow.UnreadQueue}
			}
			p4.Queued = true
			if !row.fourAtHead {
				p4.QueueHead = "older"
			}
			p5.Queued, p5.QueueHead = true, "older"
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {}},
				Excluded: []mergewindow.HeadRef{{Number: 4, Head: headOf(4)}, {Number: 5, Head: headOf(5)}},
			}
			edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(5))...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
			if row.kind == mergewindow.Held {
				requireHolderOrFact(t, row.name, h, v, mergewindow.Held, 2, "")
				return
			}
			for fact, holder := range row.facts {
				requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, holder, fact)
			}
			if len(v.Unread) != len(row.facts) {
				t.Errorf("%s: #1 names %q, want only %v", row.name, v.Unread, row.facts)
			}
		})
	}
}

// TestAnUpperLayersUnreadStateNamesTheLowerPlacesItsReadyWorldWaitsOn: #2 ranks above #1 and
// conflicts with it, #2 is stacked on #4 and #4 on #3, and the merge bot takes #2. The queue has
// #3 and #4 at older commits, whose heads the bot excluded. #5 ranks above #1 too, conflicts with
// it, and the queue has it at an older commit, whose head the bot excluded, so every world the
// replay tries waits on #5's place. Read as ready, #2 may hold #1 through both lower places; read
// as a draft, #2 holds nothing (the controls). While #2's state is unread, #1's line names #2's
// state, both lower places with #2 as the pull request they may make hold #1, and #5's place.
func TestAnUpperLayersUnreadStateNamesTheLowerPlacesItsReadyWorldWaitsOn(t *testing.T) {
	t.Parallel()
	const three, four, five = "the queue of #3", "the queue of #4", "the queue of #5"
	for _, row := range []struct {
		name         string
		draft, state bool
		facts        map[string]int
		others       int
	}{
		{name: "control: #2 read as ready", facts: map[string]int{three: 2, four: 2, five: 5}},
		{name: "control: #2 read as a draft", draft: true, facts: map[string]int{five: 5}},
		{name: "#2's state unread", draft: true, state: true, facts: map[string]int{three: 2, four: 2, five: 5}, others: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, "b4")),
				pull(3, issueAt("ACME", 40), layerOf(7, "main")),
				pull(4, issueAt("ACME", 50), layerOf(7, "b3")),
				pull(5, issueAt("ACME", 20)),
			)
			p2, p3, p4, p5 := &s.PullRequests[1], &s.PullRequests[2], &s.PullRequests[3], &s.PullRequests[4]
			p2.Draft = row.draft
			if row.state {
				p2.Unread = []string{mergewindow.UnreadState}
			}
			for _, p := range []*mergewindow.PullRequest{p3, p4, p5} {
				p.Queued, p.QueueHead = true, "older"
			}
			s.Bot = &mergewindow.BotFacts{
				Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}},
				Excluded: []mergewindow.HeadRef{
					{Number: 3, Head: headOf(3)}, {Number: 4, Head: headOf(4)}, {Number: 5, Head: headOf(5)}},
			}
			edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(5))...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
			t.Logf("%s: title=%q unread=%q asked=%v line=%q", row.name, h.Title, v.Unread, v.Asked, v.Line)
			for fact, holder := range row.facts {
				requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, holder, fact)
			}
			if len(v.Unread) != len(row.facts)+row.others {
				t.Errorf("%s: #1 names %q, want %v and %d more", row.name, v.Unread, row.facts, row.others)
			}
		})
	}
}

// TestALowerLayersPlaceThatAloneDecidesIsTheOnlyPlaceNamed: #2 and #3 rank above #1 and conflict
// with it, #2 is stacked on #3, and #3 on #4. The merge bot takes #2 and declines #3, so outside
// the queue #3 lands nowhere, nor does #2 above it, and #1 is free, while #3 in the queue at its
// head holds #1 (the controls). The queue has #4 at an older commit, whose head the bot excluded,
// and neither reading of #3 leaves #1 waiting on that place. While #3's place is unread, #1's line
// names that place alone, with #3 as the pull request it may make hold #1. The same holds where
// GitHub has changes requested on #1 and the bot has no answer for #1: the world where #3 holds
// #1 still notes #4's place, but #1 does not wait on it there.
func TestALowerLayersPlaceThatAloneDecidesIsTheOnlyPlaceNamed(t *testing.T) {
	t.Parallel()
	const three = "the queue of #3"
	for _, row := range []struct {
		name                   string
		read, queued, notReady bool
		kind                   mergewindow.VerdictKind
	}{
		{name: "control: #3 read outside the queue", read: true, kind: mergewindow.Free},
		{name: "control: #3 in the queue at its head", read: true, queued: true, kind: mergewindow.Held},
		{name: "#3's queue place unread", kind: mergewindow.NotJudged},
		{name: "control: changes requested on #1, #3 read outside the queue", read: true, notReady: true, kind: mergewindow.Free},
		{name: "control: changes requested on #1, #3 in the queue at its head", read: true, queued: true, notReady: true, kind: mergewindow.Held},
		{name: "changes requested on #1, #3's queue place unread", notReady: true, kind: mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, "b3")),
				pull(3, issueAt("ACME", 20), layerOf(7, "b4")),
				pull(4, issueAt("ACME", 50), layerOf(7, "main")),
			)
			p1, p3, p4 := &s.PullRequests[0], &s.PullRequests[2], &s.PullRequests[3]
			p3.Queued = row.queued
			if !row.read {
				p3.Unread = []string{mergewindow.UnreadQueue}
			}
			p4.Queued, p4.QueueHead = true, "older"
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {}},
				Excluded: []mergewindow.HeadRef{{Number: 4, Head: headOf(4)}},
			}
			if row.notReady {
				changesRequested(p1)
				delete(s.Bot.Takes, 1)
			}
			edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
			requireHolderOrFact(t, row.name, h, v, row.kind, 3, three)
			if row.kind == mergewindow.NotJudged && !slices.Equal(v.Unread, []string{three}) {
				t.Errorf("%s: #1 names %q, want only %q", row.name, v.Unread, three)
			}
		})
	}
}

// TestAnUpperLayersQueuePlaceAtAnOlderCommitNamesTheLowerPlacesBesideIt: #2 ranks above #1 and
// conflicts with it, and #2 is stacked on #4 and #4 on #3. The merge bot takes #2 and declines #3,
// whose queue place is unread, and it excluded the head of #4, which the queue has at an older
// commit. In the queue at its head, #2 holds #1. Outside the queue, the bot's yes for #2 waits on
// both lower places (the controls). Where the queue has #2 at an older commit, #2 may be either,
// so #1's line names #2's place and both lower places, each with #2 as the pull request it may
// make hold #1. Where GitHub refuses #2 outside the queue, or #2's issue is in the backlog, only
// the queue can land #2, and #1's line names #2's place alone, also while the conflict result of
// #1 and #2 is not in.
func TestAnUpperLayersQueuePlaceAtAnOlderCommitNamesTheLowerPlacesBesideIt(t *testing.T) {
	t.Parallel()
	const (
		two, three, four = "the queue of #2", "the queue of #3", "the queue of #4"
		fourCause        = "the queue read failed"
	)
	for _, row := range []struct {
		name                         string
		place                        string
		refused, backlog, unanswered bool
		kind                         mergewindow.VerdictKind
		facts                        []string
	}{
		{name: "control: #2 in the queue at its head", place: headOf(2), kind: mergewindow.Held},
		{name: "control: #2 outside the queue", kind: mergewindow.NotJudged, facts: []string{three, four}},
		{name: "#2 in the queue at an older commit", place: "older", kind: mergewindow.NotJudged, facts: []string{two, three, four}},
		{name: "control: #2 at an older commit, refused outside the queue", place: "older", refused: true, kind: mergewindow.NotJudged, facts: []string{two}},
		{name: "#2 at an older commit, its issue in the backlog", place: "older", backlog: true, kind: mergewindow.NotJudged, facts: []string{two}},
		{name: "#2 at an older commit, its issue in the backlog, the conflict result not in", place: "older", backlog: true, unanswered: true, kind: mergewindow.NotJudged, facts: []string{two}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 10), layerOf(7, "b4")),
				pull(3, issueAt("ACME", 40), layerOf(7, "main")),
				pull(4, issueAt("ACME", 50), layerOf(7, "b3")),
			)
			p2, p3, p4 := &s.PullRequests[1], &s.PullRequests[2], &s.PullRequests[3]
			p3.Unread = []string{mergewindow.UnreadQueue}
			p4.Queued, p4.QueueHead = true, "older"
			p4.UnreadCauses = map[string]string{mergewindow.UnreadQueue: fourCause}
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {}},
				Excluded: []mergewindow.HeadRef{{Number: 4, Head: headOf(4)}},
			}
			if row.place != "" {
				p2.Queued, p2.QueueHead = true, row.place
				if mergewindow.QueuePlaceUnread(*p2) {
					s.Bot.Takes[2] = mergewindow.BotTake{Unread: two}
				} else {
					delete(s.Bot.Takes, 2)
				}
			}
			if row.refused {
				changesRequested(p2)
			}
			p2.IssueBacklog = row.backlog
			a := answer(s, conflictEdges(headOf(1), headOf(2))...)
			if row.unanswered {
				a = mergewindow.Answers{}
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			t.Logf("%s: title=%q unread=%q asked=%v line=%q", row.name, h.Title, v.Unread, v.Asked, v.Line)
			if row.kind == mergewindow.Held {
				requireHolderOrFact(t, row.name, h, v, mergewindow.Held, 2, "")
				return
			}
			for _, fact := range row.facts {
				requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, 2, fact)
			}
			if len(v.Unread) != len(row.facts) {
				t.Errorf("%s: #1 names %q, want only %q", row.name, v.Unread, row.facts)
			}
			if slices.Contains(row.facts, four) && !strings.Contains(v.Line, four+" ("+fourCause+")") {
				t.Errorf("%s: #1's line = %q, want %q with its cause", row.name, v.Line, four)
			}
		})
	}
}

// TestAnUpperLayerOnlyTheQueueCanLandNamesNoLowerPlaceBesideItsUnreadRank: #2 is stacked on #3 and
// conflicts with #1, the queue has both at older commits, and the merge bot excluded the head of
// #3. The rank of #2 is unread, and the bot's answer for #2 waits on that rank. Outside the
// backlog, a yes for #2 still waits on #3's place, so #1's line names the rank, #2's place and #3's
// place, each with #2 as the pull request it may make hold #1 (the control). Where #2's issue is in
// the backlog, only the queue can land #2, so #1's line names the rank and #2's place, and no lower
// place beside them, as it does where the rank of #2 is read (the other control).
func TestAnUpperLayerOnlyTheQueueCanLandNamesNoLowerPlaceBesideItsUnreadRank(t *testing.T) {
	t.Parallel()
	const rank2, two, three = "the delivery rank of #2", "the queue of #2", "the queue of #3"
	for _, row := range []struct {
		name          string
		backlog, read bool
		facts         []string
	}{
		{name: "control: #2's issue not in the backlog", facts: []string{rank2, two, three}},
		{name: "control: #2's issue in the backlog, its rank read", backlog: true, read: true, facts: []string{two}},
		{name: "#2's issue in the backlog", backlog: true, facts: []string{rank2, two}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			older := func(p *mergewindow.PullRequest) {
				p.Queued, p.QueueHead = true, "older"
				p.Unread = append(p.Unread, mergewindow.UnreadQueue)
			}
			rank, take2 := issueAt("ACME", 5), mergewindow.BotTake{Unread: two}
			if !row.read {
				rank.Known, rank.Unread = false, rank2
				take2 = mergewindow.BotTake{Unread: rank2}
			}
			s := window(
				pull(1, issueAt("ACME", 50)),
				pull(3, issueAt("ACME", 60), layerOf(7, "main"), older),
				pull(2, rank, layerOf(7, "b3"), older),
			)
			s.PullRequests[2].IssueBacklog = row.backlog
			s.Bot = &mergewindow.BotFacts{
				Takes:    map[int]mergewindow.BotTake{1: {Take: true}, 2: take2},
				Excluded: []mergewindow.HeadRef{{Number: 3, Head: headOf(3)}},
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
			for _, fact := range row.facts {
				requireHolderOrFact(t, row.name, h, v, mergewindow.NotJudged, 2, fact)
			}
			if len(v.Unread) != len(row.facts) {
				t.Errorf("%s: #1 names %q, want only %q", row.name, v.Unread, row.facts)
			}
		})
	}
}

// TestTheSubjectsUnreadRankNamesNoPlaceOfAHolderThatHoldsWhereverItRanksAbove: #1 ranks 40, is
// stacked on #4, which the merge bot was not asked about, and the queue has #1 at an older commit.
// #2 conflicts with #1 and #4, #3 is stacked on #2 and queued, and the queue cap is 2. Read below
// #1, #2 is held by #1, whatever #1's queue place is; read above it, #2 is free (the controls).
// While #2's rank is unread, #2's line names that rank alone: no reading of it leaves #2 waiting on
// #1's place.
func TestTheSubjectsUnreadRankNamesNoPlaceOfAHolderThatHoldsWhereverItRanksAbove(t *testing.T) {
	t.Parallel()
	const rank2 = "the delivery rank of #2"
	for _, row := range []struct {
		name string
		rank mergewindow.DeliveryRank
		kind mergewindow.VerdictKind
	}{
		{"control: #2 read below #1", issueAt("ACME", 50), mergewindow.Held},
		{"control: #2 read above #1", issueAt("ACME", 20), mergewindow.Free},
		{"#2's rank unread", mergewindow.DeliveryRank{}, mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			older := func(p *mergewindow.PullRequest) {
				p.Queued, p.QueueHead = true, "older"
				p.Unread = append(p.Unread, mergewindow.UnreadQueue)
			}
			s := window(
				pull(1, issueAt("ACME", 40), layerOf(7, "b4"), older),
				pull(2, row.rank, layerOf(8, "main")),
				pull(3, issueAt("ACME", 70), layerOf(8, "b2"), queued),
				pull(4, issueAt("ACME", 60), layerOf(7, "main")),
			)
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{
				1: {Take: true}, 2: {Take: true}, 3: {Unread: "the issue results of #3", ResultsUnread: true}}}
			s.RunningHolderLimit = 90 * time.Minute
			s.QueueCap = 2
			edges := slices.Concat(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3)),
				conflictEdges(headOf(1), headOf(4)), conflictEdges(headOf(2), headOf(4)), conflictEdges(headOf(3), headOf(4)))
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 2)
			switch row.kind {
			case mergewindow.NotJudged:
				if v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, []string{rank2}) {
					t.Errorf("%s: #2 = kind %d, title %q, unread %q; want Not judged on %q alone", row.name, v.Kind, h.Title, v.Unread, rank2)
				}
			case mergewindow.Held:
				requireHolderOrFact(t, row.name, h, v, mergewindow.Held, 1, "")
			default:
				if v.Kind != row.kind {
					t.Errorf("%s: #2 = kind %d, title %q; want kind %d", row.name, v.Kind, h.Title, row.kind)
				}
			}
		})
	}
}

// TestALowerLayerOutsideTheQueueWaitsOnWhatItsPlaceLeaves: #2 ranks above #1 and conflicts with
// it, and #2 is stacked on #3, which the merge bot was not asked about. GitHub still owes #3's
// conflict result, #3's required check runs, and the queue place of #3 is unread. While that place
// is unread, #3 can be no running holder, so only the queue can land it, and the take of #2 waits
// on #3's queue place. Where the replay reads #3 in the queue, the bot takes #2, and #2 holds #1.
// Where it reads #3 outside the queue, #3 may be a running holder once GitHub answers, so the take
// of #2 waits on that answer, which the place leaves unread. So #1 is Not judged, waiting on #3's
// queue place, with #2 as the pull request it may make hold #1.
func TestALowerLayerOutsideTheQueueWaitsOnWhatItsPlaceLeaves(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 30)),
		pull(2, issueAt("ACME", 10), layerOf(7, "b3")),
		pull(3, issueAt("ACME", 20), layerOf(7, "main"), func(p *mergewindow.PullRequest) {
			p.Unread = append(p.Unread, mergewindow.UnreadQueue)
			p.GitHubReadiness.Conflict = mergewindow.MergeableUnknown
			p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
			p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		}),
	)
	s.RunningHolderLimit = 90 * time.Minute
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}}
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
	requireHolderOrFact(t, "the queue place of #3", h, v, mergewindow.NotJudged, 2, "the queue of #3")
}

// TestTheReplayTriesTheMergeBotsUnreadAnswerForALowerLayerOnce: #2 and #3 rank above #1 and
// conflict with it, and #2 is stacked on #3. The merge bot takes #2, and its answer for #3 waits
// on the results of #3's issue. #3's required checks are reported only at an older head. #3's own
// conflict names that answer "whether the merge bot takes #3", and the take of #2 above it names
// it by the bot's words. The replay tries that one answer as one fact, under either name, so it
// does not take two of the facts the replay tries.
func TestTheReplayTriesTheMergeBotsUnreadAnswerForALowerLayerOnce(t *testing.T) {
	t.Parallel()
	const results = "the Dispatch results of #3's issue"
	s := window(
		pull(1, issueAt("ACME", 30)),
		pull(2, issueAt("ACME", 10), layerOf(7, "b3")),
		pull(3, issueAt("ACME", 20), layerOf(7, "main"), checksReadAtOlderHead),
	)
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 3: {Unread: results, ResultsUnread: true}}}
	edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
	tried := mergewindow.ReplayedFacts(s, answer(s, edges...), 1)
	if slices.Contains(tried, results) == slices.Contains(tried, "whether the merge bot takes #3") {
		t.Fatalf("the replay for #1 tries %q; want the bot's answer for #3 once, as %q or as whether the merge bot takes #3", tried, results)
	}
}

// TestAnExcludedUpperLayerLeavesAConfirmedHoldStanding: #2 ranks above #1, conflicts with it and
// holds it. Five more pull requests rank above #1 with their conflict answers out, more facts
// than the replay of unread facts tries, so #1 is Not judged beside its confirmed holder. #9 is
// stacked on #1 with its checks reported only at an older head. While the merge bot takes #9, a
// read of its checks could change the run of #1, so the check does not publish the hold
// (action_required). Once the bot excludes #9's head, #9 lends #1 nothing, and the check
// publishes the hold as a failure titled Held by #2.
func TestAnExcludedUpperLayerLeavesAConfirmedHoldStanding(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{
		pull(1, issueAt("ACME", 30), layerOf(5, "main")),
		pull(2, issueAt("ACME", 10)),
		pull(9, issueAt("ACME", 40), layerOf(5, "b1"), checksReadAtOlderHead),
	}
	takes := map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}, 9: {Take: true}}
	for n := 3; n <= 7; n++ {
		prs = append(prs, pull(n, issueAt("ACME", 8+n)))
		takes[n] = mergewindow.BotTake{Take: true}
	}
	s := window(prs...)
	s.Bot = &mergewindow.BotFacts{Takes: takes}
	a := answerOf(s.BaseSHA, []conflicts.Question{{Head: headOf(1), Protected: headOf(2)}}, edge{headOf(1), headOf(2)})
	h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	if h.Conclusion != "action_required" || v.Kind != mergewindow.NotJudged {
		t.Fatalf("the control: #1's check is %s titled %q, kind %v; want action_required while #9's checks are unread", h.Conclusion, h.Title, v.Kind)
	}
	s.Bot.Excluded = []mergewindow.HeadRef{{Number: 9, Head: headOf(9)}}
	h, v = verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	if h.Conclusion != "failure" || !strings.HasPrefix(h.Title, "Held by #2") || v.Kind != mergewindow.NotJudged {
		t.Fatalf("#1's check is %s titled %q, kind %v; want a failure titled Held by #2 beside the unanswered conflicts", h.Conclusion, h.Title, v.Kind)
	}
}

// TestAnUpperLayerThatGitHubRefusesLendsNoRankInReplay: #3 ranks below #1, its required checks
// are reported only at an older head, and nobody has answered whether #1 conflicts with it. #2,
// stacked on #3, ranks above #1. While #2 is ready, a read of #3's checks can let #3 hold #1 at
// #2's rank, so #1 is Not judged. Once #2 has changes requested, no read lets #2 land or lend #3
// its rank, so #1 is Free and its verdict asks nothing about #3, with or without the merge bot.
func TestAnUpperLayerThatGitHubRefusesLendsNoRankInReplay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		upper func(*mergewindow.PullRequest)
		kind  mergewindow.VerdictKind
	}{
		{"#2 is ready", func(*mergewindow.PullRequest) {}, mergewindow.NotJudged},
		{"#2 has changes requested", changesRequested, mergewindow.Free},
	} {
		for _, bot := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, merge bot %t", row.name, bot), func(t *testing.T) {
				t.Parallel()
				s := window(
					pull(1, issueAt("ACME", 20)),
					pull(2, issueAt("ACME", 10), layerOf(5, "b3"), row.upper),
					pull(3, issueAt("ACME", 30), layerOf(5, "main"), checksReadAtOlderHead),
				)
				if bot {
					takes := map[int]mergewindow.BotTake{1: {Take: true}}
					if row.kind == mergewindow.NotJudged {
						takes[2] = mergewindow.BotTake{Take: true}
					}
					s.Bot = &mergewindow.BotFacts{Takes: takes}
				}
				requireKind(t, mergewindow.Evaluate(s, nil).Heads, 1, row.kind, "")
				if got := asks(s, headOf(1), headOf(3)); got != (row.kind == mergewindow.NotJudged) {
					t.Fatalf("the verdict asks about #3 = %t; want %t", got, row.kind == mergewindow.NotJudged)
				}
			})
		}
	}
}

// TestALowerLayersUnreadAnswerLeavesARunningUpperLayerRunning: #3 ranks below #1 and conflicts
// with it, and #2, stacked on #3, ranks above #1 and is clean against it. The merge bot may hold
// #2 only while its checks run (a running take), so #2 lends #3 no rank whether the bot takes #3
// or not, and #1 is Free either way. While the bot's answer for #3 is unread, the replay of that
// answer must not make the bot take #2 outright: #1 stays Free.
func TestALowerLayersUnreadAnswerLeavesARunningUpperLayerRunning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		take mergewindow.BotTake
	}{
		{"the merge bot takes #3", mergewindow.BotTake{Take: true}},
		{"the merge bot answered that it does not take #3", mergewindow.BotTake{}},
		{"the merge bot's answer for #3 is unread", mergewindow.BotTake{Unread: "the Dispatch results of #3's issue", ResultsUnread: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 20)),
				pull(2, issueAt("ACME", 10), layerOf(5, "b3")),
				pull(3, issueAt("ACME", 30), layerOf(5, "main")),
			)
			running := mergewindow.BotTake{Running: true, Checks: []string{"before_merge"}}
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: running, 3: row.take}}
			a := answerOf(s.BaseSHA, []conflicts.Question{
				{Head: headOf(1), Protected: headOf(2)},
				{Head: headOf(1), Protected: headOf(3)},
			}, edge{headOf(1), headOf(3)})
			requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.Free, freeTitle(1))
		})
	}
}

// TestALowerLayersUnreadAnswerDecidesWhetherTheTopLendsItsRank: #2, #3 and #4 are one stack, from
// the bottom up, at places 40, 30 and 10, and #1 at place 20 conflicts only with #3. Where the
// merge bot takes #2, #3 and #4, #4 lends #3 its rank, and #3 holds #1; where it does not take #2,
// #1 is Free. So while the bot's answer for #2 is unread, #1 is Not judged, with or without a queue
// cap; and so it is where the window has not asked the bot about #3 and #4 yet, since their checks
// are reported only at an older head, whatever the bot answered for #2.
func TestALowerLayersUnreadAnswerDecidesWhetherTheTopLendsItsRank(t *testing.T) {
	t.Parallel()
	const fact = "the Dispatch results of #2's issue"
	take, no, unread := mergewindow.BotTake{Take: true}, mergewindow.BotTake{}, mergewindow.BotTake{Unread: fact, ResultsUnread: true}
	for _, row := range []struct {
		name    string
		takes   map[int]mergewindow.BotTake
		unasked bool
		caps    []int
		kind    mergewindow.VerdictKind
		fact    string
	}{
		{"the merge bot takes #3 and #4, its answer for #2 unread", map[int]mergewindow.BotTake{2: unread, 3: take, 4: take}, false, []int{0, 10}, mergewindow.NotJudged, fact},
		{"#3 and #4 not asked, the answer for #2 unread", map[int]mergewindow.BotTake{2: unread}, true, []int{0}, mergewindow.NotJudged, ""},
		{"#3 and #4 not asked, the merge bot takes #2", map[int]mergewindow.BotTake{2: take}, true, []int{0}, mergewindow.NotJudged, ""},
		{"the merge bot takes every layer", map[int]mergewindow.BotTake{2: take, 3: take, 4: take}, false, []int{0}, mergewindow.Held, ""},
		{"the merge bot does not take #2", map[int]mergewindow.BotTake{2: no, 3: take, 4: take}, false, []int{0}, mergewindow.Free, ""},
	} {
		for _, limit := range row.caps {
			t.Run(fmt.Sprintf("%s, queue cap %d", row.name, limit), func(t *testing.T) {
				t.Parallel()
				var upper []func(*mergewindow.PullRequest)
				if row.unasked {
					upper = append(upper, checksReadAtOlderHead)
				}
				s := window(
					pull(1, issueAt("ACME", 20)),
					pull(2, issueAt("ACME", 40), layerOf(5, "main")),
					pull(3, issueAt("ACME", 30), append(upper, layerOf(5, "b2"))...),
					pull(4, issueAt("ACME", 10), append(upper, layerOf(5, "b3"))...),
				)
				s.QueueCap = limit
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: take}}
				maps.Copy(s.Bot.Takes, row.takes)
				a := answerOf(s.BaseSHA, []conflicts.Question{
					{Head: headOf(1), Protected: headOf(2)},
					{Head: headOf(1), Protected: headOf(3)},
					{Head: headOf(1), Protected: headOf(4)},
				}, edge{headOf(1), headOf(3)})
				verdicts := mergewindow.Evaluate(s, a).Heads
				if row.kind == mergewindow.Held {
					requireKind(t, verdicts, 1, mergewindow.Held, "", 3)
					return
				}
				requireKind(t, verdicts, 1, row.kind, "")
				if _, v := verdictOf(t, verdicts, 1); row.fact != "" && !slices.Contains(v.Unread, row.fact) {
					t.Fatalf("#1 = kind %v, unread %q, line %q; want Not judged on %q", v.Kind, v.Unread, v.Line, row.fact)
				}
			})
		}
	}
}

// TestAnUpperLayerWaitsForEachUnreadFactOfTheLayerBelowIt: #2, #3 and #4 are one stack, from the
// bottom up, at places 40, 30 and 10, and #1 at place 20 conflicts only with #4. The merge bot
// takes #2 and #4, and has not been asked about #3. Where a read of #3 lets the bot take it, #4
// holds #1; where the bot refuses #3, #1 is Free. So while #3's state, its stack or both are
// unread, #1 is Not judged, and the check publishes no hold.
func TestAnUpperLayerWaitsForEachUnreadFactOfTheLayerBelowIt(t *testing.T) {
	t.Parallel()
	take := mergewindow.BotTake{Take: true}
	for _, row := range []struct {
		name   string
		middle func(*mergewindow.PullRequest)
		takes  map[int]mergewindow.BotTake
		kind   mergewindow.VerdictKind
	}{
		{"#3's state and stack are unread", func(p *mergewindow.PullRequest) {
			p.Unread, p.GitHubReadiness = []string{mergewindow.UnreadState, mergewindow.UnreadStack}, nil
		}, map[int]mergewindow.BotTake{1: take, 2: take, 4: take}, mergewindow.NotJudged},
		{"#3's stack is unread", func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} },
			map[int]mergewindow.BotTake{1: take, 2: take, 4: take}, mergewindow.NotJudged},
		{"#3's state is unread", func(p *mergewindow.PullRequest) {
			p.Unread, p.GitHubReadiness = []string{mergewindow.UnreadState}, nil
		}, map[int]mergewindow.BotTake{1: take, 2: take, 4: take}, mergewindow.NotJudged},
		{"#3 is read and the merge bot refuses it", func(*mergewindow.PullRequest) {},
			map[int]mergewindow.BotTake{1: take, 2: take, 3: {}, 4: take}, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 20)),
				pull(2, issueAt("ACME", 40), layerOf(5, "main")),
				pull(3, issueAt("ACME", 30), layerOf(5, "b2"), row.middle),
				pull(4, issueAt("ACME", 10), layerOf(5, "b3")),
			)
			s.Bot = &mergewindow.BotFacts{Takes: row.takes}
			a := answerOf(s.BaseSHA, []conflicts.Question{
				{Head: headOf(1), Protected: headOf(4)},
				{Head: headOf(1), Protected: headOf(2)},
				{Head: headOf(1), Protected: headOf(3)},
			}, edge{headOf(1), headOf(4)})
			requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, row.kind, "")
		})
	}
}

// TestALayerInFlightAddsNoWaitToTheLayersAboveIt: #2, #3 and #4 are one stack, from the bottom
// up, and #1 at place 20 conflicts only with #3, at place 30. #2 is in a merge group in flight,
// with its rank and checks unread, so it lands whatever the merge bot answers. The bot's answer
// for #3 is unread, and the bot holds #4, at place 10, only while its checks run, so #4 lends #3
// no rank whatever the bot answers for #3. No read lets #3 hold #1: #1 is Free.
func TestALayerInFlightAddsNoWaitToTheLayersAboveIt(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 20)),
		pull(2, mergewindow.DeliveryRank{}, layerOf(5, "main"), checksReadAtOlderHead),
		pull(3, issueAt("ACME", 30), layerOf(5, "b2")),
		pull(4, issueAt("ACME", 10), layerOf(5, "b3")),
	)
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}, Takes: map[int]mergewindow.BotTake{
		1: {Take: true},
		3: {Unread: "the Dispatch results of #3's issue", ResultsUnread: true},
		4: {Running: true, Checks: []string{"before_merge"}},
	}}
	a := answerOf(s.BaseSHA, []conflicts.Question{
		{Head: headOf(1), Protected: headOf(3)},
		{Head: headOf(1), Protected: headOf(2)},
		{Head: headOf(1), Protected: headOf(4)},
	}, edge{headOf(1), headOf(3)})
	requireKind(t, mergewindow.Evaluate(s, a).Heads, 1, mergewindow.Free, freeTitle(1))
}

// TestANotJudgedLineNamesAPossibleHolderBesideAConfirmedOne: #1 is held by #2, which the worker
// answered, and the window has no answer about #3, whose required checks GitHub reported only at
// an older head. The head is Held by #2 and the line names #2 as the holder, as main's verdict
// does; it must also keep the relation the judgement recorded for #3, which the reader needs to
// know that the unread fact listed after it belongs to a pull request that may hold #1 too.
func TestANotJudgedLineNamesAPossibleHolderBesideAConfirmedOne(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 10)),
		pull(3, issueAt("ACME", 20), checksReadAtOlderHead))
	a := answer(s, edge{headOf(1), headOf(2)})
	delete(a, mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(3)})
	h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	if v.Kind != mergewindow.NotJudged || h.Title != "Held by #2" || !strings.Contains(v.Line, "#2 merges first") {
		t.Fatalf("#1 = kind %v, title %q, line %q; want Not judged with #2 confirmed as its holder", v.Kind, h.Title, v.Line)
	}
	if v.Asked["the required checks of #3"] != 3 {
		t.Fatalf("the judgement recorded %v; want the required checks of #3 asked about #3", v.Asked)
	}
	if !strings.Contains(v.Line, "cannot tell whether #3 holds it too") {
		t.Fatalf("#1's line = %q; want it to name #3 as a possible holder beside the confirmed #2", v.Line)
	}
}

// TestAHoldWithMoreFactsThanTheReplayTriesKeepsThePossibleHolders: #1 is held by #2, which the
// worker answered, and #3 to #7 conflict with #1 too, each with its required checks reported only
// at an older head. That is more unread facts than the replay tries, so #1 is not judged with #2
// confirmed, and its line must still say that the window cannot tell whether #3 to #7 hold it.
func TestAHoldWithMoreFactsThanTheReplayTriesKeepsThePossibleHolders(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 10))}
	edges := []edge{{headOf(1), headOf(2)}}
	for n := 3; n <= 7; n++ {
		prs = append(prs, pull(n, issueAt("ACME", 17+n), checksReadAtOlderHead))
		edges = append(edges, edge{headOf(1), headOf(n)})
	}
	s := window(prs...)
	h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
	if v.Kind != mergewindow.NotJudged || h.Title != "Held by #2" || len(v.Unread) != 5 {
		t.Fatalf("#1 = kind %v, title %q, unread %q; want Not judged with #2 confirmed and five unread facts", v.Kind, h.Title, v.Unread)
	}
	if v.Asked["the required checks of #3"] != 3 || !strings.Contains(v.Line, "cannot tell whether #3 or #4 or #5 or #6 or #7 holds it too") {
		t.Fatalf("#1 recorded %v, line %q; want each unread fact asked about its pull request, each named in the line", v.Asked, v.Line)
	}
}

// TestANotJudgedCheckNamesAPossibleHolderOnlyWhereAReadCanMakeItHold: the title and the line say
// that the window cannot tell whether a pull request holds the subject only where some outcome of
// the unread fact makes that pull request hold the subject. In each row the subject is Not judged
// on the fact, unless the row says it is free, and the row gives the head's title, which names the
// pull request as a possible holder only where a read can make it hold, and says whether the line
// names it.
//
//   - #2's stack is unread, and #2 is based on the branch of #3, which is at #1's head. Whatever
//     #2's stack reads, #2 lands only through #1's head, so it lands with #1 or not at all. The
//     control is #2 based on the branch of #4, at a head of its own, which can land first.
//   - #2 has no Dispatch issue, and #1's own issue is unread: #1 ranks above #2 or ties with it,
//     and a tie holds nothing. So the window asks nothing about #2 and #1, and #1 waits for its own
//     issue alone, naming no possible holder. The control is #2 with an issue, which may rank
//     above #1: the window asks about the two, and #1 waits for #2's checks too and names #2.
//   - The queue cap has three places. #1 and #4 share a head, and #4 is the upper layer of a stack
//     whose lower layer #5 has a head of its own, so that head needs two places, after #5 has one.
//     #3, which ranks first and whose checks are unread, conflicts with that head. #2, which ranks
//     above #1 and whose checks are unread too, conflicts with #4's landing on its stack but not
//     with #1's, so #2's checks decide only whether #2 takes a place and leaves the head too few.
//     The head is judged at #1's rank, so #2 holds neither #1 nor #4 there. The control is #2
//     that conflicts with #1's landing too.
//   - #2 is a member of a group that the merge bot tests, and the worker's answer about #1 and #2
//     is pending. Such a member holds at any rank, so the answer decides whether #2 holds #1, and
//     the title names #2 for it. The controls are #2 in GitHub's merge queue and #2 out of it, of
//     higher rank and ready: the window does not name either for a conflict answer.
//   - #3 conflicts with #1, the lower layer of a stack whose upper layer #2 ranks first, and the
//     merge bot has not read the results of #2's issue. Where the bot takes #2, #2 lends #1 its
//     rank and #1 holds #3, so #3's title and line name #1 for that fact of #2.
//   - The same stack, where #2's checks were read only at an older head and the merge bot has not
//     said whether it takes #2. Where #2 is a fork, the bot never takes #2, so #2 lends #1 no rank,
//     and #3 is free and its line names no possible holder. Where the queue place of that fork is
//     unread too, it may be in the merge queue, which lands it whatever the bot does, so it may lend
//     #1 its rank and #3's line names #1, for that queue place alone: no read of its checks makes
//     the bot take it. The same holds where its checks are read and the bot's refusal is settled,
//     under a queue cap of 10, and for #2 of this repository whose issue is in Backlog and whose
//     head the bot excluded, with its checks read: only the queue can make it lend. Each has its
//     control with the queue place read, where #3 is free. The control of the stack is #2 with no
//     refusal, where #3 is not judged and its line names #1 for #2's checks. Where #3 is free, the
//     window asks the worker nothing about #3 and #1: no outcome lets #1 hold #3.
//   - The same stack under a queue cap of 10, with the merge bot off, where #2's required check
//     failed at its head and its queue place is unread: only the queue can land #2, so #3 is not
//     judged and its line names #1 for the queue of #2 alone.
//     The control is #2 with its queue place read, which holds nothing, so #3 is free.
//   - #1 is held by #2, which is in the merge queue, and its own issue is unread. #3 has no
//     Dispatch issue and #4 to #7 each have one; all five conflict with #1, and their checks were
//     read only at older heads. That is more facts than the replay tries, so the line keeps the
//     possible holders of the window's judgement: #4 to #7, which may rank above #1, and not #3,
//     which can at best tie with it. The control is #3 with an issue.
//   - #2 conflicts with #1, its own issue is unread, and its required check runs at its head
//     under a running-holder limit, so it holds lower work while the check runs, with the merge
//     bot off and where the bot gives the answer it gives for a rank not read (WouldTake). Where
//     its issue ranks above #1's, it holds #1, so #1 is not judged, and its title and line name
//     #2's issue once, as the one fact that decides it, though both the rank and the bot's answer
//     wait on it. The control is #2 whose check failed, which holds nothing, so #1 is free.
//   - #3 conflicts with #1, the lower layer of a stack whose upper layer #2 ranks first and whose
//     checks were read only at an older head. #1's required check runs under a running-holder
//     limit. Where the merge bot lets #1 hold while it runs (BotTake.Running), a read of #2's
//     checks can make #2 lend #1 its rank, so #3 is not judged and its line names #1. The control
//     is a bot that does not take #1, where #3 is free.
func TestANotJudgedCheckNamesAPossibleHolderOnlyWhereAReadCanMakeItHold(t *testing.T) {
	t.Parallel()
	type named struct {
		title string
		line  bool
	}
	check := func(t *testing.T, s mergewindow.Snapshot, a mergewindow.Answers, subject int, fact string, holder int, want named) {
		t.Helper()
		h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, subject)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, fact) {
			t.Fatalf("#%d = kind %v on %q, title %q; want Not judged on %s", subject, v.Kind, v.Unread, h.Title, fact)
		}
		if line := slices.Contains(possibleHolders(v.Line), holder); h.Title != want.title || line != want.line {
			t.Fatalf("#%d's title %q and line %q; want title %q, and the line naming #%d as a possible holder %t",
				subject, h.Title, v.Line, want.title, holder, want.line)
		}
	}
	t.Run("a stack that lands only through the subject's head", func(t *testing.T) {
		t.Parallel()
		peer := func(base string) mergewindow.Snapshot {
			return window(
				pull(1, issueAt("ACME", 30)),
				pull(2, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
					p.BaseRef, p.StackKnown = base, false
					p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = base, ""
					p.Unread = append(p.Unread, mergewindow.UnreadStack)
				}),
				pull(3, issueAt("ACME", 40), atHead(headOf(1))),
				pull(4, issueAt("ACME", 50)),
			)
		}
		s := peer("b4")
		check(t, s, answer(s, edge{headOf(1), headOf(2)}), 1, "the stack of #2", 2, named{"Not judged: #1 waits for whether #2 holds it; the stack of #2", true})
		s = peer("b3")
		check(t, s, answer(s, edge{headOf(1), headOf(2)}), 1, "the stack of #2", 2, named{"Not judged: #1 waits for the stack of #2", false})
	})
	t.Run("no issue beside the subject's unread issue", func(t *testing.T) {
		t.Parallel()
		peer := func(rank mergewindow.DeliveryRank) (mergewindow.Snapshot, mergewindow.Answers) {
			s := window(
				pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1", LinkUnread: true}),
				pull(2, rank, checksReadAtOlderHead),
			)
			a := answer(s, edge{headOf(1), headOf(2)})
			delete(a, mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(2)})
			return s, a
		}
		s, a := peer(issueAt("ACME", 20))
		check(t, s, a, 1, "the required checks of #2", 2, named{"Not judged: #1 waits for its Dispatch issue", true})
		s, a = peer(noIssue)
		h, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
		if want := []string{"the Dispatch issue of #1"}; v.Kind != mergewindow.NotJudged || !slices.Equal(v.Unread, want) || len(v.Asked) != 0 ||
			h.Title != "Not judged: #1 waits for its Dispatch issue" || asks(s, headOf(1), headOf(2)) {
			t.Fatalf("#1 = kind %v on %q, names %v, title %q, and the window asks about #1 and #2: %t; want Not judged on %q alone, naming no possible holder and asking nothing about #2",
				v.Kind, v.Unread, v.Asked, h.Title, asks(s, headOf(1), headOf(2)), want)
		}
	})
	t.Run("a fact that decides a place under the queue cap, at a head two pull requests share", func(t *testing.T) {
		t.Parallel()
		peer := func(withSubject bool) (mergewindow.Snapshot, mergewindow.Answers) {
			s := capped(3, nil,
				pull(1, issueAt("ACME", 10)),
				pull(2, issueAt("ACME", 5), checksReadAtOlderHead),
				pull(3, issueAt("ACME", 1), checksReadAtOlderHead),
				pull(4, issueAt("ACME", 40), atHead(headOf(1)), layerOf(9, "b5")),
				pull(5, issueAt("ACME", 50), layerOf(9, "main")),
			)
			edges := []edge{{headOf(1), headOf(3)}}
			if withSubject {
				edges = append(edges, edge{headOf(1), headOf(2)})
			}
			a := answer(s, edges...)
			for key, got := range a {
				if key.Below == headOf(5) && key.Head == headOf(1) && key.Protected == headOf(2) {
					got.Verdict, got.Files = conflicts.VerdictConflict, []string{"s.txt"}
					a[key] = got
				}
			}
			return s, a
		}
		s, a := peer(true)
		check(t, s, a, 4, "the required checks of #2", 2, named{"Not judged: #1 waits for whether #2 holds it; the required checks of #2", true})
		s, a = peer(false)
		check(t, s, a, 4, "the required checks of #2", 2, named{"Not judged: #1 waits for the required checks of #2", false})
	})
	t.Run("a holder in a group the merge bot tests whose conflict answer is unread", func(t *testing.T) {
		t.Parallel()
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 40)))
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}, InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}}
		check(t, s, nil, 1, "the conflict of #1 with #2", 2, named{"Not judged: #1 waits for whether #2 holds it; its conflict with #2", true})
		s = window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20), queued))
		check(t, s, nil, 1, "the conflict of #1 with #2", 2, named{"Not judged: #1 waits for its conflict with #2", false})
		s = window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", 20)))
		check(t, s, nil, 1, "the conflict of #1 with #2", 2, named{"Not judged: #1 waits for its conflict with #2", false})
	})
	t.Run("a holder only the replay finds", func(t *testing.T) {
		t.Parallel()
		s := window(
			pull(1, issueAt("ACME", 30), layerOf(5, "main")),
			pull(2, issueAt("ACME", 10), layerOf(5, "b1")),
			pull(3, issueAt("ACME", 20)),
		)
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{
			1: {Take: true}, 2: {Unread: "the Dispatch results of #2's issue"}, 3: {Take: true},
		}}
		check(t, s, answer(s, edge{headOf(3), headOf(1)}), 3, "the Dispatch results of #2's issue", 1,
			named{"Not judged: #3 waits for whether #1 holds it; the Dispatch results of #2's issue", true})
	})
	t.Run("an upper layer the merge bot refuses on its own facts lends no rank", func(t *testing.T) {
		t.Parallel()
		readChecks := func(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks.Commit = p.Head }
		queueUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
		fork := func(p *mergewindow.PullRequest) { p.CrossRepository = true }
		backlog := func(p *mergewindow.PullRequest) { p.IssueBacklog = true }
		settled := func(b *mergewindow.BotFacts) { b.Takes[2] = mergewindow.BotTake{} }
		excluded := func(b *mergewindow.BotFacts) { b.Excluded = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}} }
		type changes = []func(*mergewindow.PullRequest)
		for _, row := range []struct {
			name   string
			change changes
			bot    func(*mergewindow.BotFacts)
			cap    int
			want   mergewindow.VerdictKind
			asked  string
		}{
			{"a control with no refusal", nil, nil, 0, mergewindow.NotJudged, "the required checks of #2"},
			{"a fork", changes{fork}, nil, 0, mergewindow.Free, ""},
			{"a fork whose queue place is unread", changes{fork, queueUnread}, nil, 0, mergewindow.NotJudged, "the queue of #2"},
			{"a fork whose checks are read, the merge bot's refusal settled", changes{fork, readChecks}, settled, 0, mergewindow.Free, ""},
			{"a fork whose checks are read and whose queue place is unread, the merge bot's refusal settled",
				changes{fork, readChecks, queueUnread}, settled, 0, mergewindow.NotJudged, "the queue of #2"},
			{"a fork under a queue cap", changes{fork}, nil, 10, mergewindow.Free, ""},
			{"a fork whose queue place is unread, under a queue cap", changes{fork, queueUnread}, nil, 10, mergewindow.NotJudged, "the queue of #2"},
			{"an excluded head of an issue in Backlog, its checks read", changes{backlog, readChecks}, excluded, 0, mergewindow.Free, ""},
			{"an excluded head of an issue in Backlog, its checks read and its queue place unread",
				changes{backlog, readChecks, queueUnread}, excluded, 0, mergewindow.NotJudged, "the queue of #2"},
		} {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(5, "main")),
				pull(2, issueAt("ACME", 10), append(changes{layerOf(5, "b1"), checksReadAtOlderHead}, row.change...)...),
				pull(3, issueAt("ACME", 20)),
			)
			s.QueueCap = row.cap
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
			if row.bot != nil {
				row.bot(s.Bot)
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(3), headOf(1)})).Heads, 3)
			namesOne := slices.Contains(possibleHolders(v.Line), 1)
			if v.Kind != row.want || namesOne != (row.want == mergewindow.NotJudged) {
				t.Fatalf("%s: #3 = kind %v, title %q, line %q; want kind %v, and the line naming #1 %t",
					row.name, v.Kind, h.Title, v.Line, row.want, row.want == mergewindow.NotJudged)
			}
			if got := asks(s, headOf(3), headOf(1)); got != (row.want == mergewindow.NotJudged) {
				t.Fatalf("%s: the window asks the worker whether #3 conflicts with #1 %t; want %t, since only a rank #2 may lend lets #1 hold #3",
					row.name, got, row.want == mergewindow.NotJudged)
			}
			if row.asked != "" && v.Asked[row.asked] != 1 {
				t.Fatalf("%s: #3 names %v as possible holders by fact; want %q to name #1", row.name, v.Asked, row.asked)
			}
			for fact, n := range v.Asked {
				if row.change != nil && fact != row.asked {
					t.Fatalf("%s: #3 names #%d for %q; only %q can make #2 lend #1 its rank", row.name, n, fact, row.asked)
				}
			}
		}
	})
	t.Run("an upper layer whose required check failed, under a queue cap, with the merge bot off", func(t *testing.T) {
		t.Parallel()
		for _, queueUnread := range []bool{true, false} {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(5, "main")),
				pull(2, issueAt("ACME", 10), layerOf(5, "b1"), failedChecks, func(p *mergewindow.PullRequest) {
					if queueUnread {
						p.Unread = append(p.Unread, mergewindow.UnreadQueue)
					}
				}),
				pull(3, issueAt("ACME", 20)),
			)
			s.QueueCap = 10
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(3), headOf(1)})).Heads, 3)
			want, asked := mergewindow.Free, map[string]int(nil)
			if queueUnread {
				want, asked = mergewindow.NotJudged, map[string]int{"the queue of #2": 1}
			}
			if v.Kind != want || len(v.Asked) != len(asked) || v.Asked["the queue of #2"] != asked["the queue of #2"] {
				t.Fatalf("queue place of #2 unread %t: #3 = kind %v, title %q, names %v; want kind %v, naming %v: only the queue can land #2 and lend #1 its rank",
					queueUnread, v.Kind, h.Title, v.Asked, want, asked)
			}
		}
	})
	t.Run("no issue beside a holder in the queue, past the facts the replay tries", func(t *testing.T) {
		t.Parallel()
		peer := func(rank mergewindow.DeliveryRank) mergewindow.Snapshot {
			prs := []mergewindow.PullRequest{
				pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1", LinkUnread: true}),
				pull(2, issueAt("ACME", 10), queued),
				pull(3, rank, checksReadAtOlderHead),
			}
			for n := 4; n <= 7; n++ {
				prs = append(prs, pull(n, issueAt("ACME", 10*n), checksReadAtOlderHead))
			}
			return window(prs...)
		}
		for _, row := range []struct {
			rank  mergewindow.DeliveryRank
			named bool
		}{{issueAt("ACME", 30), true}, {noIssue, false}} {
			s := peer(row.rank)
			var edges []edge
			for n := 2; n <= 7; n++ {
				edges = append(edges, edge{headOf(1), headOf(n)})
			}
			const fact = "the required checks of #3"
			_, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
			if row.named {
				check(t, s, answer(s, edges...), 1, fact, 3, named{"Not judged: #1 waits for its Dispatch issue", true})
			} else {
				if v.Kind != mergewindow.NotJudged || slices.Contains(v.Unread, fact) || slices.Contains(possibleHolders(v.Line), 3) {
					t.Fatalf("#1 = kind %v on %q, line %q; want Not judged, with no %s and no #3 named", v.Kind, v.Unread, v.Line, fact)
				}
				if asks(s, headOf(1), headOf(3)) {
					t.Fatalf("the window asks whether #1 conflicts with #3, which has no issue and is neither queued nor in flight")
				}
			}
			if got := possibleHolders(v.Line); len(got) < 4 || !slices.Equal(got[len(got)-4:], []int{4, 5, 6, 7}) {
				t.Fatalf("#1's line %q names %v as possible holders; want #4 to #7 among them", v.Line, got)
			}
		}
	})
	t.Run("a pull request that holds lower work while its check runs, its issue unread", func(t *testing.T) {
		t.Parallel()
		const issue = "the Dispatch issue of #2"
		for _, row := range []struct {
			name       string
			conclusion string
			bot        bool
			want       mergewindow.VerdictKind
		}{
			{"its check runs", "", false, mergewindow.NotJudged},
			{"its check failed", "FAILURE", false, mergewindow.Free},
			{"its check runs and the merge bot has not read its rank", "", true, mergewindow.NotJudged},
			{"its check failed and the merge bot has not read its rank", "FAILURE", true, mergewindow.Free},
		} {
			s := window(pull(1, issueAt("ACME", 30)), pull(2, mergewindow.DeliveryRank{Unread: issue, LinkUnread: true}, func(p *mergewindow.PullRequest) {
				run := &p.GitHubReadiness.HeadChecks.Contexts[0]
				run.State, run.Conclusion = "IN_PROGRESS", ""
				if row.conclusion != "" {
					run.State, run.Conclusion = "COMPLETED", row.conclusion
				}
				p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			}))
			s.RunningHolderLimit = 90 * time.Minute
			if row.bot {
				take := (mergebot.View{Bot: &mergebot.Bot{}}).WouldTake(t.Context(), s, s.PullRequests[1], s.BaseSHA)
				if take.Take || take.Running || take.Unread == "" {
					t.Fatalf("%s: the merge bot answers %+v for #2; want an unread answer, since #2's rank is not read", row.name, take)
				}
				s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: take}}
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
			asked := false
			for _, n := range v.Asked {
				asked = asked || n == 2
			}
			named := slices.Contains(possibleHolders(v.Line), 2)
			if v.Kind != row.want || asked != (row.want == mergewindow.NotJudged) || named != asked {
				t.Fatalf("%s: #1 = kind %v, title %q, line %q, names %v; want kind %v, and #2 named %t",
					row.name, v.Kind, h.Title, v.Line, v.Asked, row.want, row.want == mergewindow.NotJudged)
			}
			if row.want == mergewindow.NotJudged && (!slices.Equal(v.Unread, []string{issue}) || len(v.Asked) != 1) {
				t.Fatalf("%s: #1 is not judged on %q, naming %v; want it not judged on %q alone, which both #2's rank and the merge bot's answer wait on",
					row.name, v.Unread, v.Asked, issue)
			}
		}
	})
	t.Run("a running holder that an upper layer's unread checks would lend a rank", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			take mergewindow.BotTake
			want mergewindow.VerdictKind
		}{
			{"the merge bot lets it hold while its check runs", mergewindow.BotTake{Running: true}, mergewindow.NotJudged},
			{"the merge bot does not take it", mergewindow.BotTake{}, mergewindow.Free},
		} {
			s := window(
				pull(1, issueAt("ACME", 30), layerOf(5, "main"), func(p *mergewindow.PullRequest) {
					p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
					p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
				}),
				pull(2, issueAt("ACME", 10), layerOf(5, "b1"), checksReadAtOlderHead),
				pull(3, issueAt("ACME", 20)),
			)
			s.RunningHolderLimit = 90 * time.Minute
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: row.take, 3: {Take: true}}}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(3), headOf(1)})).Heads, 3)
			named := slices.Contains(possibleHolders(v.Line), 1)
			if v.Kind != row.want || named != (row.want == mergewindow.NotJudged) {
				t.Fatalf("%s: #3 = kind %v, title %q, line %q, names %v; want kind %v, and the line naming #1 %t",
					row.name, v.Kind, h.Title, v.Line, v.Asked, row.want, row.want == mergewindow.NotJudged)
			}
		}
	})
}

func possibleHolders(line string) []int {
	_, clause, found := strings.Cut(line, "annot tell whether ")
	if !found {
		return nil
	}
	clause, _, _ = strings.Cut(clause, " holds it")
	var numbers []int
	for _, name := range strings.Split(clause, " or ") {
		var n int
		if _, err := fmt.Sscanf(name, "#%d", &n); err == nil {
			numbers = append(numbers, n)
		}
	}
	return numbers
}

// TestTheMergeBotAndTheWindowShareTheBotsRefusals: a refusal of the merge bot that rests on a
// pull request's own facts (mergewindow.BotRefuses) reaches every caller. #1 conflicts with #2,
// which ranks above it and whose checks were read only at an older head. The bot leaves #2 out
// with the refusal as its reason, and while #2's required check runs at its head the bot gives it
// no running take either (BotTake.Running). With every conflict answered, the window frees #1,
// since the bot never takes #2 and so #2 holds nothing. Where #1's conflict with #3 is not
// answered, #1 is not judged on that conflict, and it waits on no fact of #2: its unread facts do
// not hold the required checks of #2, and the line does not say that the window cannot tell
// whether #2 holds it. The rows are a fork, an issue key that names no issue, and a refusal this
// test adds to the predicate, which a caller sees only where it asks BotRefuses. A pull request
// whose issue key names no issue has no Dispatch issue, so its own rank never lets it hold #1:
// that row checks the bot alone, and the refusal this test adds shows that the window asks the
// same predicate. The control is #2 with no refusal, whose issue's results are read with the
// owner's acceptance passed: the bot leaves it out on its unread checks, gives it a running take
// while its check runs, and the window does not judge #1, waits on the required checks of #2 and
// names #2 in both cases.
//
// Not parallel: the refusal it adds holds for the whole package until it ends.
func TestTheMergeBotAndTheWindowShareTheBotsRefusals(t *testing.T) {
	const added, label = mergewindow.BotRefusal("refused_by_this_test"), "refused by this test"
	mergewindow.AddBotRefusal(t, added, func(p mergewindow.PullRequest) bool { return slices.Contains(p.Labels, label) })
	for _, row := range []struct {
		name    string
		change  func(*mergewindow.PullRequest)
		refusal mergewindow.BotRefusal
		window  bool
	}{
		{"no refusal", func(*mergewindow.PullRequest) {}, "", true},
		{"a fork", func(p *mergewindow.PullRequest) { p.CrossRepository = true }, mergewindow.BotRefusesFork, true},
		{"an issue key that names no issue", func(p *mergewindow.PullRequest) {
			p.ClaimIssueMissing, p.Rank = true, mergewindow.DeliveryRank{Known: true}
		}, mergewindow.BotRefusesUnknownIssue, false},
		{"a refusal added to the predicate", func(p *mergewindow.PullRequest) { p.Labels = []string{label} }, added, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			peer := pull(2, issueAt("ACME", 20), row.change, checksReadAtOlderHead)
			s := window(pull(1, issueAt("ACME", 30)), peer)
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
			if got := mergewindow.BotRefuses(peer); got != row.refusal {
				t.Fatalf("BotRefuses(#2) = %q, want %q", got, row.refusal)
			}
			want := mergebot.LeftOutFactNotRead
			if row.refusal != "" {
				want = mergebot.LeftOutReason(row.refusal)
			}
			got := mergebot.Ready(peer, mergewindow.Admission{Number: 2, Head: peer.Head, Kind: mergewindow.Free}, mergebot.IssueResults{},
				s.DefaultBranch, s.BaseSHA, 0)
			if got.Reason != want {
				t.Fatalf("the merge bot leaves #2 out for %q, want %q", got.Reason, want)
			}
			running := pull(2, issueAt("ACME", 20), row.change, func(p *mergewindow.PullRequest) {
				p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
			})
			rs := mergewindow.Snapshot{Repo: s.Repo, DefaultBranch: s.DefaultBranch, BaseSHA: s.BaseSHA, PullRequests: []mergewindow.PullRequest{running}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{s.Repo: mergebot.ModePrint},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}, nil
				},
			}
			if take := (mergebot.View{Bot: bot}).WouldTake(t.Context(), rs, running, rs.BaseSHA); take.Take || take.Running != (row.refusal == "") {
				t.Fatalf("while its required check runs, the merge bot answers %+v for #2; want a running take %t", take, row.refusal == "")
			}
			if !row.window {
				return
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
			wantKind, title := mergewindow.Free, freeTitle(1)
			if row.refusal == "" {
				wantKind, title = mergewindow.NotJudged, "Not judged: #1 waits for whether #2 holds it; the required checks of #2"
			}
			if inLine := slices.Contains(possibleHolders(v.Line), 2); v.Kind != wantKind || h.Title != title || inLine != (row.refusal == "") {
				t.Fatalf("where the replay runs, #1 = kind %v, title %q, line %q; want kind %v, title %q, and the line naming #2 as a possible holder %t",
					v.Kind, h.Title, v.Line, wantKind, title, row.refusal == "")
			}
			s = window(pull(1, issueAt("ACME", 30)), peer, pull(3, issueAt("ACME", 10)))
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 3: {Take: true}}}
			a := answer(s, edge{headOf(1), headOf(2)})
			delete(a, mergewindow.ConflictKey{Base: s.BaseSHA, Head: headOf(1), Protected: headOf(3)})
			h, v = verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
			unread := slices.Contains(v.Unread, "the required checks of #2")
			if inLine := slices.Contains(possibleHolders(v.Line), 2); v.Kind != mergewindow.NotJudged || unread != (row.refusal == "") || inLine != (row.refusal == "") {
				t.Fatalf("with #1's conflict with #3 unanswered, #1 = kind %v on %q, title %q, line %q; want Not judged, waiting on the required checks of #2 and the line naming #2 as a possible holder %t",
					v.Kind, v.Unread, h.Title, v.Line, row.refusal == "")
			}
		})
	}
}
