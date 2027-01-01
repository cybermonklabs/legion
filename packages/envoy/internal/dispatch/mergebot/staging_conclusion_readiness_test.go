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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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

func TestGitHubRunConclusionKeepsAPassingStagingWhenMainMoves(t *testing.T) {
	t.Parallel()
	for _, review := range []string{"APPROVED", "REVIEW_REQUIRED"} {
		t.Run(review, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			staged := r.first(t)
			if staged.Verdict != "" || len(staged.Pushes) != 1 || staged.Pushes[0].Run != 100 {
				t.Fatalf("expected the original GitHub test to be running: %+v", staged)
			}

			// The window reads the moved main: GitHub's facts and the git worker's clean answers are
			// at it, and its repository row holds it (readMain).
			r.readMain(t, "moved-main")
			s := &r.readiness.Snapshot
			p := s.PullRequests[1]
			o := p.GitHubReadiness
			o.Conflict, o.Review = mergewindow.MergeableConflicting, review
			if review != "APPROVED" {
				// GitHub's CONFLICTING decides nothing; a required review the window does judge.
				e := &r.readiness.Evaluation
				e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == p.Number })
				e.Heads = []mergewindow.HeadVerdict{{Head: p.Head, PullRequests: []mergewindow.PullRequestVerdict{{Number: p.Number, Kind: mergewindow.Free}}}}
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)

			want := mergebot.StagingPassed
			if review == "REVIEW_REQUIRED" {
				want = mergebot.StagingNotReady
			}
			if got := r.first(t); got.ID != staged.ID || got.Verdict != want || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
				t.Fatalf("after main moved, GitHub run 100 ended %q, want %q on its original staging; %s", got.Verdict, want, r.logs.String())
			}
			if review == "REVIEW_REQUIRED" {
				if got := departures(t, r, staged.ID)[p.Number].test; got != "not_approved" {
					t.Fatalf("departure = %q, want not_approved", got)
				}
			}
		})
	}
}

func TestGitHubRunStartsLandingWithALaterConflictResultUnread(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	mergebot.SweptForTest(r.b, stagingRepo)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	staged := r.first(t)
	runs, statuses := passedStagingCommit()
	g.stagingChecks = map[string][]mergewindow.CheckRun{staged.SHA: runs}
	g.stagingStatuses = map[string][]mergewindow.CommitStatus{staged.SHA: statuses}
	w := waitingLandingOn(t, r, g)
	w.noConflictResult(2)
	r.g.jobs[100] = greenStagingJobs()

	w.step(t)
	w.step(t)
	w.requireMerges(t, "at the conclusion of the run while #2 has no conflict result", "merge #1 head-1")
	if got := w.first(t); got.ID != w.staging || got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
		t.Fatalf("the first merge did not use the original GitHub run: %+v", got)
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

// Dispatch's git worker gives no answer for a staged member's head at the conclusion's pass. An
// unknown answer is no conflict, and the window asks again at its next pass, so the concluded
// staging waits, where the window left the member not judged for the missing answer and where it
// admitted the member, then passes once the answer comes. A member the window left not judged with
// its git answer given leaves: the control that shows the wait is the git answer's alone.
func TestStagingConclusionWaitsForTheGitWorkersAnswer(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"not_judged", "admitted", "not_judged_answered"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			pr := &r.readiness.Snapshot.PullRequests[0]
			admission := &r.readiness.Evaluation.Admissions[0]
			if pr.Number != 1 || admission.Number != 1 {
				t.Fatalf("the rig's first member is #%d, admission #%d; want #1", pr.Number, admission.Number)
			}
			answer := pr.GitConflict
			if kind != "not_judged_answered" {
				pr.GitConflict = nil
			}
			if kind != "admitted" {
				admission.Kind = mergewindow.NotJudged
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if kind == "not_judged_answered" {
				if st.Verdict != mergebot.StagingNotReady {
					t.Fatalf("a member not judged with its git answer given ended the staging with %q; want %s", st.Verdict, mergebot.StagingNotReady)
				}
				return
			}
			if st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
				t.Fatalf("an unknown git answer ended the concluded staging: %+v; %s", st, r.logs.String())
			}
			pr.GitConflict, admission.Kind = answer, mergewindow.Free
			r.step(t)
			if st := r.first(t); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 {
				t.Fatalf("the concluded staging did not pass once the git answer came: %+v", st)
			}
		})
	}
}

// A concluded staging waits for the git worker only while its answer is the one fact that can
// change the member's verdict, and within the staging's stall bound. An answer that the member's
// stack is not up to date at its head does not change at these heads, and a failed required check
// or an issue whose acceptance has not passed refuses the member whatever the answer, so the
// conclusion ends the staging not ready at once; a worker that never answers leaves the staging
// stalled 30 minutes after its run completed. The TestStagingConclusionWaitsForTheGitWorkersAnswer
// cases are the control: the same staging waits where the missing answer is the only fact it lacks.
//
// Fails where the conclusion waits on any unread git answer, waits before it reads the issue, or
// returns before the stall bound while it waits: the staging then holds the repository's slot for a
// member it cannot take, or with no end.
func TestStagingConclusionWaitsForTheGitWorkerOnlyWhileItsAnswerCanChangeTheVerdict(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"stale_stack", "failed_check", "issue_refuses", "stalls"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			pr := &r.readiness.Snapshot.PullRequests[0]
			admission := &r.readiness.Evaluation.Admissions[0]
			if pr.Number != 1 || admission.Number != 1 {
				t.Fatalf("the rig's first member is #%d, admission #%d; want #1", pr.Number, admission.Number)
			}
			admission.Kind = mergewindow.NotJudged
			switch kind {
			case "stale_stack":
				mergewindowtest.SetGitStaleStack(pr, r.readiness.Snapshot.BaseSHA)
			case "failed_check":
				pr.GitConflict = nil
				failed := 0
				for i := range pr.GitHubReadiness.HeadChecks.Contexts {
					if c := &pr.GitHubReadiness.HeadChecks.Contexts[i]; c.Name == "ci-ok" {
						c.Conclusion, failed = "FAILURE", failed+1
					}
				}
				if failed == 0 {
					t.Fatalf("setup: #1 has no ci-ok result at its head to fail: %+v", pr.GitHubReadiness.HeadChecks)
				}
			case "issue_refuses":
				pr.GitConflict = nil
				publishOpenGate(t, r, "REFUSE-1")
				pr.Rank.HasIssue, pr.Rank.IssueKey = true, "REFUSE-1"
				asked := 0
				r.b.Results = func(_ context.Context, issue, _, _, _ string, number int) (mergebot.IssueResults, error) {
					if issue != "REFUSE-1" || number != 1 {
						t.Errorf("the conclusion asked for %s on #%d, want REFUSE-1 on #1", issue, number)
					}
					asked++
					return acceptedIssueResults("before_merge"), nil
				}
				defer func() {
					if asked == 0 {
						t.Errorf("setup: the conclusion never read #1's issue")
					}
				}()
			case "stalls":
				pr.GitConflict = nil
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if kind != "stalls" {
				if st.Verdict != mergebot.StagingNotReady {
					t.Fatalf("the conclusion with #1's %s ended the staging with %q; want %s at once: %+v; %s", kind, st.Verdict, mergebot.StagingNotReady, st, r.logs.String())
				}
				return
			}
			if st.Verdict != "" || !st.EndedAt.IsZero() {
				t.Fatalf("setup: a missing git answer, the only fact #1 lacks, ended the staging: %+v", st)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes'`); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if st := r.first(t); string(st.Verdict) != "stalled" {
				t.Fatalf("a staging that waited for the git worker 31 minutes after its run completed stayed: %+v; %s", st, r.logs.String())
			}
		})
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
	w.h.AnswerGit(peer, conflicts.VerdictError)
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
		w.h.AnswerGit(peer, conflicts.VerdictChangeConflictsBase)
		// The git worker gave no verdict for #3, so the window asks it again within a minute: GitHub's
		// new answer brings no pass, since it counts for nothing.
		w.h.Clock.Advance(time.Minute)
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
