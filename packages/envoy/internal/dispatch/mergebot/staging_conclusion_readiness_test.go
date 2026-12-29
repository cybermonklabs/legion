package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestStagingNonHoldReadinessIsJudgedAtConclusion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"ready_control", "recovers", "still_not_ready", "unreadable_results", "unread_results", "unreadable_checks", "missing_member"} {
		t.Run(kind, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			pr := &r.readiness.Snapshot.PullRequests[0]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
			pr.FailedChecks, pr.RunningChecks = []string{"lint"}, []string{"slow"}
			publishOpenGate(t, r, "TEST-1")
			failed, unread, readErr, reads := false, false, false, 0
			r.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				reads++
				if issue != "TEST-1" || head != "head-1" || repo != stagingRepo || base != "base" || number != 1 {
					t.Errorf("readiness was not read at the staged pull request, head and base: %s #%d %s %s %s", issue, number, head, repo, base)
				}
				if readErr {
					return mergebot.IssueResults{}, errors.New("gate read unavailable")
				}
				out := mergebot.IssueResults{Read: !unread}
				if failed {
					out.Failing = []string{"before_merge"}
				}
				return out, nil
			}
			r.step(t)
			if kind != "ready_control" {
				failed = true
				r.group.Members = r.group.Members[1:]
				r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutIssueResultsNotPassed}}
				r.recordGroup(t)
			}
			r.step(t)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 || len(st.Cancels) != 0 || reads != 0 {
				t.Fatalf("a non-hold lapse interrupted the running commit: %+v, gate reads=%d", st, reads)
			}
			if kind == "recovers" || kind == "ready_control" {
				failed = false
			}
			switch kind {
			case "unreadable_results":
				failed, readErr = false, true
			case "unread_results":
				failed, unread = false, true
			case "unreadable_checks":
				failed = false
				pr.Unread = []string{mergewindow.UnreadChecks}
			case "missing_member":
				failed = false
				r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[1:]
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			want := mergebot.StagingNotReady
			if kind == "ready_control" || kind == "recovers" {
				want = mergebot.StagingPassed
			}
			if st.Verdict != want {
				t.Fatalf("conclusion verdict=%s, want %s; %s", st.Verdict, want, r.logs.String())
			}
			if (kind == "ready_control" || kind == "recovers" || kind == "still_not_ready" || kind == "unreadable_results" || kind == "unread_results") && reads == 0 {
				t.Fatal("the conclusion reused old readiness without a fresh issue-result read")
			}
		})
	}
}

func TestStagingConclusionRechecksTheClaimedIssue(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	publishOpenGate(t, r, "CLAIM-1")
	publishOpenGate(t, r, "BROAD-1")
	now := time.Now()
	broad := "BROAD-1"
	pr := &r.readiness.Snapshot.PullRequests[0]
	url := "https://github.com/" + stagingRepo + "/pull/1"
	if err := delivery.UpsertPullRequestHead(t.Context(), r.p, nil, delivery.PullRequestHead{
		Repo: stagingRepo, Number: 1, HeadSHA: pr.Head, HeadRef: "impl", BaseRef: botBranch, State: "open",
		IssueKey: &broad, URL: url, CheckedAt: &now, AttributionComplete: true, AttributionSource: "title",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind) values ('CLAIM-1', $1, 'url')`, url); err != nil {
		t.Fatal(err)
	}
	snapshot, err := delivery.NewAttributor().LoadEveryWindowSnapshot(t.Context(), r.p, stagingRepo, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 1 || snapshot.PullRequests[0].Rank.IssueKey != "CLAIM-1" {
		t.Fatalf("snapshot = %+v, want one member claimed by CLAIM-1", snapshot.PullRequests)
	}
	pr.Rank = snapshot.PullRequests[0].Rank
	r.b.Results = func(_ context.Context, issue, _, _, _ string, number int) (mergebot.IssueResults, error) {
		if issue != "CLAIM-1" || number != 1 {
			t.Errorf("the conclusion asked for %s on #%d, want CLAIM-1 on #1", issue, number)
			return mergebot.IssueResults{Read: true}, nil
		}
		return mergebot.IssueResults{Read: true, Failing: []string{"before_merge"}}, nil
	}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	st := r.first(t)
	if st.Verdict != mergebot.StagingNotReady {
		t.Fatalf("the claimed issue's failing result ended staging with %s, want not_ready", st.Verdict)
	}
	if got := departures(t, r, st.ID)[1]; got.issue != "CLAIM-1" || got.test != "issue_results_not_passed" {
		t.Fatalf("departure = %+v, want CLAIM-1 and issue_results_not_passed", got)
	}
}

func TestStagingReadyAtConclusionRefusesAnUnreadDefaultBranch(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.g.jobs[100] = []mergebot.RunJob{{Name: "test-arm64 (1)", Status: "in_progress"}}
	r.step(t)
	r.readiness.Snapshot.DefaultBranch = ""
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingNotReady {
		t.Fatalf("unread default branch ended staging with %s, want not_ready", st.Verdict)
	}
}

func TestStagingMovedHeadAtConclusionKeepsItsExistingVerdict(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	pr := &r.readiness.Snapshot.PullRequests[0]
	pr.Head = "head-1-new"
	pr.Rank.HasIssue = true
	pr.Unread = []string{mergewindow.UnreadChecks}
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		t.Error("a moved head was treated as a still-current staging readiness case")
		return mergebot.IssueResults{}, errors.New("new head has no staged readiness")
	}
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || st.Members[0].Head != "head-1" || len(st.Pushes) != 1 {
		t.Fatalf("a moved head changed the original staging's outcome: %+v", st)
	}
}

func TestStagingConclusionWithoutAJudgedWindowWaitsAndResumes(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
	r.g.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
		t.Fatalf("absence of a boot judgement discarded the concluded run: %+v", st)
	}
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 {
		t.Fatalf("the saved conclusion did not resume after its judgement arrived: %+v", st)
	}
}

func TestStagingConclusionKeepsCompletedRunDuringPeerRead(t *testing.T) {
	t.Parallel()
	t.Run("recovers", func(t *testing.T) { testStagingPeerRead(t, false) })
	t.Run("expires", func(t *testing.T) { testStagingPeerRead(t, true) })
}

type stagingWindowBotView struct {
	mergewindow.BotView
	unread bool
}

func (v *stagingWindowBotView) Facts(ctx context.Context, s mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	if v.unread {
		return nil, errors.New("bot facts read timed out")
	}
	return v.BotView.Facts(ctx, s)
}

// stagedWindow is a window in stage mode whose one ready member the bot staged, with the staging's
// run in flight. view.unread holds back the bot's own facts and unreadGitHub the repository read,
// either of which leaves a pass unable to judge. receives is the bot process the window's
// evaluations reach, and seen and seenAt are the last of them with the bot's own time for it.
type stagedWindow struct {
	*botWindow
	builder      *stagingBuilder
	reads        *stagingReads
	view         *stagingWindowBotView
	receives     *mergebot.Bot
	staged       mergebot.Staging
	unreadGitHub bool
	seen         mergewindow.Evaluation
	seenAt       time.Time
}

func newStagedWindow(t *testing.T) *stagedWindow {
	t.Helper()
	w := newBotWindow(t, mergebot.ModeStage)
	w.h.Clock = clocktest.New(w.h.Clock.Now().UTC().Truncate(time.Microsecond))
	w.h.Evaluator.Clock = w.h.Clock
	w.bot.Now = w.h.Clock.Now
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
	w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
	x := &stagedWindow{botWindow: w, builder: builder, reads: reads, receives: w.bot,
		view: &stagingWindowBotView{BotView: mergebot.View{Bot: w.bot, Store: w.store}}}
	w.h.Evaluator.Bot = x.view
	load := w.h.Evaluator.Load
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		if x.unreadGitHub {
			s.Unread = "the GitHub repository read is unavailable"
		}
		return s, err
	}
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		x.seen, x.seenAt = e, w.h.Clock.Now().UTC()
		x.receives.OnEvaluation(ctx, repo, s, e)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	staged, _, active, err := w.store.InFlightStaging(t.Context(), mergewindowtest.Repo)
	if err != nil || !active || len(staged.Pushes) != 1 || len(staged.Members) != 1 || staged.Members[0].Head != w.head {
		t.Fatalf("the ready member did not start a staging: %+v, active=%t err=%v", staged, active, err)
	}
	x.staged = staged
	return x
}

// restarted answers another bot process of the same repository, store and reads, and sends the
// window's evaluations to it: a restart keeps no wait of the process before it.
func (x *stagedWindow) restarted() *mergebot.Bot {
	fresh := &mergebot.Bot{
		Modes: mergebot.Modes{mergewindowtest.Repo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{mergewindowtest.Repo: 4},
		Store: x.store, GitHub: x.gh, Now: x.h.Clock.Now, Stagings: x.store, StagingGitHub: x.reads,
		Builder: x.builder, Tokens: &stagingTokens{},
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		},
	}
	x.view.BotView = mergebot.View{Bot: fresh, Store: x.store}
	x.receives = fresh
	return fresh
}

// step runs one step of b and one staging step, as the bot's loop does.
func (x *stagedWindow) step(t *testing.T, b *mergebot.Bot) {
	t.Helper()
	b.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), b, mergewindowtest.Repo)
}

func (x *stagedWindow) staging(t *testing.T) mergebot.Staging {
	t.Helper()
	got, found, err := x.store.Staging(t.Context(), mergewindowtest.Repo, x.staged.ID)
	if err != nil || !found {
		t.Fatalf("read the staging: found=%t err=%v", found, err)
	}
	return got
}

func (x *stagedWindow) left(t *testing.T) []mergebot.StagingLeftTold {
	t.Helper()
	left, err := x.store.DayStagingLeft(t.Context(), mergewindowtest.Repo, x.staged.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	return left
}

func testStagingPeerRead(t *testing.T, expires bool) {
	t.Helper()
	x := newStagedWindow(t)
	x.h.Issue("ACME-2", "ACME", 1, "B")
	x.h.OpenLinked(2, "ACME-2", x.head, "b2", "main")
	x.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	x.h.Approve(2, x.head)
	x.h.Settle(2, x.head)
	x.h.Issue("ACME-3", "ACME", 1, "A")
	peer := x.h.Commit(x.h.Origin.SHA("main"), "conflict with the shared head", map[string]string{"p.txt": "peer\n"})
	x.h.OpenLinked(3, "ACME-3", peer, "b3", "main")
	x.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableUnknown })
	x.h.Approve(3, peer)
	x.h.Settle(3, peer)
	x.h.Reconcile()

	forward := x.h.Evaluator.OnEvaluation
	var deadline time.Time
	var verdict mergewindow.VerdictKind
	var sawMember bool
	x.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		sawMember = slices.Contains(s.Bot.InFlight, mergewindow.HeadRef{Number: 1, Head: x.head})
		for _, h := range e.Heads {
			for _, v := range h.PullRequests {
				if h.Head == x.head && v.Number == 1 {
					deadline, verdict = v.PeerReadUntil, v.Kind
				}
			}
		}
		forward(ctx, repo, s, e)
	}
	x.h.Pass()
	if !sawMember || verdict != mergewindow.NotJudged || !deadline.Equal(x.h.Clock.Now().Add(mergewindow.GitHubReadBound)) {
		t.Fatalf("the evaluator did not bound a peer gap on the in-flight head: in flight=%t, verdict=%v, deadline=%v", sawMember, verdict, deadline)
	}
	x.reads.jobs[100] = greenStagingJobs()
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 ||
		len(got.Cancels) != 0 || got.Pushes[0].Run != 100 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the peer gap discarded or restarted the completed run: %+v", got)
	}

	if !expires {
		x.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableConflicting })
		x.h.Reconcile()
		x.h.Pass()
		x.step(t, x.bot)
		if got := x.staging(t); got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
			t.Fatalf("the recovered peer read did not use the same staging run: %+v", got)
		}
		return
	}

	bound := deadline
	x.h.Clock.Set(bound.Add(time.Microsecond))
	x.h.Exec(`update merge_window_repositories set read_at = $1`, x.h.Clock.Now())
	x.h.Pass()
	if verdict != mergewindow.NotJudged || !deadline.Equal(bound) {
		t.Fatalf("the unfinished peer read at expiry changed its deadline or verdict: until=%v verdict=%v", deadline, verdict)
	}
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != mergebot.StagingNotReady || len(got.Pushes) != 1 {
		t.Fatalf("the expired peer read did not end the same staging normally: %+v", got)
	}
}

func TestStagingConclusionWithoutAJudgedWindowStillStalls(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	st := r.first(t)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes' where staging=$1`, st.ID); err != nil {
		t.Fatal(err)
	}
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
	r.g.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if got := r.first(t); got.Verdict != mergebot.StagingStalled || len(got.Pushes) != 1 {
		t.Fatalf("an unavailable boot judgement defeated the database stall bound: %+v", got)
	}
}

func TestStagingConclusionWaitsForUnreadWindow(t *testing.T) {
	t.Parallel()
	t.Run("bot_facts_recovers", func(t *testing.T) { testStagingUnreadWindow(t, "bot_facts", false) })
	t.Run("bot_facts_expires", func(t *testing.T) { testStagingUnreadWindow(t, "bot_facts", true) })
	t.Run("github_recovers", func(t *testing.T) { testStagingUnreadWindow(t, "github", false) })
	t.Run("github_expires", func(t *testing.T) { testStagingUnreadWindow(t, "github", true) })
	t.Run("stall_bound_ends_the_wait", testStagingStallBoundEndsTheWait)
	t.Run("readable_unnumbered_pass_ends_the_wait", testStagingReadableUnnumberedPassEndsTheWait)
}

func testStagingUnreadWindow(t *testing.T, source string, expires bool) {
	t.Helper()
	x := newStagedWindow(t)
	x.view.unread, x.unreadGitHub = source == "bot_facts", source == "github"
	x.h.Pass()
	firstUnread := x.seenAt
	if x.seen.PassAt.IsZero() || len(x.seen.Admissions) != 0 {
		t.Fatalf("the unread pass did not reach the bot without admissions: %+v", x.seen)
	}
	x.h.Clock.Set(firstUnread.Add(time.Second))
	x.reads.jobs[100] = greenStagingJobs()
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 ||
		len(got.Cancels) != 0 || got.Pushes[0].Run != 100 || got.Pushes[0].CompletedAt.IsZero() {
		t.Errorf("the unread pass did not keep the completed run open: %+v", got)
	}

	want := mergebot.StagingPassed
	if expires {
		want = mergebot.StagingNotReady
		x.h.Evaluator.Build = "second-window-build"
		x.h.Pass()
		if !x.seenAt.After(firstUnread) || x.seen.PassAt.IsZero() || len(x.seen.Admissions) != 0 {
			t.Fatalf("no later unread pass reached the bot: %+v", x.seen)
		}
		deadline := firstUnread.Add(15 * time.Minute)
		x.h.Clock.Set(deadline.Add(-time.Nanosecond))
		x.step(t, x.bot)
		if got := x.staging(t); got.Verdict != "" || !got.EndedAt.IsZero() {
			t.Errorf("the unread pass ended the run before its deadline: %+v", got)
		}
		if left := x.left(t); len(left) != 0 {
			t.Errorf("the unread pass recorded departures before its deadline: %+v", left)
		}
		x.h.Clock.Set(deadline)
	} else {
		x.view.unread, x.unreadGitHub = false, false
		x.h.Pass()
		if !x.seenAt.After(firstUnread) || len(x.seen.Admissions) != 1 || x.seen.Admissions[0].Head != x.head {
			t.Fatalf("the recovered pass did not admit the staged head: %+v", x.seen)
		}
	}
	x.step(t, x.bot)
	got := x.staging(t)
	if got.Verdict != want || got.EndedAt.IsZero() || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 || len(got.Cancels) != 0 {
		t.Fatalf("the same completed run has verdict %q, want %q: %+v", got.Verdict, want, got)
	}
	left := x.left(t)
	if expires {
		if len(left) != 1 || left[0].Staging != x.staged.ID || left[0].Number != 1 || left[0].Head != x.head ||
			left[0].Reason != "not_ready" || left[0].Test != "no merge window admission at this head" {
			t.Fatalf("expired window read recorded the wrong departures: %+v", left)
		}
	} else if len(left) != 0 {
		t.Fatalf("recovered window read recorded a departure: %+v", left)
	}
}

// The staging's stall bound ends this wait too: 30 minutes after the bot saw the run complete, a
// time the bot stores, the staging ends as stalled, also where the 15 minutes of the process that
// now waits have not ended.
func testStagingStallBoundEndsTheWait(t *testing.T) {
	x := newStagedWindow(t)
	x.view.unread = true
	x.h.Pass()
	if x.seen.PassAt.IsZero() {
		t.Fatalf("the unread pass did not reach the bot: %+v", x.seen)
	}
	x.reads.jobs[100] = greenStagingJobs()
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != "" || len(got.Pushes) != 1 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the unread pass did not keep the completed run open: %+v", got)
	}

	x.h.Clock.Set(x.h.Clock.Now().Add(20 * time.Minute))
	x.h.Exec(`update merge_window_repositories set read_at = $1`, x.h.Clock.Now())
	fresh := x.restarted()
	x.h.Evaluator.Build = "the first pass of a new bot process"
	x.h.Pass()
	if x.seen.PassAt.IsZero() || len(x.seen.Admissions) != 0 {
		t.Fatalf("the new process's unread pass did not reach it without admissions: %+v", x.seen)
	}
	wait := x.seenAt.Add(mergewindow.GitHubReadBound)

	x.h.Exec(`update merge_bot_staging_pushes set completed_at = now() - interval '29 minutes' where staging = $1`, x.staged.ID)
	x.step(t, fresh)
	if got := x.staging(t); got.Verdict != "" || !got.EndedAt.IsZero() {
		t.Fatalf("the staging ended before the stall bound: %+v", got)
	}

	x.h.Exec(`update merge_bot_staging_pushes set completed_at = now() - interval '30 minutes' where staging = $1`, x.staged.ID)
	x.step(t, fresh)
	if got := x.staging(t); got.Verdict != mergebot.StagingStalled || len(got.Pushes) != 1 {
		t.Fatalf("the stall bound did not end the wait: %+v", got)
	}
	if !x.h.Clock.Now().Before(wait) {
		t.Fatalf("the new process's wait ended at %v, before the stall bound, so this case holds nothing", wait)
	}
}

// A pass that read the facts ends the wait, whether or not it took a judgement number: the unread
// pass after it starts a wait of its own instead of inheriting a deadline that has passed.
func testStagingReadableUnnumberedPassEndsTheWait(t *testing.T) {
	x := newStagedWindow(t)
	x.unreadGitHub = true
	x.h.Pass()
	firstUnread := x.seenAt
	if x.seen.PassAt.IsZero() || len(x.seen.Admissions) != 0 {
		t.Fatalf("the unread pass did not reach the bot without admissions: %+v", x.seen)
	}
	x.reads.jobs[100] = greenStagingJobs()
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != "" || len(got.Pushes) != 1 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the unread pass did not keep the completed run open: %+v", got)
	}

	// This sequence belongs only to this test's cloned database.
	x.unreadGitHub = false
	if _, err := x.h.Store.Pool.Exec(t.Context(), `drop sequence merge_window_judgements`); err != nil {
		t.Fatal(err)
	}
	x.h.Clock.Set(firstUnread.Add(14 * time.Minute))
	x.h.Exec(`update merge_window_repositories set read_at = $1`, x.h.Clock.Now())
	x.h.Evaluator.Build = "a readable pass without a judgement number"
	x.h.Pass()
	if !x.seen.PassAt.IsZero() || x.seen.Judgement != 0 {
		t.Fatalf("the readable pass took a judgement number: %+v", x.seen)
	}
	x.bot.Step(t.Context())

	if _, err := x.h.Store.Pool.Exec(t.Context(), `create sequence merge_window_judgements as bigint start with 1000`); err != nil {
		t.Fatal(err)
	}
	x.unreadGitHub = true
	x.h.Clock.Set(firstUnread.Add(16 * time.Minute))
	x.h.Exec(`update merge_window_repositories set read_at = $1`, x.h.Clock.Now())
	x.h.Evaluator.Build = "an unread pass after the first deadline"
	x.h.Pass()
	if x.seen.PassAt.IsZero() || len(x.seen.Admissions) != 0 {
		t.Fatalf("the later unread pass did not reach the bot without admissions: %+v", x.seen)
	}
	x.step(t, x.bot)
	if got := x.staging(t); got.Verdict != "" || !got.EndedAt.IsZero() {
		t.Fatalf("the readable pass left the first deadline in force: %+v", got)
	}
	if left := x.left(t); len(left) != 0 {
		t.Fatalf("the readable pass left the first deadline in force, and the staging lost members: %+v", left)
	}
}
