package mergewindow_test

import (
	"strings"
	"testing"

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
// those checks at. A ready #1 waits for that read. A refusal that Dispatch read gets no wait:
// GitHub reports that #1 conflicts with its base, or a required check of #1's own failed, so the
// window publishes at once and the label follows the refusal.
func TestARefusedPullRequestGetsNoWaitForAPeerRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest)
		wait   bool
	}{
		{"ready", func(*mergewindow.PullRequest) {}, true},
		{"GitHub reports a conflict with its base", answeredConflicting, false},
		{"its own required check failed", failedChecks, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(
				pull(1, issueAt("ACME", 30), row.change),
				pull(2, issueAt("ACME", 20), checksReadAtOlderHead),
			)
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
		name    string
		peer    mergewindow.DeliveryRank
		journal string
		lower   mergewindow.VerdictKind
	}{
		{"#3's Dispatch issue is unread: #2 is judged Not judged and journalled unread",
			mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3", LinkUnread: true},
			"unread", mergewindow.NotJudged},
		{"#3 is read below #1: #2 is judged a conflict with main and journalled free",
			issueAt("ACME", 50), "free", mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, a := build(row.peer)
			e := mergewindow.Evaluate(s, a)
			if _, v := verdictOf(t, e.Heads, 2); v.Kind != mergewindow.ConflictsWithBase {
				t.Fatalf("published #2 = kind %v on %q; want a conflict with main in both rows", v.Kind, v.Unread)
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
//     of the repository, so no read makes #2 a holder.
//   - #2's body declares an issue key that names no issue of the repository, read and settled,
//     while its checks are unread: the merge bot leaves such a pull request out.
//   - The merge bot refused #2 on every fact it reads (Take false, nothing unread) while its
//     checks are unread: a read of the checks changes none of those facts, so #2 holds nothing,
//     and #1 is Free where the worker answers that #2 conflicts with it. Beside #3, which the bot
//     takes while its checks are unread and which conflicts with #1 too, #1 is Not judged and its
//     line names #3 alone as a pull request that may hold it. The control is #2 the bot takes.
//   - The merge bot excluded #2 at its head while its checks and the worker's answer about #1 and
//     #2 are unread: the bot takes no head it excluded. The control is an exclusion of an older
//     head of #2, which does not bind this one.
//
// One row runs the other way. A merge group the bot has in flight holds what it conflicts with
// whatever GitHub says of its review, so the window still asks about #2 in flight while GitHub
// reports changes requested at its head, and #1 is Not judged on that conflict while the
// worker's answer is pending. Its control is #2 in flight with its effective rules and checks
// unread, which is named.
func TestANotJudgedCheckNamesNoPullRequestAReadCannotMakeReady(t *testing.T) {
	t.Parallel()
	named := func(t *testing.T, s mergewindow.Snapshot, pending bool) bool {
		t.Helper()
		a := answer(s, edge{headOf(1), headOf(2)})
		if pending {
			a = nil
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
		requireKind(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1, mergewindow.Free, freeTitle(1))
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
		if !named(t, peer(false), false) {
			t.Error("the control, #2 of this repository with its checks unread, is not named: a read of those checks can make it a holder")
		}
		if named(t, peer(true), false) {
			t.Error("#2 is named while its head branch is in a fork: the merge bot takes only branches of the repository, whatever its checks say")
		}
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
		if !named(t, peer(false), false) {
			t.Error("the control, #2 whose issue key names an issue, with its checks unread, is not named: a read of those checks can make it a holder")
		}
		if named(t, peer(true), false) {
			t.Error("#2 is named while its issue key names no issue: the merge bot leaves it out whatever its checks say")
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
		requireKind(t, mergewindow.Evaluate(peer(false), answer(peer(false), edge{headOf(1), headOf(2)})).Heads, 1, mergewindow.Free, freeTitle(1))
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
		if named(t, peer(headOf(2)), true) {
			t.Error("#2 is named while the merge bot excluded its head: the bot takes no head it excluded, whatever its checks say")
		}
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
		h, v := verdictOf(t, mergewindow.Evaluate(s, nil).Heads, 1)
		if want := "Not judged: #1 waits for its conflict with #2"; v.Kind != mergewindow.NotJudged || h.Title != want {
			t.Fatalf("#1 = kind %v on %q, title %q; want Not judged with title %q while the answer about #2 in flight is pending", v.Kind, v.Unread, h.Title, want)
		}
	})
}

// TestANotJudgedCheckNamesNoPullRequestTheMergeBotRefusedBesideAnUnreadStack: #2 is the upper
// layer of a stack whose run its stack does not show, since its lower layer #3 is of another
// stack, and the worker answers that #1 adds a conflict to #2. #1 is Not judged on the stack of
// #2 in each row. Where the merge bot takes #2, a read of the stack can make #2 a holder, so the
// title names #2 as a pull request that may hold #1. Where the bot refused #2 on every fact it
// reads (Take false, nothing unread), no read makes #2 a holder, and the title must not name it.
// The second row fails where ruledOut drops the clause that rules out a settled refusal of the
// merge bot.
func TestANotJudgedCheckNamesNoPullRequestTheMergeBotRefusedBesideAnUnreadStack(t *testing.T) {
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
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: row.take}, 3: {}}}
			if !asks(s, headOf(1), headOf(2)) {
				t.Fatal("the window does not ask about the conflict of #1 with #2, whose stack run is unread")
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edge{headOf(1), headOf(2)})).Heads, 1)
			if v.Kind != mergewindow.NotJudged || !strings.Contains(h.Title, "the stack of #2") {
				t.Fatalf("#1 = kind %v, title %q; want Not judged on the stack of #2", v.Kind, h.Title)
			}
			if named := strings.Contains(h.Title, "whether #2 holds it"); named != row.take {
				t.Fatalf("#1 title = %q, names #2 as a possible holder: %t, want %t", h.Title, named, row.take)
			}
		})
	}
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
