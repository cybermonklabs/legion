package mergebot_test

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestMergeBotReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const foreignApp int64 = 42000
	for _, tc := range append(mergewindowtest.GitHubInputCases(), mergewindowtest.NoDispatchAppCase()) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			mergewindowtest.SetGitHubInputs(&p, botBaseSHA)
			tc.Change(&p)
			dispatchApp := mergewindowtest.DispatchApp
			if tc.Name == mergewindowtest.NoDispatchAppCase().Name {
				dispatchApp = 0
			}
			got := mergebot.Ready(p, freeAdmission(p), acceptedIssueResults(), botBranch, botBaseSHA, dispatchApp)
			if got.Ready != tc.Ready {
				t.Fatalf("Ready = %+v; want ready=%v", got, tc.Ready)
			}
			if tc.Failed == "ci-ok" && got.Reason != mergebot.LeftOutCIOKNotPassed {
				t.Errorf("readiness must name ci-ok, got %+v", got)
			}
			if tc.Failed != "" && tc.Failed != "ci-ok" && (got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != tc.Failed) {
				t.Errorf("readiness must name %s, got %+v", tc.Failed, got)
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
			pins: []int64{mergewindow.MergeBotApp},
			want: true,
		},
		{
			name: "own_check_missing_unpinned",
			want: true,
		},
		{
			name: "own_check_unpinned_beside_its_own_failure",
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: mergewindow.MergeBotApp, Run: 26, State: "COMPLETED", Conclusion: "FAILURE"}},
			want: true,
		},
		{
			name: "own_name_wrong_app",
			pins: []int64{foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "all_pins_must_pass",
			pins: []int64{mergewindow.MergeBotApp, foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "other_pin_passing_beside_missing_own",
			pins: []int64{mergewindow.MergeBotApp, foreignApp},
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
			got := mergebot.Ready(p, freeAdmission(p), acceptedIssueResults(), botBranch, botBaseSHA, 0)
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
			o.Rules.Checks.CheckApps["Dispatch verification"] = []int64{mergewindowtest.DispatchApp}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: "Dispatch verification", Run: 3, App: mergewindowtest.DispatchApp, State: "COMPLETED", Conclusion: "SUCCESS",
			})
			in := botInput([]mergewindow.PullRequest{p}, 1)
			in.Snapshot.Producer.DispatchApp = mergewindowtest.DispatchApp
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
		name, check, state, conclusion string
	}{
		{name: "pr_title_pending_after_stage", check: "pr-title", state: "IN_PROGRESS"},
		{name: "pr_title_failed_after_stage", check: "pr-title", state: "COMPLETED", conclusion: "FAILURE"},
		{name: "ci_pending_after_stage", check: mergebot.CICheck, state: "IN_PROGRESS"},
		{name: "ci_failed_after_stage", check: mergebot.CICheck, state: "COMPLETED", conclusion: "FAILURE"},
	} {
		rig := func(t *testing.T, size int) (*stagingRig, *landingGitHub) {
			r := newStagingRig(t)
			if tc.check == mergebot.CICheck {
				for i := range r.readiness.Snapshot.PullRequests {
					requireActionsCheck(&r.readiness.Snapshot.PullRequests[i], mergebot.CICheck)
				}
			}
			return finishLandingRig(t, r, size)
		}
		named := regexp.MustCompile(`(^|[^-\w])` + regexp.QuoteMeta(tc.check) + `([^-\w]|$)`)
		t.Run(tc.name, func(t *testing.T) {
			r, g := rig(t, 4)
			p := &r.readiness.Snapshot.PullRequests[0]
			index := slices.IndexFunc(p.GitHubReadiness.HeadChecks.Contexts, func(check mergewindow.GitHubCheckEvidence) bool { return check.Name == tc.check })
			if index < 0 || p.GitHubReadiness.HeadChecks.Contexts[index].Conclusion != "SUCCESS" {
				t.Fatalf("passed staging did not start with a passing %s: %+v", tc.check, p.GitHubReadiness.HeadChecks.Contexts)
			}
			run := &p.GitHubReadiness.HeadChecks.Contexts[index]
			run.State, run.Conclusion = tc.state, tc.conclusion
			r.readiness.Evaluation.Admissions = nil
			r.step(t)
			if len(g.merges()) != 0 || g.check(p.Head) == "success" || !named.MatchString(landingFailure(t, r)) {
				t.Fatalf("landing on same-head %s regression: merges=%v, check=%q, failure=%q",
					tc.check, g.merges(), g.check(p.Head), landingFailure(t, r))
			}
			for _, after := range []bool{false, true} {
				name := "before_success"
				if after {
					name = "after_success"
				}
				t.Run(name, func(t *testing.T) {
					r, g := rig(t, 1)
					p := r.readiness.Snapshot.PullRequests[0]
					updated := *p.GitHubReadiness
					checks := *updated.HeadChecks
					checks.Contexts = slices.Clone(checks.Contexts)
					index := slices.IndexFunc(checks.Contexts, func(check mergewindow.GitHubCheckEvidence) bool {
						return check.Name == tc.check
					})
					if index < 0 || checks.Contexts[index].Conclusion != "SUCCESS" {
						t.Fatalf("the passed staging did not start with a passing %s", tc.check)
					}
					checks.Contexts[index].State, checks.Contexts[index].Conclusion = tc.state, tc.conclusion
					updated.HeadChecks = &checks
					assertLandingWaitsAtPublisher(t, r, g, after, func() {
						tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts
							set github_readiness=$3::jsonb where repo=$1 and number=1 and head_sha=$2`, stagingRepo, p.Head, updated)
						if err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("record the same-head %s change: %d rows, %v", tc.check, tag.RowsAffected(), err)
						}
					})
				})
			}
		})
	}
}

func requireActionsCheck(p *mergewindow.PullRequest, name string) {
	o := p.GitHubReadiness
	o.Rules.Required = append(o.Rules.Required, name)
	o.Rules.Checks.CheckApps[name] = []int64{actionsApp}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: name, Run: 5, App: actionsApp, State: "COMPLETED", Conclusion: "SUCCESS",
	})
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
	s := &r.readiness.Snapshot
	s.BaseSHA = g.main
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-2") == "success" {
		t.Fatalf("the current repository base hid #2's stale observation: merges=%v calls=%v", got, g.calls)
	}
	s.BaseSHA = "base"
	r.landSteps(t, g, 1)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
		t.Fatalf("a fresh read did not allow the next unit: merges=%v", got)
	}
	if !landed(t, r) || g.commits[g.main].Tree != "tree" {
		t.Fatalf("landing did not finish on the tested tree: staging=%+v, base=%q", r.first(t), g.main)
	}
}

// A window evaluation older than the verdict can still count a member's read from before a push to
// the default branch. The landing compares the stored read with the head it lands on, so it posts
// nothing and merges nothing until a read there.
func TestLandingWaitsOnAReadFromBeforeAPushToTheDefaultBranch(t *testing.T) {
	r, g := newLandingRigWithSize(t, 1)
	s := &r.readiness.Snapshot
	if _, err := r.p.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now()) on conflict (repo) do update set default_branch = excluded.default_branch, base_sha = excluded.base_sha`,
		stagingRepo, s.DefaultBranch, s.BaseSHA); err != nil {
		t.Fatal(err)
	}
	p := &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })]
	p.GitHubReadiness.Base, p.ReadinessBeforePush = "base-before-push", true
	r.step(t)
	if len(g.posts()) != 0 || len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("a landing used a read from before the push, or gave up on it: calls=%v failure=%q", g.calls, landingFailure(t, r))
	}
	p.GitHubReadiness.Base, p.ReadinessBeforePush = s.BaseSHA, false
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("control: a read at the head it lands on did not let the landing go: merges=%v calls=%v", got, g.calls)
	}
}

// A window evaluation older than the verdict can also count a member's last conflict result while
// GitHub computes the next one. The stored observation says UNKNOWN, so the landing waits.
func TestLandingWaitsForAConflictResultGitHubHasNotComputed(t *testing.T) {
	r, g := newLandingRigWithSize(t, 1)
	judged := r.readiness.Snapshot.PullRequests[0].GitHubReadiness
	unknown := *judged
	unknown.Conflict, unknown.MergeabilityPending, unknown.MergeCommit, unknown.MergeChecks = "UNKNOWN", true, "", nil
	unknown.KeepLastConflict(judged)
	if !mergewindow.SameGitHubEvidence(unknown.OnLastConflict(), judged) {
		t.Fatalf("setup: the evaluation does not judge the last result: %+v", unknown.OnLastConflict())
	}
	hook := &observationHook{landingStore: r.b.Stagings.(landingStore), at: 1, hook: func() {
		if tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness=$2
			where repo=$1 and number=1`, stagingRepo, unknown); err != nil || tag.RowsAffected() != 1 {
			t.Errorf("store #1's UNKNOWN: %d rows, %v", tag.RowsAffected(), err)
		}
	}}
	r.b.Stagings = hook
	r.step(t)
	if hook.reads == 0 || len(g.posts()) != 0 || len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("a landing used a conflict result GitHub dropped, or gave up on it: reads=%d calls=%v failure=%q",
			hook.reads, g.calls, landingFailure(t, r))
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("control: GitHub's answer did not let the landing go: merges=%v calls=%v", got, g.calls)
	}
}

// A landing waits for a member's conflict result, but no longer than ConflictAnswerLimit: GitHub can
// leave one pull request UNKNOWN for hours, and the repository has no other staging meanwhile. The
// member then leaves as any member that is not ready, and nothing merges on the unknown result.
func TestLandingEndsWhereGitHubGivesAMemberNoConflictAnswer(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	staging := r.first(t).ID
	p := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
	unknown := func(after time.Duration) {
		held := *p.GitHubReadiness
		o := held
		o.Conflict, o.MergeabilityPending, o.MergeCommit, o.MergeChecks = "UNKNOWN", true, "", nil
		o.ReadAt = held.ReadAt.Add(after)
		o.KeepLastConflict(&held)
		p.GitHubReadiness = &o
		r.step(t)
	}
	for _, after := range []time.Duration{time.Second, mergewindow.ConflictAnswerLimit - time.Second} {
		unknown(after)
		if failure := landingFailure(t, r); failure != "" || len(g.posts()) != 0 || len(g.merges()) != 0 {
			t.Fatalf("a landing that waits less than the limit gave up, posted or merged: failure=%q calls=%v", failure, g.calls)
		}
	}
	unknown(time.Second)
	want := "member #2 is not ready: GitHub gave no conflict answer for 10 minutes"
	if failure := landingFailureOf(t, r, staging); failure != want || len(g.merges()) != 0 {
		t.Fatalf("after the limit the landing ended with %q, want %q with no merge: %v", failure, want, g.calls)
	}
	if left := departures(t, r, staging); len(left) != 1 || left[2].reason != mergebot.LeftNotReady || left[2].test != want {
		t.Fatalf("the member did not leave alone, as not ready with its reason: %+v", left)
	}
	if g.check("head-1") != "failure" || g.check("head-2") != "failure" || !strings.Contains(g.texts["head-2"], want) {
		t.Fatalf("the pull requests do not show why nothing merged: calls=%v texts=%v", g.calls, g.texts)
	}
	if _, _, open, err := r.s.InFlightStaging(t.Context(), stagingRepo); err != nil || open {
		t.Fatalf("the ended landing still holds the repository's staging: %t, %v", open, err)
	}
}

func TestLandingKeepsTheTestedStagingWhenTheNextMemberHasNoObservation(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	staged := r.first(t)
	r.step(t)
	want := []string{"merge #1 head-1"}
	if got := g.merges(); !slices.Equal(got, want) {
		t.Fatalf("control: the first merge did not move main: merges=%v", got)
	}

	s := &r.readiness.Snapshot
	oldBase := s.BaseSHA
	next := &s.PullRequests[1]
	observation := next.GitHubReadiness
	s.BaseSHA, next.GitHubReadiness = g.main, nil
	r.step(t)
	if got := g.merges(); !slices.Equal(got, want) || g.check("head-2") == "success" {
		t.Fatalf("a member with no observation on the new base advanced: merges=%v calls=%v", got, g.calls)
	}
	if current := r.first(t); current.ID != staged.ID || current.Verdict != mergebot.StagingPassed ||
		!current.EndedAt.IsZero() || landingFailure(t, r) != "" {
		t.Fatalf("a missing observation did not leave the same tested staging waiting: %+v", current)
	}

	s.BaseSHA, next.GitHubReadiness = oldBase, observation
	r.landSteps(t, g, 1)
	if got := g.merges(); !slices.Equal(got, append(want, "merge #2 head-2")) || !landed(t, r) {
		t.Fatalf("the new observation did not release the same tested staging: merges=%v calls=%v", got, g.calls)
	}
}

func TestMergeBotLandsOnACompletedReadOfAnyAge(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	started := time.Now()
	now := started.Add(15*time.Minute + time.Nanosecond)
	r.b.Now = func() time.Time { return now }
	s := &r.readiness.Snapshot
	s.GitHubReadinessCompleteAt = &started
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, *s, r.readiness.Evaluation)
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("an evaluation whose completed read is older than 15 minutes did not land: %v", got)
	}
}

func TestMergeBotWaitsWhenARecordedEventInvalidatesItsJudgement(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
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

func TestMergeBotPostsTheNextLayerWhateverTheCompletedReadsAge(t *testing.T) {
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
	if !slices.Contains(g.calls, "post #1 head-1 success") || !slices.Contains(g.calls, "post #2 head-2 success") ||
		len(g.merges()) == 0 || g.check("head-1") == "failure" {
		t.Fatalf("time past 15 minutes between posts stopped the landing: %v", g.calls)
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

func TestLandingWaitsWhenAClaimChangesAtSend(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  string
	}{
		{name: "new_link"},
		{name: "relinked", old: "OLD-1"},
		{name: "unread_claim"},
	} {
		for _, after := range []bool{false, true} {
			boundary := "before_success"
			if after {
				boundary = "after_success"
			}
			t.Run(tc.name+"/"+boundary, func(t *testing.T) {
				r, g := newLandingRigWithSize(t, 1)
				const url = "https://github.com/" + stagingRepo + "/pull/1"
				publishOpenGate(t, r, "NEW-1")
				if tc.old != "" {
					publishOpenGate(t, r, tc.old)
				}
				pr := &r.readiness.Snapshot.PullRequests[0]
				pr.Rank.HasIssue, pr.Rank.IssueKey = tc.old != "", tc.old
				r.b.Results = func(_ context.Context, issue, _, _, _ string, _ int) (mergebot.IssueResults, error) {
					if issue != tc.old {
						t.Fatalf("read stale evaluation's unexpected issue %q; want %q", issue, tc.old)
					}
					return acceptedIssueResults(), nil
				}
				if tag, err := r.p.Exec(t.Context(), `update merge_bot_pull_request_claims
					set body_issue_key=$2, head_in_repo=false where repo=$1 and number=1`, stagingRepo, tc.old); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("seed #1's initial claim: %d rows, %v", tag.RowsAffected(), err)
				}
				change := func() {
					t.Helper()
					sql := `insert into issue_external_links (issue_key,url,kind) values ('NEW-1',$1,'github')`
					arg := url
					if tc.name == "unread_claim" {
						sql = `update pull_request_heads set event_at=clock_timestamp() where repo=$1 and number=1`
						arg = stagingRepo
					}
					if tag, err := r.p.Exec(t.Context(), sql, arg); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("change #1's durable claim: %d rows, %v", tag.RowsAffected(), err)
					}
				}
				assertLandingWaitsAtPublisher(t, r, g, after, change)
				remove, arg := `delete from issue_external_links where issue_key='NEW-1' and url=$1`, url
				if tc.name == "unread_claim" {
					remove, arg = `update merge_bot_pull_request_claims c set updated_at=h.event_at
						from pull_request_heads h where c.repo=$1 and c.number=1 and h.repo=c.repo and h.number=c.number`, stagingRepo
				}
				if tag, err := r.p.Exec(t.Context(), remove, arg); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("restore #1's attribution: %d rows, %v", tag.RowsAffected(), err)
				}
				r.step(t)
				if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
					t.Fatalf("restoring the same claim did not permit landing: %v", g.calls)
				}
			})
		}
	}
}

func TestLandingWaitsWhenIssueEvidenceIsRevokedAtSend(t *testing.T) {
	const issue = "GATE-1"
	for _, gate := range []string{"acceptance", "required_result"} {
		for _, after := range []bool{false, true} {
			boundary := "before_success"
			if after {
				boundary = "after_success"
			}
			t.Run(gate+"/"+boundary, func(t *testing.T) {
				unstarted := newStagingRig(t)
				head := strings.Repeat("a", 40)
				unstarted.group.Members[0].Head = head
				r, g := finishLandingRig(t, unstarted, 1)
				linkGateToPullRequest(t, r, gateCase{"open", true, true, new(true)}, 1, 0)
				ctx := t.Context()
				if _, err := r.p.Exec(ctx, `update issues set assignee='alice' where key=$1`, issue); err != nil {
					t.Fatal(err)
				}
				actor := model.Actor{Kind: "user", ID: "alice"}
				now := time.Now()
				writeAcceptance := func(verdict string, at time.Time) {
					t.Helper()
					write := workflowstore.StepWrite{
						ID: uuid.NewString(), Issue: issue,
						Task: new("assignee-acceptance"), Place: new(1), Kind: new(workflowstore.StepKindStep),
						Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
						StartedAt: new(now), EndedAt: new(at), Result: new(verdict), EndCommit: new(head),
						PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: 1},
					}
					if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
						_, _, err := workflowstore.PutOwnAcceptance(ctx, tx, write, actor, at)
						return err
					}); err != nil {
						t.Fatalf("write %s acceptance: %v", verdict, err)
					}
				}
				writeAcceptance(workflowstore.ResultPassed, now)
				var result string
				if err := r.p.QueryRow(ctx, `with doc as (
					insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
					values ($1,'GATE','verification-md','verification.md','doc',$2) returning id
				) insert into check_results (issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,
					check_sha256,role,commit_sha,verdict,actor,commit_repo)
					select $1,$1,id,'required-result',1,'words','tester',$3,'pass',$2,$4 from doc returning id::text`,
					issue, actor, head, stagingRepo).Scan(&result); err != nil {
					t.Fatalf("record required result: %v", err)
				}
				r.b.Results = func(ctx context.Context, key, requested, repo, _ string, pr int) (mergebot.IssueResults, error) {
					step, found, err := workflowstore.AcceptanceForPR(ctx, r.p, key, repo, pr, "b1")
					if err != nil {
						return mergebot.IssueResults{}, err
					}
					accepted, passed := workflowstore.AcceptedCommit(step)
					out := mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: found && passed && accepted == requested}
					var recorded bool
					err = r.p.QueryRow(ctx, `select exists (select from check_results c
						where c.id=$1 and c.issue_key=$2 and c.commit_sha=$3 and c.verdict='pass'
						and not exists (select from check_result_retractions r where r.result_id=c.id))`,
						result, key, requested).Scan(&recorded)
					if !recorded {
						out.Failing = []string{"required-result"}
					}
					return out, err
				}
				assertLandingWaitsAtPublisher(t, r, g, after, func() {
					if gate == "acceptance" {
						writeAcceptance(workflowstore.ResultFailed, now.Add(time.Second))
						return
					}
					if tag, err := r.p.Exec(ctx, `with event as (
						insert into events (issue_key,seq,type,actor,payload,notify)
						values ($1,1,'result.retracted',$2,jsonb_build_object('issue',$1::text,'result_id',$3::text),false)
						returning seq
					) insert into check_result_retractions (result_id,reason,actor,event_seq)
					select $3::uuid,'the result is invalid',$2,seq from event`, issue, actor, result); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("retract the required result: %d rows, %v", tag.RowsAffected(), err)
					}
				})
				out, err := r.b.Results(ctx, issue, head, stagingRepo, "base", 1)
				if err != nil || out.AcceptancePassed != (gate != "acceptance") ||
					slices.Contains(out.Failing, "required-result") != (gate == "required_result") {
					t.Fatalf("durable gate answer after revocation = %+v, %v", out, err)
				}
			})
		}
	}
}

// GitHub keeps the same verdict on a replacement run of a required check, but a write must stop
// on any change of the evidence the evaluation read, until the window judges the new evidence.
func TestLandingWaitsWhenGitHubEvidenceIsReplacedAtSend(t *testing.T) {
	for _, after := range []bool{false, true} {
		boundary := "before_success"
		if after {
			boundary = "after_success"
		}
		t.Run(boundary, func(t *testing.T) {
			r, g := newLandingRigWithSize(t, 1)
			pr := &r.readiness.Snapshot.PullRequests[0]
			replaced := replaceRequiredRun(t, pr.GitHubReadiness, "pr-title")
			assertLandingWaitsAtPublisher(t, r, g, after, func() {
				tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness=$2
					where repo=$1 and number=1`, stagingRepo, replaced)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("replace #1's GitHub evidence: %d rows, %v", tag.RowsAffected(), err)
				}
			})
			pr.GitHubReadiness = replaced
			reread, rules := *replaced, *replaced.Rules
			at := time.Now().UTC()
			reread.ReadAt, rules.ReadAt = at, at
			reread.Rules = &rules
			if tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness=$2
				where repo=$1 and number=1`, stagingRepo, &reread); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("reread #1's GitHub evidence: %d rows, %v", tag.RowsAffected(), err)
			}
			mergebot.StagingEvaluationForTest(r.b, r.group.Repo, r.readiness.Snapshot, r.readiness.Evaluation)
			mergebot.StagingStepForTest(t.Context(), r.b, r.group.Repo)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("the evaluated replacement did not permit landing: %v", g.calls)
			}
		})
	}
}

func replaceRequiredRun(t *testing.T, o *mergewindow.GitHubReadiness, name string) *mergewindow.GitHubReadiness {
	t.Helper()
	encoded, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var replaced mergewindow.GitHubReadiness
	if err := json.Unmarshal(encoded, &replaced); err != nil {
		t.Fatal(err)
	}
	contexts := replaced.HeadChecks.Contexts
	i := slices.IndexFunc(contexts, func(c mergewindow.GitHubCheckEvidence) bool { return c.Name == name })
	if i < 0 || contexts[i].Conclusion != "SUCCESS" || !slices.Contains(replaced.Rules.Required, name) {
		t.Fatalf("control: %s is not a passing required check of the observation: %+v", name, contexts)
	}
	contexts[i].Run += 100
	return &replaced
}

// The gate reads an issue's before_merge checks from Dispatch's CI record at the head
// (delivery.GateReader.ResultsAt). A failure recorded after that read appends no issue event and
// waits for the window's next pass, and GitHub requires no such check, so only a fence of the
// record itself stops the write.
func TestLandingWaitsWhenTheIssuesCIResultFailsAtSend(t *testing.T) {
	for _, tc := range []struct {
		name        string
		after       bool
		repo        string
		otherCommit bool
	}{
		{name: "before_success", repo: stagingRepo},
		{name: "after_success", after: true, repo: stagingRepo},
		{name: "other_repository", repo: mirrorRepo},
		{name: "other_head", repo: stagingRepo, otherCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, record, head := issueCILanding(t)
			failed := cieventstest.Run{Repo: tc.repo, SHA: head, Name: issueCICheck, ID: 102, SuiteID: 12, Conclusion: "failure"}
			if tc.otherCommit {
				failed.SHA = strings.Repeat("b", 40)
				r.b.Writes = &gateChangePublisher{landingGitHub: g, change: func() { record.Head(failed) }}
				r.step(t)
				if got := g.merges(); !slices.Equal(got, []string{"merge #1 " + head}) {
					t.Fatalf("a failure at another head stopped the landing: %v", g.calls)
				}
				return
			}
			assertLandingWaitsAtPublisher(t, r, g, tc.after, func() { record.Head(failed) })
			r.step(t)
			if failure := landingFailure(t, r); len(g.merges()) != 0 || !strings.Contains(failure, string(mergebot.LeftOutIssueResultsNotPassed)) {
				t.Fatalf("the next read did not refuse the failed result: failure=%q calls=%v", failure, g.calls)
			}
		})
	}
}

// The bot's own success post, and the window's own run, reach Dispatch's CI record at the head
// too. They prove no check, so one recorded between the success post and the merge does not stop
// the merge, else every retry's own post would stop the next. A first post of the bot's App at
// the head whose run arrives before its suite opens a gap of that suite (cievents/record.go:447),
// which can make another check of the suite unread, so it stops that merge once; the retry's post
// changes nothing more and merges.
func TestLandingMergesWhenOnlyDispatchsOwnRunsReachTheRecordAtSend(t *testing.T) {
	const app = 4242
	own := func(head string, id int64, name string) cieventstest.Run {
		return cieventstest.Run{Repo: stagingRepo, SHA: head, Name: name, ID: id, SuiteID: 31, AppID: app, Conclusion: "success"}
	}
	t.Run("post_with_its_suite", func(t *testing.T) {
		r, g, record, head := issueCILanding(t)
		r.b.Writes = &gateChangePublisher{landingGitHub: g, after: true, change: func() {
			record.Head(own(head, 301, checknames.MergeBotCheck), own(head, 302, checknames.MergeWindowCheck))
		}}
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 " + head}) {
			t.Fatalf("the bot's own runs stopped the merge: calls=%v", g.calls)
		}
	})
	t.Run("first_post_opens_a_suite_gap", func(t *testing.T) {
		r, g, record, head := issueCILanding(t)
		r.b.Writes = &gateChangePublisher{landingGitHub: g, after: true, change: func() { record.Runs(own(head, 301, checknames.MergeBotCheck)) }}
		r.step(t)
		if len(g.merges()) != 0 || g.check(head) == "success" {
			t.Fatalf("the gap the first post opened did not stop the merge once: calls=%v", g.calls)
		}
		r.b.Writes = &gateChangePublisher{landingGitHub: g, after: true, change: func() { record.Runs(own(head, 303, checknames.MergeBotCheck)) }}
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 " + head}) {
			t.Fatalf("the retry's own post stopped the merge again: calls=%v", g.calls)
		}
	})
}

// The gate reads more of the record than the runs of the issue's checks: a gap of a suite only
// Dispatch's own runs name can make a mapped check unread, and the open state of a pull request
// at the head in another repository chooses which record it reads. A change of either stops the
// write.
func TestLandingWaitsWhenWhatTheGateReadsChangesAtSend(t *testing.T) {
	const app = 4242
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, r *stagingRig, record *cieventstest.Writer, head string)
	}{
		{name: "own_suite_gap", change: func(t *testing.T, r *stagingRig, record *cieventstest.Writer, head string) {
			record.Suite(cieventstest.Suite{Repo: stagingRepo, SHA: head, ID: 31, AppID: app, Count: 5})
		}},
		{name: "read_via_ci_failure", change: func(t *testing.T, r *stagingRig, record *cieventstest.Writer, head string) {
			record.Head(cieventstest.Run{Repo: forkRepo, SHA: head, Name: issueCICheck, ID: 401, SuiteID: 41, Conclusion: "failure"})
		}},
		{name: "read_via_checks_map", change: func(t *testing.T, r *stagingRig, _ *cieventstest.Writer, head string) {
			if _, err := r.p.Exec(t.Context(), `insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq) values ($1, null, null, 1)`, forkRepo); err != nil {
				t.Errorf("retire the CI checks map of %s: %v", forkRepo, err)
			}
		}},
		{name: "other_repository_closed", change: func(t *testing.T, r *stagingRig, _ *cieventstest.Writer, head string) {
			if tag, err := r.p.Exec(t.Context(), `update pull_request_heads set state='closed' where repo=$1 and number=5`, mirrorRepo); err != nil || tag.RowsAffected() != 1 {
				t.Errorf("close the issue's pull request in %s: %d rows, %v", mirrorRepo, tag.RowsAffected(), err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, record, head := issueCILanding(t)
			record.Runs(cieventstest.Run{Repo: stagingRepo, SHA: head, Name: checknames.MergeBotCheck, ID: 301, SuiteID: 31, AppID: app, Conclusion: "success"})
			assertLandingWaitsAtPublisher(t, r, g, false, func() { tc.change(t, r, record, head) })
		})
	}
}

const (
	issueCICheck = "issue-before-merge"
	mirrorRepo   = "acme/mirror"
	parentRepo   = "acme/parent"
	forkRepo     = "forker/widgets"
)

func issueCILanding(t *testing.T) (*stagingRig, *landingGitHub, *cieventstest.Writer, string) {
	t.Helper()
	unstarted := newStagingRig(t)
	head := strings.Repeat("a", 40)
	unstarted.group.Members[0].Head = head
	r, g := finishLandingRig(t, unstarted, 1)
	linkGateToPullRequest(t, r, gateCase{"open", true, true, new(true)}, 1, 0)
	if _, err := r.p.Exec(t.Context(), `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,url,checked_at,issue_key)
		values ($1,5,$2,'mirror-5','main','open','https://github.com/acme/mirror/pull/5',now(),'GATE-1')`, mirrorRepo, head); err != nil {
		t.Fatalf("store the issue's pull request in %s at #1's head: %v", mirrorRepo, err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,url,checked_at,issue_key,read_via)
		values ($1,6,$2,'fork-6','main','open','https://github.com/acme/parent/pull/6',now(),'GATE-1',$3)`, parentRepo, head, forkRepo); err != nil {
		t.Fatalf("store the issue's pull request of %s read through %s at #1's head: %v", parentRepo, forkRepo, err)
	}
	record := cieventstest.New(t, r.p)
	record.Head(cieventstest.Run{Repo: stagingRepo, SHA: head, Name: issueCICheck, ID: 101, SuiteID: 11, Conclusion: "success"})
	r.b.Results = func(ctx context.Context, _, requested, repo, _ string, _ int) (mergebot.IssueResults, error) {
		newest := int64(0)
		conclusion := ""
		for _, at := range []string{repo, mirrorRepo} {
			read, err := cievents.Read(ctx, r.p, at, requested)
			if err != nil {
				return mergebot.IssueResults{}, err
			}
			for _, run := range read.Runs {
				if run.Name == issueCICheck && run.ID > newest {
					newest, conclusion = run.ID, string(run.Conclusion)
				}
			}
		}
		if conclusion != "success" {
			return acceptedIssueResults(issueCICheck), nil
		}
		return acceptedIssueResults(), nil
	}
	return r, g, record, head
}

type observationHook struct {
	landingStore
	reads, at int
	hook      func()
}

func (s *observationHook) LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]mergebot.LandingObservation, error) {
	s.reads++
	if s.reads == s.at {
		s.hook()
	}
	return s.landingStore.LandingObservations(ctx, repo, numbers)
}

// The guard's reads are not one snapshot: a CI failure recorded while it reads GitHub's
// observations must still stop the write that follows. The guard reads the observations once
// before the direct gates, and twice in each check, before and after the revisions: reads 2 and 3
// before the journal, 4 and 5 at the success post, 6 and 7 at the merge.
func TestLandingWaitsWhenTheIssuesCIResultFailsDuringTheGuardsObservationRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		at     int
		posted bool
	}{
		{name: "at_success_post", at: 4},
		{name: "at_merge", at: 6, posted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, record, head := issueCILanding(t)
			hook := &observationHook{landingStore: r.b.Stagings.(landingStore), at: tc.at, hook: func() {
				record.Head(cieventstest.Run{Repo: stagingRepo, SHA: head, Name: issueCICheck, ID: 102, SuiteID: 12, Conclusion: "failure"})
			}}
			r.b.Stagings = hook
			r.step(t)
			posted := slices.Contains(g.posts(), "post #1 "+head+" success")
			if hook.reads < tc.at || len(g.merges()) != 0 || g.check(head) == "success" || posted != tc.posted {
				t.Fatalf("a failure recorded during observation read %d did not stop the write: reads=%d calls=%v", tc.at, hook.reads, g.calls)
			}
		})
	}
}

type ciReadHook struct {
	landingStore
	reads, at int
	hook      func()
}

func (s *ciReadHook) CIRecordRevisions(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	s.reads++
	if s.reads == s.at {
		s.hook()
	}
	return s.landingStore.CIRecordRevisions(ctx, repo, heads)
}

// GitHub evidence replaced while the guard reads the CI record must stop the write too: the guard
// reads the observations again after the revisions. Its CI reads are one before the direct gates,
// then one before the journal, one at the success post and one at the merge.
func TestLandingWaitsWhenGitHubEvidenceIsReplacedDuringTheGuardsCIRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		at     int
		posted bool
	}{
		{name: "at_success_post", at: 3},
		{name: "at_merge", at: 4, posted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g, _, head := issueCILanding(t)
			replaced := replaceRequiredRun(t, r.readiness.Snapshot.PullRequests[0].GitHubReadiness, "pr-title")
			hook := &ciReadHook{landingStore: r.b.Stagings.(landingStore), at: tc.at, hook: func() {
				if tag, err := r.p.Exec(t.Context(), `update pull_request_window_facts set github_readiness=$2
					where repo=$1 and number=1`, stagingRepo, replaced); err != nil || tag.RowsAffected() != 1 {
					t.Errorf("replace #1's GitHub evidence: %d rows, %v", tag.RowsAffected(), err)
				}
			}}
			r.b.Stagings = hook
			r.step(t)
			posted := slices.Contains(g.posts(), "post #1 "+head+" success")
			if hook.reads < tc.at || len(g.merges()) != 0 || g.check(head) == "success" || posted != tc.posted {
				t.Fatalf("evidence replaced during CI read %d did not stop the write: reads=%d calls=%v", tc.at, hook.reads, g.calls)
			}
		})
	}
}

func assertLandingWaitsAtPublisher(t *testing.T, r *stagingRig, g *landingGitHub, after bool, change func()) {
	t.Helper()
	changed := false
	r.b.Writes = &gateChangePublisher{landingGitHub: g, after: after, change: func() {
		change()
		changed = true
	}}
	r.step(t)
	head := r.readiness.Snapshot.PullRequests[0].Head
	posted := slices.Contains(g.posts(), "post #1 "+head+" success")
	if !changed || len(g.merges()) != 0 || g.check(head) == "success" || posted != after {
		t.Fatalf("the committed gate change did not stop the write: changed=%t calls=%v", changed, g.calls)
	}
}
