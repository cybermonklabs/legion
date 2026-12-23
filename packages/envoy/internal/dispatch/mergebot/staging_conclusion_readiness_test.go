package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
			// Land mode reads the issue's design gate while the ruleset does not require Legion
			// verification: it reads open here, so the issue results decide.
			publishOpenGate(t, r, "TEST-1")
			failed, unread, readErr, reads := false, false, false, 0
			r.b.Results = func(_ context.Context, issue, head, repo, base string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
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
	r.b.Results = func(_ context.Context, issue, _, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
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
	r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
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
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	original := r.readiness
	s := original.Snapshot
	peer := readyPull(5, 1)
	peer.Mergeable = mergewindow.MergeableUnknown
	s.PullRequests = append(append([]mergewindow.PullRequest(nil), s.PullRequests...), peer)
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{5: {Unread: "GitHub's mergeable answer of #5"}}}
	answers := mergewindow.Answers{}
	for i := range s.PullRequests {
		s.PullRequests[i].StackKnown = true
	}
	for _, pr := range s.PullRequests[:len(s.PullRequests)-1] {
		s.Bot.Takes[pr.Number] = mergewindow.BotTake{Take: true}
		answer := conflicts.Answer{Verdict: conflicts.VerdictClean}
		if pr.Number == 1 {
			answer.Verdict = conflicts.VerdictConflict
		}
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Head: pr.Head, Protected: peer.Head}] = answer
	}
	a := mergewindow.Evaluate(s, answers)
	found := false
	for _, head := range a.Heads {
		for i := range head.PullRequests {
			v := &head.PullRequests[i]
			if v.Number == 1 && v.Kind == mergewindow.NotJudged {
				v.PeerReadUntil = time.Now().Add(mergewindow.GitHubReadBound)
				found = true
			}
		}
	}
	if !found {
		t.Fatal("the window did not report the subject as Not judged")
	}
	a.InputFingerprint = original.Evaluation.InputFingerprint
	a.Judgement, a.PassAt = original.Evaluation.Judgement, original.Evaluation.PassAt
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, s, a)
	r.g.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
		t.Fatalf("the peer read removed a member or restarted a completed run: %+v", st)
	}
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 {
		t.Fatalf("the saved conclusion was not used once the window freed the members: %+v", st)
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
