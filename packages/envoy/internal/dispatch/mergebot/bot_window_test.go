package mergebot_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// botWindow is the merge window end to end (mergewindowtest.Harness) with the merge bot set as its
// evaluator's hook, counted: #1, of issue ACME-1 at P2, opened on main at head, approved there,
// its checks settled clean and GitHub answering it MERGEABLE, so the window frees it and every
// readiness fact holds at its head. The bot records on the harness's database, reads GitHub
// through gh, and reads every issue's results from results, which passes until a test fails it.
type botWindow struct {
	h       *mergewindowtest.Harness
	bot     *mergebot.Bot
	store   *mergebotstore.Store
	gh      *fakeReads
	head    string
	hooked  atomic.Int32
	mu      sync.Mutex
	failing bool
	// undecided has results fail c-ready as a check the listener's CI record cannot decide yet.
	undecided bool
	// records is the CI record keys each results read answers it folded.
	records []string
	asked   int
}

// newBotWindow is botWindow with the bot in mode. The head's first record holds no run of each
// check lacks names: the window's view keeps a run it saw, so a later record cannot take it away.
func newBotWindow(t *testing.T, mode string, lacks ...string) *botWindow {
	t.Helper()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	h := mergewindowtest.NewHarness(t, database)
	w := &botWindow{h: h, store: mergebotstore.New(database.Pool), gh: newFakeReads(t)}
	w.head = h.Commit(h.Origin.SHA("main"), "p edits p", map[string]string{"p.txt": "p\n"})
	h.Issue("ACME-1", "ACME", 2, "M")
	h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ('ACME-1', now(), true, true)`)
	h.OpenLinked(1, "ACME-1", w.head, "b1", "main")
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
	h.Approve(1, w.head)
	h.CI.Failed(w.head, "pr-title", "private-names")
	if len(lacks) > 0 {
		h.CI.Lacks(w.head, lacks...)
		h.SettleAsRecorded(1, w.head)
	} else {
		h.Settle(1, w.head)
	}
	h.Reconcile()
	w.bot = &mergebot.Bot{Modes: mergebot.Modes{mergewindowtest.Repo: mode}, GroupSizes: mergebot.GroupSizes{mergewindowtest.Repo: 4}, Store: w.store, GitHub: w.gh, Now: h.Clock.Now,
		Results: func(_ context.Context, issue, head, _, _ string, _ int) (mergebot.IssueResults, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.asked++
			if w.undecided {
				return mergebot.IssueResults{Read: true, Failing: []string{"c-ready"}, RecordUndecided: []string{"c-ready"}, RecordKeys: w.records}, nil
			}
			if w.failing {
				return mergebot.IssueResults{Read: true, Failing: []string{"c-ready"}, RecordKeys: w.records}, nil
			}
			return mergebot.IssueResults{Read: true, RecordKeys: w.records}, nil
		}}
	h.Evaluator.OnPass = w.bot.OnPass
	h.Evaluator.WantsJudgement = w.bot.WantsJudgement
	h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		w.hooked.Add(1)
		w.bot.OnEvaluation(ctx, repo, s, e)
	}
	return w
}

// groups is every group the bot recorded of the harness's repository today, oldest first.
func (w *botWindow) groups(t *testing.T) []mergebot.Group {
	t.Helper()
	var day time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	groups, err := w.store.DayGroups(t.Context(), mergewindowtest.Repo, day)
	if err != nil {
		t.Fatal(err)
	}
	return groups
}

// requireHooked fails t unless the window has called the bot's hook n times: each a pass that
// judged the repository.
func (w *botWindow) requireHooked(t *testing.T, step string, n int32) {
	t.Helper()
	if got := w.hooked.Load(); got != n {
		t.Fatalf("%s: the window called the bot's hook %d times; want %d", step, got, n)
	}
}

// A pass of the window that judges the repository records one group: #1 at its head, in print
// mode, on main's head, at the configured size N. A bot whose hook is not set by
// the pass, or that records nothing at its step, fails.
func TestMergeBotRecordsOneGroupForAPassThatJudges(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)

	w.h.Pass()
	w.bot.Step(t.Context())

	w.requireHooked(t, "the pass", 1)
	groups := w.groups(t)
	if len(groups) != 1 {
		t.Fatalf("the bot recorded %d groups for one pass that judged; want 1: %+v", len(groups), groups)
	}
	g := groups[0]
	if !slices.Equal(botMembers(g), []int{1}) || g.Members[0].Head != w.head || g.Mode != mergebot.ModePrint ||
		g.BaseSHA != w.h.Origin.SHA("main") || g.Size != 4 || len(g.LeftOut) != 0 {
		t.Fatalf("the group recorded is %+v; want #1 at %s alone, print mode, on main's head %s, size %d, nothing left out",
			g, w.head, w.h.Origin.SHA("main"), 4)
	}
}

func TestMergeBotReadsResultsForTheAdmittedPullRequest(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.bot.Results = func(_ context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
		if issue != "ACME-1" || head != w.head || repo != mergewindowtest.Repo || base != w.h.Origin.SHA("main") || number != 1 {
			return mergebot.IssueResults{Read: true, Failing: []string{"wrong-pull-request"}}, nil
		}
		return mergebot.IssueResults{Read: true}, nil
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) {
		t.Fatalf("results read for the admitted pull request recorded %+v; want #1 admitted", groups)
	}
}

// A second pass that judges the repository again with the same inputs, as the first pass of a
// new release does (mergewindow.Evaluator.Build), builds the same group and records none. A bot
// that records each group it builds fails.
func TestMergeBotRecordsNoGroupForARepeatPassWithTheSameInputs(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())

	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	w.bot.Step(t.Context())

	w.requireHooked(t, "the second pass, of another release", 2)
	if groups := w.groups(t); len(groups) != 1 {
		t.Fatalf("the bot recorded %d groups for two passes that judged the same inputs; want 1: %+v", len(groups), groups)
	}
}

// A change to issue results re-decides the group even when the window has no new judgement.
func TestMergeBotRecordsChangedResultsWithoutANewWindowJudgement(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())

	w.mu.Lock()
	w.failing = true
	w.mu.Unlock()
	w.h.Clock.Advance(2 * time.Minute)
	w.h.Pass()
	w.bot.Step(t.Context())

	w.requireHooked(t, "the second pass, with nothing it reads changed", 1)
	if groups := w.groups(t); len(groups) != 2 || len(groups[1].Members) != 0 ||
		len(groups[1].LeftOut) != 1 || groups[1].LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("changed results recorded %+v; want a second group with #1 left out", groups)
	}
}

// With the repository's mode off, a pass that judges it records nothing, reads no issue's results
// and reads nothing of GitHub. A bot that keeps an evaluation of a repository in mode off fails.
func TestMergeBotRecordsNothingInModeOff(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModeOff)

	w.h.Pass()
	w.bot.Step(t.Context())

	w.requireHooked(t, "the pass", 1)
	if groups := w.groups(t); len(groups) != 0 {
		t.Fatalf("the bot in mode off recorded %+v; want nothing", groups)
	}
	w.mu.Lock()
	asked := w.asked
	w.mu.Unlock()
	if reads := w.gh.reads(); asked != 0 || len(reads) != 0 {
		t.Fatalf("the bot in mode off read %d issues' results and %v of GitHub; want nothing", asked, reads)
	}
}

// The bot's hook only keeps the evaluation: its loop reads GitHub outside the pass, so no pass
// waits for those reads. Here a queue read held #9 and the next did not, so the bot's step reads
// #9 of GitHub, and GitHub holds that read. While it is held, a second pass that judges the
// repository calls the hook and returns. A hook that runs the bot's step itself holds the first
// pass on the read, and the test runs out of its deadline.
func TestTheMergeBotsHookHoldsNoPassWhileItsGitHubReadsWait(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.bot.TimeoutClock = clocktest.New(w.h.Clock.Now())
	now := w.h.Clock.Now()
	queueRead(t, w.h.Store.Pool, mergewindowtest.Repo, now.Add(-time.Hour), group("g9", 1, 9))
	queueRead(t, w.h.Store.Pool, mergewindowtest.Repo, now.Add(-59*time.Minute))
	w.gh.pulls[9] = mergebot.PullRequestState{Head: botHead(9)}
	hold, arrived := make(chan struct{}), make(chan string, 16)
	w.gh.mu.Lock()
	w.gh.hold, w.gh.arrived = hold, arrived
	w.gh.mu.Unlock()
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		w.bot.Run(ctx)
	}()
	t.Cleanup(func() {
		close(hold)
		stop()
		<-ran
	})

	testwait.Returns(t, "the first pass", func() { w.h.Pass() })
	if read := testwait.Receive(t, "the bot's read of #9 of GitHub", arrived); read != "pull 9" {
		t.Fatalf("the bot's first read of GitHub was %q; want pull 9", read)
	}
	w.h.Evaluator.Build = "another release"
	testwait.Returns(t, "the second pass, while the bot's read of GitHub is held", func() { w.h.Pass() })

	w.requireHooked(t, "both passes", 2)
}
