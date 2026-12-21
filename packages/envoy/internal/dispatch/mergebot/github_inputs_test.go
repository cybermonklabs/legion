package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMergeBotReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const foreignApp int64 = 42000
	for _, tc := range mergewindowtest.GitHubInputCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			mergewindowtest.SetGitHubInputs(&p, botBaseSHA)
			tc.Change(&p)
			got := mergebot.Ready(p, freeAdmission(p), acceptedIssueResults(), botBranch, botBaseSHA)
			if got.Ready != tc.Ready {
				t.Fatalf("Ready = %+v; want ready=%v", got, tc.Ready)
			}
			if tc.Failed == "ci-ok" && got.Reason != mergebot.LeftOutCIOKNotPassed {
				t.Errorf("readiness must name ci-ok, got %+v", got)
			}
		})
	}
	for _, tc := range []struct {
		name string
		pins []int64
		runs []mergewindow.GitHubCheckEvidence
		want bool
	}{
		{
			name: "own_check_missing",
			pins: []int64{mergebot.MergeBotApp},
			want: true,
		},
		{
			name: "own_name_wrong_app",
			pins: []int64{foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "all_pins_must_pass",
			pins: []int64{mergebot.MergeBotApp, foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "other_pin_passing_beside_missing_own",
			pins: []int64{mergebot.MergeBotApp, foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "SUCCESS"}},
			want: true,
		},
		{
			name: "foreign_same_name_unpinned",
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			required := []string{"merge-bot"}
			pins := map[string][]int64{"merge-bot": tc.pins}
			p.GitHubReadiness = &mergewindow.GitHubReadiness{
				Head: p.Head, Base: botBaseSHA, BaseRef: botBranch, Review: "APPROVED", Conflict: "MERGEABLE",
				Rules:       &mergewindow.GitHubReadinessRules{Ref: botBranch, Required: required, Checks: mergewindow.BranchRules{Read: true, CheckApps: pins}},
				HeadChecks:  &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: tc.runs},
				MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "merge-commit"},
			}
			got := mergebot.Ready(p, freeAdmission(p), acceptedIssueResults(), botBranch, botBaseSHA)
			if got.Ready != tc.want {
				t.Errorf("Ready = %+v; want ready=%v", got, tc.want)
			}
			if !tc.want && got.Check != "merge-bot" {
				t.Errorf("readiness must name the foreign required check, got %+v", got)
			}
		})
	}
	t.Run("stack_prefix", func(t *testing.T) {
		prs := githubStack(1, 3)
		for i := range prs {
			base := botBaseSHA
			if i > 0 {
				base = prs[i-1].Head
			}
			mergewindowtest.SetGitHubInputs(&prs[i], base)
			prs[i].GitHubReadiness.Rules.Ref = botBranch
		}
		prs[1].GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "FAILURE"
		in := botInput(prs, 4)
		got := mergebot.Build(in)
		if !slices.Equal(botMembers(got), []int{1}) || len(got.LeftOut) != 2 ||
			got.LeftOut[0].Reason != mergebot.LeftOutCIOKNotPassed ||
			got.LeftOut[1].Reason != mergebot.LeftOutWaitsForLayer {
			t.Fatalf("the group did not stop at the first unready layer: %+v", got)
		}
	})
	for _, tc := range []struct {
		name string
		fail mergebot.IssueResults
		want mergebot.LeftOutReason
	}{
		{"required_verification_stale_design_gate", mergebot.IssueResults{DesignGateNotOpen: true}, mergebot.LeftOutDesignGateNotOpen},
		{"required_verification_stale_acceptance", mergebot.IssueResults{Read: true, AcceptanceRequired: true}, mergebot.LeftOutIssueAcceptanceNotPassed},
		{"required_verification_stale_result", acceptedIssueResults("before-merge"), mergebot.LeftOutIssueResultsNotPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := readyPull(1, 1)
			mergewindowtest.SetGitHubInputs(&p, botBaseSHA)
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, "Dispatch verification")
			o.Rules.Checks.CheckApps["Dispatch verification"] = []int64{5341305}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: "Dispatch verification", Run: 3, App: 5341305, State: "COMPLETED", Conclusion: "SUCCESS",
			})
			in := botInput([]mergewindow.PullRequest{p}, 1)
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, []int{1}) {
				t.Fatalf("positive direct issue facts did not admit #1: %v", got)
			}
			in.Results[1] = tc.fail
			got := mergebot.Build(in)
			if len(got.Members) != 0 || len(got.LeftOut) != 1 || got.LeftOut[0].Reason != tc.want {
				t.Fatalf("stale Dispatch verification overrode direct issue facts: %+v", got)
			}
			in.Results[1] = acceptedIssueResults()
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, []int{1}) {
				t.Fatalf("restored direct issue facts did not admit #1: %v", got)
			}
		})
	}
	for _, tc := range []struct {
		name, state, conclusion string
	}{
		{name: "pr_title_pending_after_stage", state: "IN_PROGRESS"},
		{name: "pr_title_failed_after_stage", state: "COMPLETED", conclusion: "FAILURE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			p := &r.readiness.Snapshot.PullRequests[0]
			run := &p.GitHubReadiness.HeadChecks.Contexts[1]
			if run.Name != "pr-title" || run.Conclusion != "SUCCESS" {
				t.Fatalf("passed staging did not start with a passing title check: %+v", run)
			}
			run.State, run.Conclusion = tc.state, tc.conclusion
			// A definite GitHub refusal has a verdict but no fresh group admission.
			r.readiness.Evaluation.Admissions = nil
			r.step(t)
			if len(g.merges()) != 0 || g.check(p.Head) == "success" || !strings.Contains(landingFailure(t, r), "pr-title") {
				t.Fatalf("landing on same-head title regression: merges=%v, check=%q, failure=%q",
					g.merges(), g.check(p.Head), landingFailure(t, r))
			}
		})
	}
}

func TestLandingWaitsForGitHubInputsOnTheBaseItsFirstMergeMade(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-2") == "success" {
		t.Fatalf("landing used the old base for the second unit: merges=%v, check=%q", got, g.check("head-2"))
	}
	if failure := landingFailure(t, r); failure != "" {
		t.Fatalf("a stale read must wait, not reject the landing: %s", failure)
	}
	// An updated repository base is not evidence that #2's own observation was refreshed.
	s := &r.readiness.Snapshot
	s.BaseSHA = g.main
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-2") == "success" {
		t.Fatalf("the current repository base hid #2's stale observation: merges=%v calls=%v", got, g.calls)
	}
	s.BaseSHA = "base" // landSteps now reads both the repository and #2 at the new base.
	r.landSteps(t, g, 1)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
		t.Fatalf("a fresh read did not allow the next unit: merges=%v", got)
	}
	if !landed(t, r) || g.commits[g.main].Tree != "tree" {
		t.Fatalf("landing did not finish on the tested tree: staging=%+v, base=%q", r.first(t), g.main)
	}
}

func TestMergeBotDoesNotPostSuccessFromAnExpiredEvaluation(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	started := time.Now()
	now := started.Add(15*time.Minute + time.Nanosecond)
	r.b.Now = func() time.Time { return now }
	s := &r.readiness.Snapshot
	s.GitHubReadinessCompleteAt = &started
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, *s, r.readiness.Evaluation)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if len(g.merges()) != 0 || g.check("head-1") == "success" || r.first(t).Verdict != mergebot.StagingPassed {
		t.Fatalf("an expired evaluation advanced the passed staging: merges=%v check=%q staging=%+v",
			g.merges(), g.check("head-1"), r.first(t))
	}
	complete := now
	s.GitHubReadinessCompleteAt = &complete
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("a newly evaluated complete sweep did not restore landing: %v", got)
	}
}

func TestMergeBotWaitsWhenARecordedEventInvalidatesItsJudgement(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	// A status event for the same head invalidates the rollup before the window
	// evaluates the event. Its previous completed fingerprint has not changed.
	if _, err := r.p.Exec(t.Context(), `insert into pull_request_window_facts (repo,number,head_sha,github_readiness)
		values ($1,1,'head-1',$2)
		on conflict (repo,number) do update set github_readiness=excluded.github_readiness`,
		stagingRepo, r.readiness.Snapshot.PullRequests[0].GitHubReadiness); err != nil {
		t.Fatal(err)
	}
	tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness=github_readiness || '{"head_checks":null}'
		where repo=$1 and number=1 and github_readiness->'head_checks' is not null`, stagingRepo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("did not invalidate exactly the passing head: %v, %v", tag, err)
	}
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if slices.Contains(g.calls, "post #1 head-1 success") || len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("a same-head invalidation must wait without posting or rejecting: %v", g.calls)
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("fresh observation did not let the passed staging resume: %v", g.calls)
	}
}

func TestMergeBotDoesNotPostTheNextLayerAfterCoverageExpires(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2, 1, 2)
	start := time.Now()
	now := start.Add(14*time.Minute + 30*time.Second)
	r.b.Now = func() time.Time { return now }
	r.readiness.Snapshot.GitHubReadinessCompleteAt = &start
	g.onPost = func(p githubapp.CheckRunPost) {
		if p.HeadSHA == "head-1" && p.Conclusion == "success" {
			now = start.Add(15*time.Minute + time.Nanosecond)
		}
	}
	r.step(t)
	if !slices.Contains(g.calls, "post #1 head-1 success") || slices.Contains(g.calls, "post #2 head-2 success") ||
		len(g.merges()) != 0 || g.check("head-1") != "failure" {
		t.Fatalf("expiry between posts did not revoke only the outstanding success: %v", g.calls)
	}
}

type gateChangePublisher struct {
	*landingGitHub
	change func()
	after  bool
}

func (g *gateChangePublisher) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if post.Conclusion != "success" || g.change == nil {
		return g.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
	}
	change := g.change
	g.change = nil
	if !g.after {
		change()
	}
	id, err := g.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
	if g.after && err == nil {
		change()
	}
	return id, err
}

func TestLandingRefusesAClosedDesignGateAtSend(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after bool
	}{
		{name: "before_success"},
		{name: "after_success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRigWithSize(t, 1)
			linkGate(t, r, gateCase{"open", true, true, new(true)}, 1)
			requireDesignGateCheck(r, "Dispatch verification")
			change := func(open bool) {
				t.Helper()
				tag, err := r.p.Exec(t.Context(), `with changed as (
					update design_gate_publications set open=$1, published_at=clock_timestamp()
					where issue='GATE-1' returning issue
				) insert into design_gate_changes (issue) select issue from changed`, open)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("write the design gate change: rows=%d error=%v", tag.RowsAffected(), err)
				}
			}
			changed := false
			r.b.Writes = &gateChangePublisher{landingGitHub: g, after: tc.after, change: func() {
				change(false)
				changed = true
			}}
			r.step(t)
			hasSuccess := slices.Contains(g.posts(), "post #1 head-1 success")
			if !changed || len(g.merges()) != 0 || g.check("head-1") == "success" || hasSuccess != tc.after {
				t.Fatalf("the closed design gate did not stop the write: changed=%t calls=%v", changed, g.calls)
			}
			change(true)
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("the restored design gate did not permit landing: %v", g.calls)
			}
		})
	}
}
