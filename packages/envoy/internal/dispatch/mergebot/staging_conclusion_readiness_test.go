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
	for _, kind := range []string{"ready_control", "recovers", "still_not_ready", "unreadable_results", "unread_results", "unreadable_checks", "failed_check_not_listed", "missing_member"} {
		t.Run(kind, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			pr := &r.readiness.Snapshot.PullRequests[0]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
			publishOpenGate(t, r, "TEST-1")
			failed, unread, readErr, reads := false, false, false, 0
			r.b.Results = func(_ context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				reads++
				if issue != "TEST-1" || head != "head-1" || repo != stagingRepo || base != "base" || number != 1 {
					t.Errorf("readiness was not read at the staged pull request, head and base: %s #%d %s %s %s", issue, number, head, repo, base)
				}
				if readErr {
					return mergebot.IssueResults{}, errors.New("gate read unavailable")
				}
				out := acceptedIssueResults()
				out.Read = !unread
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
				pr.GitHubReadiness.HeadChecks = nil
			case "failed_check_not_listed":
				failed = false
				pr.GitHubReadiness.HeadChecks.Contexts[1].Conclusion = "FAILURE"
				r.readiness.Evaluation.Admissions = nil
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
			if kind == "failed_check_not_listed" {
				if got := departures(t, r, st.ID)[1].test; got != "check_not_passed: pr-title" {
					t.Fatalf("staging departure reason = %q; want check_not_passed: pr-title", got)
				}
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
			return acceptedIssueResults(), nil
		}
		return acceptedIssueResults("before_merge"), nil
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

func testStagingPeerRead(t *testing.T, expires bool) {
	t.Helper()
	w := newBotWindow(t, mergebot.ModeStage)
	w.h.Clock = clocktest.New(w.h.Clock.Now().UTC().Truncate(time.Microsecond))
	w.h.Evaluator.Clock = w.h.Clock
	w.bot.Now = w.h.Clock.Now
	const repo = mergewindowtest.Repo
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
	w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store}
	w.h.Pass()
	w.bot.Step(t.Context())
	staged, _, active, err := w.store.InFlightStaging(t.Context(), repo)
	if err != nil || !active || len(staged.Pushes) != 1 || len(staged.Members) != 1 || staged.Members[0].Head != w.head {
		t.Fatalf("the ready member did not start a staging: %+v, active=%t err=%v", staged, active, err)
	}

	w.h.Issue("ACME-2", "ACME", 1, "B")
	w.h.OpenLinked(2, "ACME-2", w.head, "b2", "main")
	w.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	w.h.Approve(2, w.head)
	w.h.Settle(2, w.head)
	w.h.Issue("ACME-3", "ACME", 1, "A")
	peer := w.h.Commit(w.h.Origin.SHA("main"), "conflict with the shared head", map[string]string{"p.txt": "peer\n"})
	w.h.OpenLinked(3, "ACME-3", peer, "b3", "main")
	w.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Mergeable = "UNKNOWN" })
	w.h.Approve(3, peer)
	w.h.Settle(3, peer)
	w.h.Reconcile()

	forward := w.h.Evaluator.OnEvaluation
	var deadline time.Time
	var verdict mergewindow.VerdictKind
	var sawMember bool
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		sawMember = slices.Contains(s.Bot.InFlight, mergewindow.HeadRef{Number: 1, Head: w.head})
		for _, h := range e.Heads {
			for _, v := range h.PullRequests {
				if h.Head == w.head && v.Number == 1 {
					deadline, verdict = v.PeerReadUntil, v.Kind
				}
			}
		}
		forward(ctx, repo, s, e)
	}
	w.h.Pass()
	if !sawMember || verdict != mergewindow.NotJudged || !deadline.Equal(w.h.Clock.Now().Add(mergewindow.GitHubReadBound)) {
		t.Fatalf("the evaluator did not bound a peer gap on the in-flight head: in flight=%t, verdict=%v, deadline=%v", sawMember, verdict, deadline)
	}
	reads.jobs[100] = greenStagingJobs()
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, repo)
	got, found, err := w.store.Staging(t.Context(), repo, staged.ID)
	if err != nil || !found || got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 ||
		len(got.Cancels) != 0 || got.Pushes[0].Run != 100 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the peer gap discarded or restarted the completed run: %+v, found=%t err=%v", got, found, err)
	}

	if !expires {
		w.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableConflicting })
		w.h.Reconcile()
		w.h.Pass()
		w.bot.Step(t.Context())
		mergebot.StagingStepForTest(t.Context(), w.bot, repo)
		got, found, err := w.store.Staging(t.Context(), repo, staged.ID)
		if err != nil || !found || got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
			t.Fatalf("the recovered peer read did not use the same staging run: %+v, found=%t err=%v", got, found, err)
		}
		return
	}

	bound := deadline
	w.h.Clock.Set(bound.Add(time.Microsecond))
	w.h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`, repo, w.h.Clock.Now())
	w.h.ReadGitHubSweep()
	var completedAt time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select github_readiness_complete_at from merge_window_repositories where repo = $1`, repo).
		Scan(&completedAt); err != nil || !completedAt.Equal(w.h.Clock.Now()) {
		t.Fatalf("the fake GitHub did not refresh coverage while the peer still answered UNKNOWN: %v, %v", completedAt, err)
	}
	w.h.Pass()
	if verdict != mergewindow.NotJudged || !deadline.Equal(bound) {
		t.Fatalf("the unfinished peer read at expiry changed its deadline or verdict: until=%v verdict=%v", deadline, verdict)
	}
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, repo)
	got, found, err = w.store.Staging(t.Context(), repo, staged.ID)
	if err != nil || !found || got.Verdict != mergebot.StagingNotReady || len(got.Pushes) != 1 {
		t.Fatalf("the expired peer read did not end the same staging normally: %+v, found=%t err=%v", got, found, err)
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

func unjudge(r *stagingRig, number int, head string) mergewindow.Evaluation {
	original := r.readiness.Evaluation
	r.readiness.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(original.Admissions), func(a mergewindow.Admission) bool { return a.Number == number })
	r.readiness.Evaluation.Heads = append(slices.Clone(original.Heads), mergewindow.HeadVerdict{Head: head,
		PullRequests: []mergewindow.PullRequestVerdict{{Number: number, Kind: mergewindow.NotJudged}}})
	return original
}

// After main moves, GitHub recomputes each pull request's mergeability, and a read in that gap
// answers UNKNOWN; a readiness read taken before the move is a read at an older main. Neither is
// a fact against the member, so the conclusion waits on the completed run for the next read: a
// MERGEABLE answer passes the same staging at the same run, and a CONFLICTING one ends it not
// ready with the member leaving for not_mergeable.
func TestStagingConclusionWaitsForAMembersMergeabilityToBeReadAgain(t *testing.T) {
	t.Parallel()
	unknown := func(o *mergewindow.GitHubReadiness) { o.Conflict = mergewindow.MergeableUnknown }
	olderMain := func(o *mergewindow.GitHubReadiness) { o.Base = "base-before-main-moved" }
	for _, tc := range []struct {
		name   string
		mode   string
		unread func(*mergewindow.GitHubReadiness)
		next   string
	}{
		{"land/unknown/mergeable", mergebot.ModeLand, unknown, mergewindow.MergeableYes},
		{"land/unknown/conflicting", mergebot.ModeLand, unknown, mergewindow.MergeableConflicting},
		{"land/older_main/mergeable", mergebot.ModeLand, olderMain, mergewindow.MergeableYes},
		{"land/older_main/conflicting", mergebot.ModeLand, olderMain, mergewindow.MergeableConflicting},
		{"stage/unknown/mergeable", mergebot.ModeStage, unknown, mergewindow.MergeableYes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = tc.mode
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			o := r.readiness.Snapshot.PullRequests[0].GitHubReadiness
			tc.unread(o)
			judged := unjudge(r, 1, "head-1")
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 || len(departures(t, r, st.ID)) != 0 {
				t.Fatalf("an unread mergeability ended the staging or dropped its member: %+v, departures %+v", st, departures(t, r, st.ID))
			}
			o.Base, o.Conflict = "base", tc.next
			r.readiness.Evaluation = judged
			r.step(t)
			st := r.first(t)
			if st.ID != started.ID || len(st.Pushes) != 1 || st.Pushes[0].Run != 100 {
				t.Fatalf("the staging did not conclude on its completed run: %+v", st)
			}
			got := departures(t, r, st.ID)
			if tc.next == mergewindow.MergeableYes {
				if st.Verdict != mergebot.StagingPassed || len(got) != 0 {
					t.Fatalf("a MERGEABLE read did not pass the waiting staging: %+v, departures %+v", st, got)
				}
				return
			}
			if one := got[1]; st.Verdict != mergebot.StagingNotReady || len(got) != 1 || one.reason != mergebot.LeftNotReady || one.test != string(mergebot.LeftOutNotMergeable) || one.run != 100 {
				t.Fatalf("a CONFLICTING read did not end the staging with #1 leaving not_mergeable: %+v, departures %+v", st, got)
			}
		})
	}
}

func TestStagingConclusionStallsAMemberWhoseMergeabilityStaysUnread(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.readiness.Snapshot.PullRequests[0].GitHubReadiness.Conflict = mergewindow.MergeableUnknown
	unjudge(r, 1, "head-1")
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	st := r.first(t)
	if st.Verdict != "" || !st.EndedAt.IsZero() {
		t.Fatalf("an unread mergeability ended the staging before its stall bound: %+v", st)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes' where staging=$1`, st.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingStalled || len(got.Pushes) != 1 || len(departures(t, r, got.ID)) != 0 {
		t.Fatalf("a mergeability unread past the stall bound did not end the staging stalled: %+v, departures %+v", got, departures(t, r, got.ID))
	}
}

// While the window waits for another pull request's facts (GitHubReadBound), it keeps the group and
// its run, so that wait does not end the staging at the stall bound: a gap that starts 29 minutes
// after the run completed and clears at minute 31 passes the same run.
func TestStagingConclusionKeepsItsRunThroughAPeerReadPastTheStallBound(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	started := r.first(t)
	completed := func(ago string) {
		t.Helper()
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-$2::interval where staging=$1`, started.ID, ago); err != nil {
			t.Fatal(err)
		}
	}
	judged := r.readiness.Evaluation
	r.readiness.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(judged.Admissions), func(a mergewindow.Admission) bool { return a.Number == 1 })
	r.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{
		Number: 1, Kind: mergewindow.NotJudged, PeerReadUntil: time.Now().Add(mergewindow.GitHubReadBound),
	}}}}
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	completed("29 minutes")
	r.step(t)
	completed("31 minutes")
	r.step(t)
	if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 {
		t.Fatalf("a wait for another pull request's read ended the staging at the stall bound: %+v", st)
	}
	r.readiness.Evaluation = judged
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || st.ID != started.ID || len(st.Pushes) != 1 || st.Pushes[0].Run != 100 {
		t.Fatalf("the staging did not pass on its run once the other read cleared: %+v", st)
	}
}

// A failed requirement GitHub's mergeability does not decide still drops the member while that
// mergeability is unread, so the staging does not wait on a member that cannot pass.
func TestStagingConclusionDropsAMemberWithAnUnreadMergeabilityAndAFailedRequirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ failed, want string }{
		{"issue_results", string(mergebot.LeftOutIssueResultsNotPassed)},
		{"required_check", string(mergebot.LeftOutCheckNotPassed) + ": pr-title"},
	} {
		t.Run(tc.failed, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			pr := &r.readiness.Snapshot.PullRequests[0]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
			publishOpenGate(t, r, "TEST-1")
			failing := false
			r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
				if failing {
					return acceptedIssueResults("before_merge"), nil
				}
				return acceptedIssueResults(), nil
			}
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			pr.GitHubReadiness.Conflict = mergewindow.MergeableUnknown
			unjudge(r, 1, "head-1")
			if tc.failed == "issue_results" {
				failing = true
			} else {
				pr.GitHubReadiness.HeadChecks.Contexts[1].Conclusion = "FAILURE"
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if one := departures(t, r, st.ID)[1]; st.Verdict != mergebot.StagingNotReady || one.test != tc.want || one.run != 100 {
				t.Fatalf("an unread mergeability kept a member whose %s failed: %+v, departures %+v", tc.failed, st, departures(t, r, st.ID))
			}
		})
	}
}

func TestStagingConclusionKeepsWaitingThroughAFailedIssueRead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	pr := &r.readiness.Snapshot.PullRequests[0]
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
	publishOpenGate(t, r, "TEST-1")
	unavailable := false
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		if unavailable {
			return mergebot.IssueResults{}, errors.New("gate read unavailable")
		}
		return acceptedIssueResults(), nil
	}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	pr.GitHubReadiness.Conflict = mergewindow.MergeableUnknown
	judged := unjudge(r, 1, "head-1")
	unavailable = true
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(departures(t, r, st.ID)) != 0 {
		t.Fatalf("a failed issue read dropped a member that waits for its mergeability: %+v, departures %+v", st, departures(t, r, st.ID))
	}
	pr.GitHubReadiness.Conflict, unavailable = mergewindow.MergeableYes, false
	r.readiness.Evaluation = judged
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 || st.Pushes[0].Run != 100 {
		t.Fatalf("the waiting staging did not pass on its run once both reads answered: %+v", st)
	}
}
