package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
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
	ageCompletion(t, r, s, "31 minutes")
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	return r.first(t).Verdict
}

// A finished run is judged with an evaluation whose facts the window read after the run's end, also
// after the window's input has moved on. On 2027-01-01 the window of cybermonklabs/legion judged a
// new input about every two seconds, on two replicas in turn, so the evaluation a bot held was
// almost never of the window's latest input: staging 01a2d19c's red run and 01a2d23f's green run
// got no verdict and ended stalled 30 minutes after they finished. The controls: an evaluation read
// before the run's end does not decide it while the window's input has moved on, also where the
// window stamped its judgement after the end, since its questions can take minutes.
func TestStagingFinishedRunIsJudgedWithFactsReadAfterItsEnd(t *testing.T) {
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
	completed := ageCompletion(t, r, st, "5 minutes")
	for _, row := range []struct {
		name   string
		readAt time.Duration
		want   mergebot.StagingVerdict
	}{
		{"control_read_before_the_end_stamped_after_it", -time.Second, ""},
		{"read_after_the_end", time.Second, mergebot.StagingPassed},
	} {
		r.readiness.Evaluation.InputFingerprint = row.name
		r.readiness.Evaluation.InputReadAt = completed.Add(row.readAt)
		r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
		r.evaluate(t, r.b)
		moveWindowOn(t, r, row.name+"-then-a-later-pass")
		mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
		if got := r.first(t); got.Verdict != row.want || len(got.Pushes) != 1 {
			later := got.Verdict
			if got.Verdict == "" {
				later = verdictAtTheStall(t, r, got)
			}
			t.Fatalf("%s: 5 minutes after its end the finished green run is %q, want %q; at 30 minutes it ends %q: %+v", row.name, got.Verdict, row.want, later, got)
		}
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
		if _, err := r.p.Exec(t.Context(), `insert into merge_window_decisions (repo,number,head,verdict,mergeable) values ($1,$2,$3,$4,$5)
			on conflict (repo,number) do update set head=excluded.head, verdict=excluded.verdict, mergeable=excluded.mergeable`,
			stagingRepo, number, d.Head, d.Verdict, d.Mergeable); err != nil {
			t.Fatal(err)
		}
	}
}

// A finished run is judged with an evaluation read after its end only while the window's decision
// journal records of each member what that evaluation decided. One replica judges the members,
// read after the run's end; the other replica's later pass then decides member #1 otherwise, as
// where the window's 15-minute read bound runs out and the repository goes unread, or GitHub
// answers a conflict. The bot's evaluation is superseded: the run waits for an evaluation that
// decides as the journal does, and the 30-minute stall still bounds the wait. Before, the bot passed
// the run, or sent its members away not ready, on the superseded evaluation. The controls: where
// the journal records what the evaluation decided, the run passes, or ends not ready.
func TestStagingFinishedRunWaitsWhereALaterPassDecidedAMemberOtherwise(t *testing.T) {
	t.Parallel()
	unread := &mergewindow.JournalDecision{Head: "head-1", Verdict: "unread"}
	conflict := &mergewindow.JournalDecision{Head: "head-1", Verdict: "free", Mergeable: "CONFLICTING"}
	for _, row := range []struct {
		name   string
		failed bool
		later  *mergewindow.JournalDecision
		want   mergebot.StagingVerdict
	}{
		{"control_passes_as_journalled", false, nil, mergebot.StagingPassed},
		{"ready_then_a_later_pass_reads_the_repository_unread", false, unread, ""},
		{"ready_then_a_later_pass_reads_a_conflict", false, conflict, ""},
		{"control_not_ready_as_journalled", true, nil, mergebot.StagingNotReady},
		{"not_ready_then_a_later_pass_reads_the_repository_unread", true, unread, ""},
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
			r.readiness.Evaluation.Heads = nil
			for _, m := range st.Members {
				r.readiness.Evaluation.Heads = append(r.readiness.Evaluation.Heads, mergewindow.HeadVerdict{Head: m.Head,
					PullRequests: []mergewindow.PullRequestVerdict{{Number: m.Number, Kind: mergewindow.Free}}})
			}
			if row.failed {
				observedCheck(&r.readiness.Snapshot.PullRequests[0], mergebot.CIOKCheck).Conclusion = "FAILURE"
			}
			r.readiness.Evaluation.InputFingerprint = "read-after-the-end"
			r.readiness.Evaluation.InputReadAt = completed.Add(time.Second)
			r.readiness.Evaluation.PassAt = completed.Add(time.Minute)
			r.evaluate(t, r.b)
			journal := mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation)
			if len(journal) != len(st.Members) || journal[1].Head != "head-1" || journal[1].Verdict != "free" || journal[1].Mergeable == conflict.Mergeable {
				t.Fatalf("setup: the evaluation journals %+v; want each member, and member #1 free at head-1 with no conflict", journal)
			}
			if row.later != nil {
				journal[1] = *row.later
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

func landsRedFailures(t *testing.T) mergebot.RunFailures {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &file); err != nil {
		t.Fatal(err)
	}
	target := &file.Targets[0]
	target.Status, target.Class, target.Infrastructure, target.Log = "FAILED_TO_BUILD", "spawn.REMOTE_CACHE_EVICTED", true, "pkg/w.go: blob not found"
	target.Inputs, target.FailedInputKeys = []string{"pkg/BUILD.bazel", "pkg/w.go"}, nil
	file.Infrastructure = "//pkg:x_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)"
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return mergebot.RunFailures{Jobs: failureEntries(data)}
}

// A red run's verdict goes ahead of the readiness wait: the member whose change its failed test
// reads leaves while the window's input moves on and the bot holds no evaluation that can judge the
// members' readiness. Before, the red run waited for readiness and ended stalled, as staging
// 01a2d19c did. A red run whose cause lets the group land (R5) is a merge, and readiness still
// decides it as it decides a green run: the control rows, whose member #1 failed a required check,
// end not ready, also where the bot cannot record the run's cause.
func TestStagingRedRunVerdictGoesAheadOfTheReadinessWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		lands      bool
		unrecorded bool
		want       mergebot.StagingVerdict
		left       map[int]string
	}{
		{"culprit_leaves_while_the_window_moves_on", false, false, mergebot.StagingLeaves, map[int]string{2: mergebot.LeftOwnFailure}},
		{"control_lands_after_readiness", true, false, mergebot.StagingNotReady, map[int]string{1: mergebot.LeftNotReady}},
		{"control_lands_after_readiness_with_its_cause_not_recorded", true, true, mergebot.StagingNotReady, map[int]string{1: mergebot.LeftNotReady}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			r.g.jobs[100] = redStagingJobs()
			if row.unrecorded {
				r.b.Store = failingRunCauses{r.b.Store}
			}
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
				later := st.Verdict
				if st.Verdict == "" {
					later = verdictAtTheStall(t, r, st)
				}
				t.Fatalf("the red run is %q with departures %v at its end, want %q with %v; at 30 minutes it ends %q: %+v; logs %s", st.Verdict, left, row.want, row.left, later, st, r.logs.String())
			}
		})
	}
}

type unreadWindowInput struct{ landingStore }

func (unreadWindowInput) StagingWindowInput(context.Context, string) (string, error) {
	return "", errors.New("injected window input read failure")
}

// A red run whose cause lets its group land, where the bot can neither record that cause nor read
// the window's input for readiness, does not end at that step, as it names no member that is not
// ready: the next step tries again. The control: with the input read, the run ends not ready for
// member #1, which failed a required check.
func TestStagingRedRunThatLandsTriesAgainWhereNeitherItsCauseNorItsReadinessIsRead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = redStagingJobs()
	r.b.Store = failingRunCauses{r.b.Store}
	r.g.failures[100] = landsRedFailures(t)
	observedCheck(&r.readiness.Snapshot.PullRequests[0], mergebot.CIOKCheck).Conclusion = "FAILURE"
	r.evaluate(t, r.b)
	stagings := r.b.Stagings
	r.b.Stagings = unreadWindowInput{stagings.(landingStore)}
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != "" {
		t.Fatalf("with its cause not recorded and the window's input not read, the red run is %q with departures %v, want no end at this step: %+v; logs %s",
			st.Verdict, recoveryLeft(t, r), st, r.logs.String())
	}
	r.b.Stagings = stagings
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	left := map[int]string{}
	for _, l := range recoveryLeft(t, r) {
		left[l.Number] = l.Reason
	}
	if st := r.first(t); st.Verdict != mergebot.StagingNotReady || !maps.Equal(left, map[int]string{1: mergebot.LeftNotReady}) {
		t.Fatalf("control: with the input read, the red run is %q with departures %v, want %q with #1 not ready: %+v; logs %s",
			st.Verdict, left, mergebot.StagingNotReady, st, r.logs.String())
	}
}

type failedTargetReads struct {
	mergebot.StagingReads
	reads atomic.Int32
}

func (f *failedTargetReads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	f.reads.Add(1)
	return f.StagingReads.FailedTargets(ctx, repo, run)
}

// A red run whose failures let its group land waits for its members' readiness, and a wait for a
// conflict answer has no bound. The bot reads the run's failed targets from GitHub once, when it
// works out the cause; each later step of the wait takes the recorded cause. The control: when
// the answer comes, the run lands with no further read.
func TestStagingRedRunThatLandsReadsItsFailuresOnceWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	reads, answer := waitOnRedRunThatLands(t, r, 3)
	if n := reads.reads.Load(); n != 1 {
		t.Fatalf("3 steps of the wait read the run's failed targets %d times, want once", n)
	}
	answer()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != mergebot.StagingLands {
		t.Fatalf("control: after the answer the red run is %q, want %q: %+v; logs %s", st.Verdict, mergebot.StagingLands, st, r.logs.String())
	}
	if n := reads.reads.Load(); n != 1 {
		t.Fatalf("control: the run's end read its failed targets again: %d reads, want 1", n)
	}
}

// While a red run whose recorded cause lets its group land waits for readiness, a read of its jobs
// that shows a job past its execution time limit makes the bot work out the cause again: the cause
// is unknown, and the group of four splits.
func TestStagingRedRunThatLandsWorksOutItsCauseAgainWhereAJobTimedOut(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	reads, answer := waitOnRedRunThatLands(t, r, 1)
	r.g.jobs[100] = append(redStagingJobs(), mergebot.RunJob{Name: "another-leg", HeadSHA: "sha", Status: "completed", Conclusion: "timed_out", Steps: 1})
	answer()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != mergebot.StagingSplits || reads.reads.Load() != 2 {
		t.Fatalf("after a job timed out the red run is %q with %d reads of its failed targets, want %q and a second read: %+v; logs %s",
			st.Verdict, reads.reads.Load(), mergebot.StagingSplits, st, r.logs.String())
	}
}

type failingRunCauses struct{ mergebot.BotStore }

func (failingRunCauses) RecordRunCause(context.Context, mergebot.RunCause) (bool, error) {
	return false, errors.New("injected run cause write failure")
}

// A red run whose cause lets its group land, and whose cause the bot cannot record, still waits
// for a pending conflict answer past the 30-minute stall, as a wait for conflict answers has no
// bound, and the bot logs the failed write while it waits. Once the answer comes, the run lands
// where the bot now records its cause, and ends stalled where the write still fails.
func TestStagingRedRunThatLandsWaitsForAConflictAnswerWhereItsCauseIsNotRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		recorded bool
		want     mergebot.StagingVerdict
	}{
		{"the_cause_is_recorded", true, mergebot.StagingLands},
		{"the_write_still_fails", false, mergebot.StagingStalled},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			store := r.b.Store
			r.b.Store = failingRunCauses{store}
			_, answer := waitOnRedRunThatLands(t, r, 2)
			ageCompletion(t, r, r.first(t), "31 minutes")
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 || !strings.Contains(r.logs.String(), "injected run cause write failure") {
				t.Fatalf("31 minutes after its end, with its cause not recorded, the red run is %q, want it held for the conflict answer with the failed write logged: %+v; logs %s",
					st.Verdict, st, r.logs.String())
			}
			if row.recorded {
				r.b.Store = store
			}
			answer()
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if st := r.first(t); st.Verdict != row.want {
				t.Fatalf("with the answer in, the red run is %q, want %q: %+v; logs %s", st.Verdict, row.want, st, r.logs.String())
			}
		})
	}
}

func waitOnRedRunThatLands(t *testing.T, r *stagingRig, steps int) (*failedTargetReads, func()) {
	t.Helper()
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	admissions, heads := slices.Clone(r.readiness.Evaluation.Admissions), r.readiness.Evaluation.Heads
	for i := range r.readiness.Evaluation.Admissions {
		if a := &r.readiness.Evaluation.Admissions[i]; a.Number == 1 {
			a.Kind = mergewindow.NotJudged
		}
	}
	r.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{
		{Number: 1, Kind: mergewindow.NotJudged, ConflictReadPending: true}}}}
	r.evaluate(t, r.b)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = landsRedFailures(t)
	reads := &failedTargetReads{StagingReads: r.g}
	r.b.StagingGitHub = reads
	for range steps {
		mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	}
	if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 || st.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("a pending conflict answer did not hold the red run that lands: %+v; logs %s", st, r.logs.String())
	}
	return reads, func() {
		r.readiness.Evaluation.Admissions, r.readiness.Evaluation.Heads = admissions, heads
		r.evaluate(t, r.b)
	}
}
