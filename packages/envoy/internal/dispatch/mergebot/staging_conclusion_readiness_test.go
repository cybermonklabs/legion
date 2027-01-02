package mergebot_test

import (
	"context"
	"errors"
	"maps"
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

func moveWindowOn(t *testing.T, r *stagingRig, input string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending=$2 where repo=$1`, stagingRepo, input); err != nil {
		t.Fatal(err)
	}
}

func ageCompletion(t *testing.T, r *stagingRig, s mergebot.Staging, age string) time.Time {
	t.Helper()
	var completed time.Time
	if err := r.p.QueryRow(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-$2::interval where staging=$1 returning completed_at`,
		s.ID, age).Scan(&completed); err != nil {
		t.Fatal(err)
	}
	return completed
}

func verdictAtTheStall(t *testing.T, r *stagingRig, s mergebot.Staging) mergebot.StagingVerdict {
	t.Helper()
	completed := ageCompletion(t, r, s, "31 minutes")
	r.readiness.Evaluation.InputFingerprint += "-at-the-stall"
	r.readiness.Evaluation.InputReadAt = completed.Add(time.Second)
	r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
	r.evaluate(t, r.b)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	return r.first(t).Verdict
}

// A finished run is judged with an evaluation whose facts the window read after the run's end, also
// after the window's input has moved on, as on a busy repository where two replicas judge a new
// input every few seconds. The control: an evaluation read before the run's end does not decide it
// while the window's input has moved on, also where the window stamped its judgement after the end,
// since its questions can take minutes; the run waits and ends stalled at 30 minutes.
func TestStagingFinishedRunIsJudgedWithFactsReadAfterItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		readAt time.Duration
		want   mergebot.StagingVerdict
	}{
		{"control_read_before_the_end_stamped_after_it", -time.Second, ""},
		{"read_after_the_end", time.Second, mergebot.StagingPassed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			moveWindowOn(t, r, "a-pass-before-the-end")
			r.g.jobs[100] = greenStagingJobs()
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			st := r.first(t)
			if st.Verdict != "" || len(st.Pushes) != 1 || st.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("control: an evaluation read before the run's end decided it after the window's input moved on: %+v", st)
			}
			judge := func(age, input string) mergebot.Staging {
				completed := ageCompletion(t, r, st, age)
				r.readiness.Evaluation.InputFingerprint = input
				r.readiness.Evaluation.InputReadAt = completed.Add(row.readAt)
				r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
				r.evaluate(t, r.b)
				moveWindowOn(t, r, input+"-then-a-later-pass")
				mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
				return r.first(t)
			}
			if got := judge("5 minutes", row.name); got.Verdict != row.want || len(got.Pushes) != 1 {
				t.Fatalf("5 minutes after its end the finished green run is %q, want %q: %+v", got.Verdict, row.want, got)
			}
			if row.want == "" {
				if got := judge("31 minutes", row.name+"-at-the-stall"); got.Verdict != mergebot.StagingStalled {
					t.Fatalf("at 30 minutes the finished run that waits is %q, want %q: %+v", got.Verdict, mergebot.StagingStalled, got)
				}
			}
		})
	}
}

// A finished run waits for a conflict answer only while the evaluation that waits for it is of the
// window's recorded input. Once another pass has judged a newer input, the wait of an evaluation
// read after the run's end no longer holds the run past its 30-minute stall. The control: the same
// wait at the recorded input still holds the run, as a wait for conflict answers has no bound.
func TestStagingSupersededConflictWaitStillStalls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		moved bool
		want  mergebot.StagingVerdict
	}{
		{"control_wait_at_the_recorded_input", false, ""},
		{"wait_superseded_by_a_later_pass", true, mergebot.StagingStalled},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			for i := range r.readiness.Evaluation.Admissions {
				if a := &r.readiness.Evaluation.Admissions[i]; a.Number == 1 {
					a.Kind = mergewindow.NotJudged
				}
			}
			r.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{
				{Number: 1, Kind: mergewindow.NotJudged, ConflictReadPending: true}}}}
			r.evaluate(t, r.b)
			r.g.jobs[100] = greenStagingJobs()
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			st := r.first(t)
			if st.Verdict != "" || len(st.Pushes) != 1 || st.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("control: a pending conflict answer did not hold the finished run: %+v", st)
			}
			completed := ageCompletion(t, r, st, "31 minutes")
			r.readiness.Evaluation.InputFingerprint = "a-wait-read-after-the-end"
			r.readiness.Evaluation.InputReadAt = completed.Add(time.Minute)
			r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
			r.evaluate(t, r.b)
			journalAs(t, r, mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation))
			recorded := r.readiness.Evaluation.InputFingerprint
			if row.moved {
				recorded = "a-later-pass-that-answers-it"
			}
			moveWindowOn(t, r, recorded)
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if got := r.first(t); got.Verdict != row.want || len(got.Pushes) != 1 {
				t.Fatalf("31 minutes after its end the finished run is %q, want %q: %+v", got.Verdict, row.want, got)
			}
		})
	}
}

func journalAs(t *testing.T, r *stagingRig, journal map[int]mergewindow.JournalDecision) {
	t.Helper()
	for number, d := range journal {
		if _, err := r.p.Exec(t.Context(), `insert into merge_window_decisions (repo,number,head,verdict,mergeable,admission,conflict_read_pending) values ($1,$2,$3,$4,$5,$6,$7)
			on conflict (repo,number) do update set head=excluded.head, verdict=excluded.verdict, mergeable=excluded.mergeable,
				admission=excluded.admission, conflict_read_pending=excluded.conflict_read_pending`,
			stagingRepo, number, d.Head, d.Verdict, d.Mergeable, d.Admission, d.ConflictReadPending); err != nil {
			t.Fatal(err)
		}
	}
}

// A finished run is judged with an evaluation read after its end only while the window's decision
// journal records of each member what that evaluation decided. One replica judges the members,
// read after the run's end; the other replica's later pass then decides member #1 otherwise in one
// fact of its journal row: its verdict, as where the window's 15-minute read bound runs out and the
// repository goes unread; GitHub's conflict result; the head it judged; or its admission, as where
// its place under the queue cap goes to another pull request. The bot's evaluation is superseded:
// the run waits for an evaluation that decides as the journal does, and the 30-minute stall still
// bounds the wait. The controls: where the journal records what the evaluation decided, the run
// passes, or ends not ready.
func TestStagingFinishedRunWaitsWhereALaterPassDecidedAMemberOtherwise(t *testing.T) {
	t.Parallel()
	unread := func(d *mergewindow.JournalDecision) { d.Verdict = "unread" }
	for _, row := range []struct {
		name   string
		failed bool
		later  func(*mergewindow.JournalDecision)
		want   mergebot.StagingVerdict
	}{
		{"control_passes_as_journalled", false, nil, mergebot.StagingPassed},
		{"ready_then_a_later_pass_holds_1_unread", false, unread, ""},
		{"ready_then_a_later_pass_reads_a_conflict", false, func(d *mergewindow.JournalDecision) { d.Mergeable = mergewindow.MergeableConflicting }, ""},
		{"ready_then_a_later_pass_judges_another_head_of_1", false, func(d *mergewindow.JournalDecision) { d.Head = "head-1-pushed-again" }, ""},
		{"ready_then_a_later_pass_gives_the_place_of_1_under_the_cap_away", false, func(d *mergewindow.JournalDecision) { d.Admission = "waits_for_cap" }, ""},
		{"control_not_ready_as_journalled", true, nil, mergebot.StagingNotReady},
		{"not_ready_then_a_later_pass_holds_1_unread", true, unread, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, journal := judgedAfterTheEnd(t, row.failed)
			if row.later != nil {
				d := journal[1]
				row.later(&d)
				journal[1] = d
			}
			journalAs(t, r, journal)
			moveWindowOn(t, r, "a-later-pass")
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			got := r.first(t)
			if got.Verdict != row.want || len(got.Pushes) != 1 {
				t.Fatalf("5 minutes after its end the finished green run is %q, want %q: %+v", got.Verdict, row.want, got)
			}
			if row.want == "" {
				if later := verdictAtTheStall(t, r, got); later != mergebot.StagingStalled {
					t.Fatalf("at 30 minutes the finished run that a later pass's decision holds is %q, want %q", later, mergebot.StagingStalled)
				}
			}
		})
	}
}

func judgedAfterTheEnd(t *testing.T, failed bool) (*stagingRig, map[int]mergewindow.JournalDecision) {
	t.Helper()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	moveWindowOn(t, r, "a-pass-before-the-end")
	r.g.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	st := r.first(t)
	if st.Verdict != "" || len(st.Pushes) != 1 || st.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("setup: the run did not finish and wait for an evaluation read after its end: %+v", st)
	}
	completed := ageCompletion(t, r, st, "5 minutes")
	r.readiness.Evaluation.Heads = nil
	for _, m := range st.Members {
		r.readiness.Evaluation.Heads = append(r.readiness.Evaluation.Heads, mergewindow.HeadVerdict{Head: m.Head,
			PullRequests: []mergewindow.PullRequestVerdict{{Number: m.Number, Kind: mergewindow.Free}}})
	}
	if failed {
		observedCheck(&r.readiness.Snapshot.PullRequests[0], mergebot.CIOKCheck).Conclusion = "FAILURE"
	}
	r.readiness.Evaluation.InputFingerprint = "read-after-the-end"
	r.readiness.Evaluation.InputReadAt = completed.Add(time.Second)
	r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
	r.evaluate(t, r.b)
	journal := mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation)
	if d := journal[1]; len(journal) != len(st.Members) || d.Head != "head-1" || d.Verdict != "free" || d.Mergeable == mergewindow.MergeableConflicting ||
		d.Admission != "free" || d.ConflictReadPending {
		t.Fatalf("setup: the evaluation journals %+v; want each member, and member #1 free and admitted free at head-1 with no conflict", journal)
	}
	return r, journal
}

type decisionsUnreadable struct{ mergebot.StagingStore }

func (decisionsUnreadable) WindowDecisions(context.Context, string, []int) (map[int]mergewindow.JournalDecision, error) {
	return nil, errors.New("decision journal unavailable")
}

// A failed read of the window's decision journal ends a finished green run, judged with an
// evaluation read after its end, not ready, and names no member: the failed read says nothing of
// any one member. The control: where the journal reads as the evaluation decided, the run passes.
func TestStagingFinishedRunWhoseDecisionJournalIsUnreadableEndsNotReady(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unreadable bool
		want       mergebot.StagingVerdict
	}{
		{"control_the_journal_reads", false, mergebot.StagingPassed},
		{"the_journal_is_unreadable", true, mergebot.StagingNotReady},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, journal := judgedAfterTheEnd(t, false)
			journalAs(t, r, journal)
			moveWindowOn(t, r, "a-later-pass")
			if row.unreadable {
				r.b.Stagings = decisionsUnreadable{r.s}
			}
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			got := r.first(t)
			if left := recoveryLeft(t, r); got.Verdict != row.want || len(got.Pushes) != 1 || len(left) != 0 {
				t.Fatalf("5 minutes after its end the finished green run is %q with departures %+v, want %q with none: %+v", got.Verdict, left, row.want, got)
			}
		})
	}
}

// A finished run does not send a member away not ready on an evaluation that a later pass of the
// window superseded with a wait for the member's conflict result. The bot's evaluation, read after
// the run's end, holds #1 not judged for a fact of its own, so #1 would leave. The other replica's
// later pass holds #1 not judged too, now waiting only for GitHub's conflict result, which lets #1
// wait. The journal's head, verdict ("unread"), conflict result and admission are the same in both,
// so only the journal's record of that wait tells the passes apart: the run waits for an evaluation
// that decides as the journal does, and the 30-minute stall bounds the wait. The control: a later
// pass that decides #1 as the bot's evaluation did sends #1 away.
func TestStagingFinishedRunWaitsWhereALaterPassLetsAMemberWaitForItsConflictResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pending bool
		want    mergebot.StagingVerdict
	}{
		{"control_the_later_pass_decides_as_the_evaluation", false, mergebot.StagingNotReady},
		{"the_later_pass_waits_for_the_conflict_result_of_1", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			moveWindowOn(t, r, "a-pass-before-the-end")
			r.g.jobs[100] = greenStagingJobs()
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			st := r.first(t)
			if st.Verdict != "" || len(st.Pushes) != 1 || st.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("setup: the run did not finish and wait for an evaluation read after its end: %+v", st)
			}
			completed := ageCompletion(t, r, st, "5 minutes")
			for i := range r.readiness.Evaluation.Admissions {
				if a := &r.readiness.Evaluation.Admissions[i]; a.Number == 1 {
					a.Kind = mergewindow.NotJudged
				}
			}
			notJudged := func(pending bool) []mergewindow.HeadVerdict {
				return []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{
					{Number: 1, Kind: mergewindow.NotJudged, ConflictReadPending: pending}}}}
			}
			r.readiness.Evaluation.Heads = notJudged(false)
			r.readiness.Evaluation.InputFingerprint = "read-after-the-end"
			r.readiness.Evaluation.InputReadAt = completed.Add(time.Second)
			r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
			r.evaluate(t, r.b)
			later := r.readiness.Evaluation
			later.Heads = notJudged(row.pending)
			seen, then := mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation)[1], mergewindow.JournalDecisions(r.readiness.Snapshot, later)[1]
			if seen.Head != then.Head || seen.Verdict != then.Verdict || seen.Mergeable != then.Mergeable || seen.Admission != then.Admission || seen.Verdict != "unread" {
				t.Fatalf("setup: the journal tells the passes apart by more than the wait: %+v and %+v", seen, then)
			}
			journalAs(t, r, mergewindow.JournalDecisions(r.readiness.Snapshot, later))
			moveWindowOn(t, r, "a-later-pass")
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			got := r.first(t)
			if got.Verdict != row.want || len(got.Pushes) != 1 {
				t.Fatalf("5 minutes after its end the finished green run is %q, want %q: %+v", got.Verdict, row.want, got)
			}
			if row.want == "" {
				if later := verdictAtTheStall(t, r, got); later != mergebot.StagingStalled {
					t.Fatalf("at 30 minutes the finished run that the later pass's wait holds is %q, want %q", later, mergebot.StagingStalled)
				}
			}
		})
	}
}

func landsRedFailures(t *testing.T) mergebot.RunFailures {
	t.Helper()
	data := failedToBuild(t, "spawn.REMOTE_CACHE_EVICTED", true, "pkg/w.go: blob not found", []string{"pkg/BUILD.bazel", "pkg/w.go"}, func(file *mergebot.FailedTargetsFile) {
		file.Infrastructure = "//pkg:x_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)"
	})
	return mergebot.RunFailures{Jobs: failureEntries(data)}
}

// A red run's verdict goes ahead of the readiness wait: the member whose change its failed test
// reads leaves while the window's input moves on and the bot holds no evaluation that can judge the
// members' readiness. A red run whose cause lets the group land (R5) is a merge, and readiness still
// decides it as it decides a green run: the control row, whose member #1 failed a required check,
// ends not ready.
func TestStagingRedRunVerdictGoesAheadOfTheReadinessWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lands bool
		want  mergebot.StagingVerdict
		left  map[int]string
	}{
		{"culprit_leaves_while_the_window_moves_on", false, mergebot.StagingLeaves, map[int]string{2: mergebot.LeftOwnFailure}},
		{"control_lands_after_readiness", true, mergebot.StagingNotReady, map[int]string{1: mergebot.LeftNotReady}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			r.g.jobs[100] = redStagingJobs()
			if row.lands {
				r.g.failures[100] = landsRedFailures(t)
				observedCheck(&r.readiness.Snapshot.PullRequests[0], mergebot.CIOKCheck).Conclusion = "FAILURE"
				r.evaluate(t, r.b)
			} else {
				r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
				moveWindowOn(t, r, "a-pass-the-bot-holds-no-evaluation-of")
			}
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			st := r.first(t)
			left := map[int]string{}
			for _, l := range recoveryLeft(t, r) {
				left[l.Number] = l.Reason
			}
			if st.Verdict != row.want || len(st.Pushes) != 1 || !maps.Equal(left, row.left) {
				t.Fatalf("the red run is %q with departures %v at its end, want %q with %v: %+v; logs %s", st.Verdict, left, row.want, row.left, st, r.logs.String())
			}
		})
	}
}
