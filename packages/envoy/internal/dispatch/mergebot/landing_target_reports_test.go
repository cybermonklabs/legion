//go:build testhooks

package mergebot_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	postRuleCheckID    = "c-exact"
	postRuleTestCase   = "fixture.WorkerTest.TestReportCase"
	postRuleGroupCheck = `:::check{#c-exact when="before_merge" ci_check="bazel://pkg:x_test#fixture.WorkerTest.TestReportCase" ci_repo="acme/widgets" branches="branch-2" negative_control="Break TestReportCase."}
The staging test passes.
:::
`
)

type landingTargetProof bool

func (p landingTargetProof) Proves(number int, head string, check mergebot.GroupTargetCheck) (selected, passed bool) {
	return true, bool(p) && number == 2 && head == "head-2" && check.Target == "//pkg:test" && check.Test == "TestSpec"
}

type unselectedLandingTargetProof struct{}

func (unselectedLandingTargetProof) Proves(int, string, mergebot.GroupTargetCheck) (bool, bool) {
	return false, false
}

func TestMergeBotPostsOnlyWhereTheGroupProvesTheIssuesChecks(t *testing.T) {
	requireDatabaseInCI(t)

	for _, row := range []struct {
		name        string
		proof       mergebot.GroupTargetEvidence
		wantMerges  int
		wantOwnFail bool
	}{
		{name: "reached_missing", proof: landingTargetProof(false), wantOwnFail: true},
		{name: "target_omitted", proof: unselectedLandingTargetProof{}, wantOwnFail: true},
		{name: "all_proved_pass", proof: landingTargetProof(true), wantMerges: 3},
		{name: "batch_incomplete"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "reached_missing" || row.name == "all_proved_pass" {
				check := postRuleTestCase
				if row.name == "reached_missing" {
					check = "fixture.WorkerTest.TestNeverReported"
				}
				r, github, records, finish := testerBuildStaging(t)
				postRuleIssue(t, r, 2, mergebot.IssueResults{
					Read: true, Failing: []string{"c-confirmation", postRuleCheckID},
					GroupTargets: []mergebot.GroupTargetCheck{
						{ID: "c-confirmation", Target: "//z:z_test", Test: postRuleTestCase},
						{ID: postRuleCheckID, Target: "//pkg:x_test", Test: check},
					},
				})
				r.b.GroupTargets = r.s.GroupTargetReports
				staging := finishPostRuleBuild(t, r, finish, nil)
				result, _ := testerBuildResult(t, r, records, staging, "passed", "")
				deliverPostRuleReports(t, r, staging, result, records)
				if row.wantOwnFail {
					r.step(t)
				} else {
					r.landSteps(t, github, 4)
				}
				if row.wantOwnFail {
					requirePostRuleRefusal(t, r, github, staging, 2)
				} else {
					requireBuildTesterLanding(t, r, github, mergebot.StagingPassed)
				}
			}
			r, github, _ := newIssueLandingRig(t, 3)
			staging := r.first(t)
			markBuildStaging(t, r, staging.ID)
			resultsAt := r.b.Results
			r.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				results, err := resultsAt(ctx, issue, head, repo, base, number)
				if number == 2 {
					results.Failing = append(results.Failing, "c-exact")
					results.GroupTargets = []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:test", Test: "TestSpec"}}
				}
				return results, err
			}
			r.b.GroupTargets = func(_ context.Context, got mergebot.Staging, n int) (mergebot.GroupTargetEvidence, error) {
				if got.Repo != stagingRepo || got.ID != staging.ID || got.SHA != staging.SHA || n != staging.Pushes[len(staging.Pushes)-1].N {
					t.Fatalf("group proof reads %+v push %d, want staging %s at %s", got, n, staging.ID, staging.SHA)
				}
				return row.proof, nil
			}
			if row.wantMerges > 0 {
				r.landSteps(t, github, row.wantMerges)
			} else {
				r.step(t)
			}
			if merges := github.merges(); len(merges) != row.wantMerges {
				t.Fatalf("merges = %v, want %d", merges, row.wantMerges)
			}
			if row.wantOwnFail {
				want := []string{"post #1 head-1 failure", "post #2 head-2 failure", "post #3 head-3 failure"}
				if got := github.posts(); !slices.Equal(got, want) {
					t.Fatalf("rejected group's checks = %v, want %v", got, want)
				}
			} else if row.wantMerges == 0 && len(github.posts()) != 0 {
				t.Fatalf("posted before every member had group proof: %v", github.posts())
			}
			var excluded bool
			if err := r.p.QueryRow(t.Context(), `select exists(select from merge_bot_staging_left
where repo=$1 and staging=$2 and number=2 and head='head-2' and reason='own_failure' and test='c-exact')`, stagingRepo, staging.ID).Scan(&excluded); err != nil {
				t.Fatal(err)
			}
			if excluded != row.wantOwnFail {
				t.Fatalf("group check c-exact recorded as own failure: %t, want %t", excluded, row.wantOwnFail)
			}
		})
	}

	t.Run("reached_failed", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		postRuleTarget(t, r, 2)
		failure := testerBuildFailure("//pkg:x_test", "pkg/x.go")
		base := recordTesterBuildBase(t, r, failure)
		staging := finishPostRuleBuild(t, r, finish, failure)
		result, events := testerBuildResult(t, r, records, staging, "failed", "//pkg:x_test")
		requireTesterBuildBase(t, events, base)
		if got := r.first(t); got.Verdict != mergebot.StagingLands {
			t.Fatalf("R5 verdict = %s; want the matching base failure removed before judging c-exact", got.Verdict)
		}
		deliverPostRuleReports(t, r, staging, result, records)
		r.step(t)
		requirePostRuleRefusal(t, r, g, staging, 2)
	})

	for _, row := range []struct {
		name   string
		member mergebot.BuildReportMember
	}{
		{name: "wrong_member", member: mergebot.BuildReportMember{Number: 1, Head: "head-1"}},
		{name: "wrong_head", member: mergebot.BuildReportMember{Number: 2, Head: "earlier-head-2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g, _, finish := testerBuildStaging(t)
			postRuleTarget(t, r, 2)
			plantPostRuleReports(t, r, func(batch *mergebot.BuildTargetReportBatch) {
				for i := range batch.Reports {
					if batch.Reports[i].Target == "//pkg:x_test" {
						batch.Reports[i].Members = []mergebot.BuildReportMember{row.member}
					}
				}
			})
			staging := finishPostRuleBuild(t, r, finish, nil)
			r.step(t)
			requireNoTesterGitHubWrites(t, g)
			requirePostRuleWaiting(t, r, staging)
		})
	}

	t.Run("agent_recorded_not_group", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		const directCheck = `
:::check{#c-agent when="before_merge" surface="cli" run="scripts/check-owner-review" branches="branch-2" negative_control="Remove the approval and observe a refusal."}
The owner review is present.
:::
`
		head, artifact := wirePostRuleGate(t, r, g, postRuleGroupCheck+directCheck)
		if results, err := r.b.Results(t.Context(), "TEST-2", head, stagingRepo, "base", 2); err != nil ||
			!slices.Contains(results.Failing, "c-agent") {
			t.Fatalf("without an agent result, results = %+v, %v; want c-agent failing", results, err)
		}
		tag, err := r.p.Exec(t.Context(), `insert into check_results
			(issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,check_sha256,role,commit_sha,verdict,actor,session,negative_control)
			select 'TEST-2','TEST-2',artifact_id,block_id,changed_version,text_sha256,'tester',$2,'pass',
			       '{"kind":"session","id":"agent-tester"}','agent-tester','The command refused missing approval.'
			from document_blocks where artifact_id=$1 and block_id='c-agent' and type='check'`, artifact, head)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("recording agent result for c-agent = %v, %v", tag, err)
		}
		results, err := r.b.Results(t.Context(), "TEST-2", head, stagingRepo, "base", 2)
		if err != nil || !results.Read || !slices.Equal(results.Failing, []string{"c-exact"}) ||
			!slices.Equal(results.GroupTargets, []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:x_test", Test: "fixture.WorkerTest.TestReportCase"}}) {
			t.Fatalf("with the agent pass and no staging proof yet, results = %+v, %v; want only c-exact due from the group", results, err)
		}
		staging := finishPostRuleBuild(t, r, finish, nil)
		result, _ := testerBuildResult(t, r, records, staging, "passed", "")
		deliverPostRuleReports(t, r, staging, result, records)
		r.landSteps(t, g, 4)
		if got := g.check(head); got != "success" || !g.pulls[2].merged || !landed(t, r) {
			t.Fatalf("agent pass held #2 after the group proved c-exact: check=%q calls=%v; logs=%s", got, g.calls, r.logs.String())
		}
	})

	t.Run("failed_member_excluded", func(t *testing.T) {
		r, g, staging := rejectedPostRuleCase(t, 2, func(*stagingRig) {})
		requirePostRuleRefusal(t, r, g, staging, 2)
		excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, []mergebot.Member{
			{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}, {Number: 2, Head: "next-head-2"}, {Number: 3, Head: "head-3"},
		})
		if err != nil || len(excluded) != 1 || !slices.Equal(excluded[2], []string{"head-2"}) {
			t.Fatalf("excluded heads = %v, %v; want #2's tested head alone", excluded, err)
		}
	})

	t.Run("failure_comment", func(t *testing.T) {
		r, g, staging := rejectedPostRuleCase(t, 2, func(r *stagingRig) { startIssueTeller(t, r) })
		requirePostRuleRefusal(t, r, g, staging, 2)
		r.step(t)
		bodies := forkComments(t, r)
		if len(bodies) != 1 || !strings.Contains(bodies[0], "#2 at head-2 left merge bot staging "+staging.ID.String()) ||
			!strings.Contains(bodies[0], "Failed test:\n```\nc-exact\n```") {
			t.Fatalf("TEST-2 comments = %q; want one departure comment naming c-exact; departures=%+v logs=%s", bodies, departures(t, r, staging.ID), r.logs.String())
		}
		if got := departures(t, r, staging.ID)[2]; got.issue != "TEST-2" || !got.told {
			t.Fatalf("#2 departure = %+v; want a stored notice on TEST-2", got)
		}
	})

	t.Run("other_members_restage", func(t *testing.T) {
		r, g, first := rejectedPostRuleCase(t, 2, func(r *stagingRig) { r.builder.memberCommits = true })
		requirePostRuleRefusal(t, r, g, first, 2)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || all[1].ID == first.ID || all[1].SHA == first.SHA ||
			all[1].HalfOf != uuid.Nil || !slices.Equal(stagedNumbers(all[1]), []int{1, 3, 4}) ||
			len(all[1].Pushes) != 1 || all[1].Pushes[0].Ref == first.Pushes[0].Ref ||
			all[1].Pushes[0].SentAt.IsZero() || len(r.builder.sent) != 2 {
			t.Fatalf("stagings = %+v, pushes = %+v; want #1, #3 and #4 pushed once under a new staging", all, r.builder.sent)
		}
		if len(g.merges()) != 0 || hasPostRuleSuccess(g) {
			t.Fatalf("used the first result to land members of the new staging: %v", g.calls)
		}
	})

	t.Run("checks_before_first_merge", func(t *testing.T) {
		r, g, staging := rejectedPostRuleCase(t, 4, func(r *stagingRig) {
			r.b.GroupTargets = func(ctx context.Context, s mergebot.Staging, push int) (mergebot.GroupTargetEvidence, error) {
				if len(githubMergeRows(t, r, s)) != 0 {
					t.Fatal("the bot journaled a merge before reading the last member's required check")
				}
				return r.s.GroupTargetReports(ctx, s, push)
			}
		})
		requirePostRuleRefusal(t, r, g, staging, 4)
		if got := githubMergeRows(t, r, staging); len(got) != 0 {
			t.Fatalf("merge journal = %+v; want no merge based on a staging that failed #4's check", got)
		}
	})

	t.Run("group_only_not_due_at_head", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		head, _ := wirePostRuleGate(t, r, g, postRuleGroupCheck)
		results, err := r.b.Results(t.Context(), "TEST-2", head, stagingRepo, "base", 2)
		if err != nil || !results.Read || !results.AcceptancePassed ||
			!slices.Equal(results.Failing, []string{"c-exact"}) ||
			!slices.Equal(results.GroupTargets, []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:x_test", Test: "fixture.WorkerTest.TestReportCase"}}) {
			t.Fatalf("before the group runs, results = %+v, %v; want owner acceptance and only a check due from staging", results, err)
		}
		r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
		group := recordBotGroup(t, r, mergebot.ModeLand)
		if !slices.ContainsFunc(group.Members, func(member mergebot.Member) bool { return member.Number == 2 && member.Head == head }) {
			t.Fatalf("the bot omitted #2 from the admitted group: %+v", group)
		}
		staging := finishPostRuleBuild(t, r, finish, nil)
		result, _ := testerBuildResult(t, r, records, staging, "passed", "")
		deliverPostRuleReports(t, r, staging, result, records)
		r.landSteps(t, g, 4)
		if got := g.check(head); got != "success" || !g.pulls[2].merged || !landed(t, r) {
			t.Fatalf("admitted #2 failed to land on its own staging proof: check=%q calls=%v; logs=%s", got, g.calls, r.logs.String())
		}
	})

	t.Run("wrong_staging_commit", func(t *testing.T) {
		t.Run("another_commit", func(t *testing.T) {
			r, g, _, finish := testerBuildStaging(t)
			postRuleTarget(t, r, 2)
			plantPostRuleReports(t, r, func(batch *mergebot.BuildTargetReportBatch) {
				batch.Commit, batch.Selection.Commit = "unrelated-staging-commit", "unrelated-staging-commit"
			})
			staging := finishPostRuleBuild(t, r, finish, nil)
			r.step(t)
			requireNoTesterGitHubWrites(t, g)
			requirePostRuleWaiting(t, r, staging)
		})

		t.Run("same_commit_another_staging", func(t *testing.T) {
			r, g, records, finish := testerBuildStaging(t)
			postRuleTarget(t, r, 2)
			staging := finishPostRuleBuild(t, r, finish, nil)
			result, _ := testerBuildResult(t, r, records, staging, "passed", "")
			batch := postRuleBatch(t, staging, result, records)
			other := previousPostRuleStaging(t, r, staging)
			batch.Run = fmt.Sprintf("%s/1", other.ID)
			body, err := json.Marshal(batch)
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(body))
			if err := r.s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{
				Kind: mergebot.BuildResult, Repo: stagingRepo, Staging: other.ID, Push: 1, Result: "passed", Bound: true, TargetReportsDigest: digest,
			}); err != nil {
				t.Fatal(err)
			}
			storePostRuleReports(t, r, other, 1, digest, body)
			r.step(t)
			requireNoTesterGitHubWrites(t, g)
			requirePostRuleWaiting(t, r, staging)
		})
	})

	t.Run("github_passed_run_no_success_without_its_required_checks", func(t *testing.T) {
		r, g := testerGitHubStaging(t, "success")
		r.b.Modes[stagingRepo] = mergebot.ModeLand
		for range 3 {
			r.step(t)
		}
		if s := r.first(t); s.Tester != mergebot.TesterGitHub || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
			t.Fatalf("staging = %+v; want the staging GitHub run 100 tested; logs=%s", s, r.logs.String())
		}
		if failure := landingFailure(t, r); !strings.Contains(failure, "did not pass at the staging commit") {
			t.Fatalf("landing failure = %q; want the required check that did not pass at the staging commit; logs=%s", failure, r.logs.String())
		}
		if len(g.merges()) != 0 || hasPostRuleSuccess(g) || g.main != "base" {
			t.Fatalf("a GitHub pass with no required check at its staging commit wrote %v", g.calls)
		}
	})

	t.Run("build_unrelated_failure_posts", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		postRuleTarget(t, r, 2)
		staging := finishPostRuleBuild(t, r, finish, testerBuildFailure("//z:z_test", "z/z.go"))
		result, _ := testerBuildResult(t, r, records, staging, "failed", "//z:z_test")
		deliverPostRuleReports(t, r, staging, result, records)
		deliverPostRuleRun(t, r, staging, 2, records)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	})

	t.Run("build_retry_repairs_required_check", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		repaired := mergebot.GroupTargetCheck{ID: postRuleCheckID, Target: testerReachedTarget, Test: postRuleTestCase}
		kept := mergebot.GroupTargetCheck{ID: "c-confirmation", Target: testerUnrelatedTarget, Test: postRuleTestCase}
		postRuleIssue(t, r, 2, mergebot.IssueResults{
			Read: true, Failing: []string{kept.ID, repaired.ID}, GroupTargets: []mergebot.GroupTargetCheck{kept, repaired},
		})
		r.b.GroupTargets = r.s.GroupTargetReports
		lease := r.b.WindowLease
		r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
		r.step(t)
		first := r.first(t)
		finish(first, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		second := requireSecondRun(t, r, first, testerReachedTarget)
		finish(second, nil)
		r.step(t)
		r.b.WindowLease = lease
		deliverPostRuleRun(t, r, second, first.Pushes[0].N, records)
		r.step(t)
		requireNoTesterGitHubWrites(t, g)
		requirePostRuleWaiting(t, r, first)
		deliverPostRuleRun(t, r, second, second.Pushes[1].N, records)
		for _, want := range []struct {
			push             int
			check            mergebot.GroupTargetCheck
			selected, passed bool
		}{
			{first.Pushes[0].N, repaired, true, false},
			{first.Pushes[0].N, kept, true, true},
			{second.Pushes[1].N, repaired, true, true},
			{second.Pushes[1].N, kept, false, false},
		} {
			evidence, err := r.s.GroupTargetReports(t.Context(), second, want.push)
			if err != nil || evidence == nil {
				t.Fatalf("push %d's target reports = %v, %v; want an accepted batch", want.push, evidence, err)
			}
			if selected, passed := evidence.Proves(2, "head-2", want.check); selected != want.selected || passed != want.passed {
				t.Fatalf("push %d proves %s: selected %t, passed %t; want %t, %t", want.push, want.check.ID, selected, passed, want.selected, want.passed)
			}
		}
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingPassed)
	})

	t.Run("build_base_match_reached_posts", func(t *testing.T) {
		r, g, records, finish := testerBuildStaging(t)
		failure := testerBuildFailure("//pkg:x_test", "pkg/x.go")
		base := recordTesterBuildBase(t, r, failure)
		staging := finishPostRuleBuild(t, r, finish, failure)
		_, events := testerBuildResult(t, r, records, staging, "failed", "//pkg:x_test")
		requireTesterBuildBase(t, events, base)
		r.landSteps(t, g, 4)
		requireBuildTesterLanding(t, r, g, mergebot.StagingLands)
	})

	t.Run("build_lost_run_no_post", func(t *testing.T) {
		r, g, records, _ := testerBuildStaging(t)
		r.step(t)
		staging := r.first(t)
		events, err := r.s.BuildEvents(t.Context(), stagingRepo, staging.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(events, func(event mergebot.BuildEvent) bool {
			return event.Kind == mergebot.BuildJobCreated
		})
		if i < 0 {
			t.Fatalf("no plan job was created: %+v", events)
		}
		job := events[i]
		if err := r.b.BuildTester.Manager.DeleteJob(t.Context(), job.Name, job.UID); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		result := requirePostRuleNoBuildResult(t, r, g, staging, records)
		if !strings.Contains(result.Reason, "the manager holds no Job with its run token") || result.MissingTestOutput != "" {
			t.Fatalf("result = %+v; want an unknown run after the manager lost its plan Job", result)
		}
	})

	t.Run("build_missing_output_check_no_post", func(t *testing.T) {
		r, g, records, _ := testerBuildStaging(t)
		postRuleIssue(t, r, 2, mergebot.IssueResults{
			Read: true, Failing: []string{"c-exact"},
			GroupTargets: []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:x_test"}},
		})
		r.b.GroupTargets = r.s.GroupTargetReports
		tester, finish := mergebot.NewBuildLandingRigWithoutTestOutputForTest(t, r.s, "//pkg:x_test", "testlogs/pkg/x_test/test.xml")
		publish := tester.PublishTargetReports
		tester.PublishTargetReports = func(ctx context.Context, repo, run, commit string, body []byte) error {
			records.targetReports[run] = slices.Clone(body)
			return publish(ctx, repo, run, commit, body)
		}
		r.b.BuildTester = tester
		r.step(t)
		staging := r.first(t)
		finish(staging, nil)
		r.step(t)
		result := requirePostRuleNoBuildResult(t, r, g, staging, records)
		if result.MissingTestOutput != "//pkg:x_test" || result.Reason != "missing test output for //pkg:x_test" {
			t.Fatalf("result = %+v; want target-specific loss of JUnit output for //pkg:x_test", result)
		}
	})
}

func wirePostRuleGate(t *testing.T, r *stagingRig, g *landingGitHub, markdown string) (head, artifact string) {
	t.Helper()
	const issue, project, branch, number = "TEST-2", "TEST", "branch-2", 2
	head = strings.Repeat("2", 40)
	pr := &r.readiness.Snapshot.PullRequests[1]
	pr.Head, pr.FactsHead, pr.ChecksHead, pr.HeadRef, pr.StoredHeadRef = head, head, head, branch, branch
	pr.GitHubReadiness.Head = head
	pr.GitHubReadiness.HeadChecks.Commit = head
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, issue
	r.readiness.Evaluation.Admissions[1].Head = head
	r.group.Members[1].Head, r.group.Members[1].Rank = head, pr.Rank
	g.pulls[number].head = head
	r.recordGroup(t)

	ctx := t.Context()
	if _, err := r.p.Exec(ctx, `insert into projects (key,name,default_assignee,visibility,owner) values('TEST','Test','alice','public','alice');
		insert into issues (key,project_key,number,title,status,repo,created_by,rank)
		values ('TEST-2','TEST',2,'A tested change','todo','acme/widgets','{"kind":"user","id":"alice"}','U')`); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
		Repo: stagingRepo, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: "main", State: "open",
		IssueKey: new(issue), AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, r.p, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutOwnAcceptance(ctx, tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: issue, Task: new("build"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new(workflowstore.RoleAcceptance), Generation: new(int64(1)),
			StartedAt: new(botPassAt), EndedAt: new(botPassAt), Result: new(workflowstore.ResultPassed), EndCommit: &head,
			PullRequest: &workflowstore.StepPullRequest{Repo: stagingRepo, Number: number},
		}, actor, botPassAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	database := &store.Store{Pool: r.p}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	tx, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	verification, _, err := docs.CreateDocument(joined, documents, docs.NewArtifact{
		Project: new(project), IssueKey: new(issue), RefPrefix: issue, Slug: "verification-md", Name: "verification.md",
		Role: new(model.ArtifactRoleVerification), CreatedBy: actor,
	}, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatal(err)
	}
	r.b.Results = apidelivery.NewGateReader(core.Deps{Store: database, Docs: documents, Attributor: delivery.NewAttributor()}, nil).ResultsAt
	r.b.GroupTargets = r.s.GroupTargetReports
	return head, verification.ID
}

func postRuleIssue(t *testing.T, r *stagingRig, number int, results mergebot.IssueResults) {
	t.Helper()
	issue := fmt.Sprintf("TEST-%d", number)
	publishOpenGate(t, r, issue)
	results.AcceptanceRequired, results.AcceptancePassed = true, true
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		if pr.Number == number {
			pr.Rank.HasIssue = true
			pr.Rank.IssueKey = issue
		}
	}
	r.b.Results = func(_ context.Context, _, _, _, _ string, got int) (mergebot.IssueResults, error) {
		if got == number {
			return results, nil
		}
		return mergebot.IssueResults{Read: true}, nil
	}
}

func postRuleTarget(t *testing.T, r *stagingRig, number int) {
	t.Helper()
	postRuleIssue(t, r, number, mergebot.IssueResults{
		Read: true, Failing: []string{postRuleCheckID},
		GroupTargets: []mergebot.GroupTargetCheck{{ID: postRuleCheckID, Target: "//pkg:x_test", Test: postRuleTestCase}},
	})
	r.b.GroupTargets = r.s.GroupTargetReports
}

func finishPostRuleBuild(t *testing.T, r *stagingRig, finish func(mergebot.Staging, *mergebot.FailedTargetsFile), failed *mergebot.FailedTargetsFile) mergebot.Staging {
	t.Helper()
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	defer func() { r.b.WindowLease = lease }()
	r.step(t)
	staging := r.first(t)
	finish(staging, failed)
	r.step(t)
	if got := r.first(t); failed != nil && got.Verdict == "" {
		finishSecondRun(t, r, finish, staging, failed)
		r.step(t)
	}
	if got := r.first(t); got.Verdict != mergebot.StagingPassed && got.Verdict != mergebot.StagingLands {
		t.Fatalf("build staging = %+v; want accepted evidence ready for the posting rule; logs=%s", got, r.logs.String())
	}
	return staging
}

func storePostRuleReports(t *testing.T, r *stagingRig, staging mergebot.Staging, push int, digest string, body []byte) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_target_report_chunks
		(repo, commit_sha, staging, push, digest, chunk_index, chunk_count, data) values ($1,$2,$3,$4,$5,0,1,$6)`,
		staging.Repo, staging.SHA, staging.ID, push, digest, body); err != nil {
		t.Fatal(err)
	}
}

func deliverPostRuleReports(t *testing.T, r *stagingRig, staging mergebot.Staging, result mergebot.BuildEvent, records *testerMainFailureStore) {
	t.Helper()
	run := fmt.Sprintf("%s/%d", staging.ID, result.Push)
	storePostRuleReports(t, r, staging, result.Push, result.TargetReportsDigest, records.targetReports[run])
}

func deliverPostRuleRun(t *testing.T, r *stagingRig, staging mergebot.Staging, push int, records *testerMainFailureStore) {
	t.Helper()
	events, err := r.s.BuildEvents(t.Context(), staging.Repo, staging.ID, push)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildResult })
	if i < 0 || events[i].TargetReportsDigest == "" {
		t.Fatalf("push %d of staging %s has no result with target reports: %+v", push, staging.ID, events)
	}
	deliverPostRuleReports(t, r, staging, events[i], records)
}

func postRuleBatch(t *testing.T, staging mergebot.Staging, result mergebot.BuildEvent, records *testerMainFailureStore) mergebot.BuildTargetReportBatch {
	t.Helper()
	var batch mergebot.BuildTargetReportBatch
	run := fmt.Sprintf("%s/%d", staging.ID, result.Push)
	if err := json.Unmarshal(records.targetReports[run], &batch); err != nil {
		t.Fatal(err)
	}
	return batch
}

type postRuleBuildJournal struct {
	mergebot.BuildJournal
	digest string
}

func (j *postRuleBuildJournal) AppendBuildEvent(ctx context.Context, event mergebot.BuildEvent) error {
	if event.Kind == mergebot.BuildResult && event.TargetReportsDigest != "" {
		event.TargetReportsDigest = j.digest
	}
	return j.BuildJournal.AppendBuildEvent(ctx, event)
}

func plantPostRuleReports(t *testing.T, r *stagingRig, alter func(*mergebot.BuildTargetReportBatch)) {
	t.Helper()
	tester := r.b.BuildTester
	journal := &postRuleBuildJournal{BuildJournal: tester.Journal}
	tester.Journal = journal
	tester.PublishTargetReports = func(_ context.Context, repo, run, commit string, body []byte) error {
		staging := r.first(t)
		push := staging.Pushes[0].N
		if wantRun := fmt.Sprintf("%s/%d", staging.ID, push); repo != staging.Repo || run != wantRun || commit != staging.SHA {
			t.Fatalf("publication = %s %s %s; want %s %s at %s", repo, run, commit, staging.Repo, wantRun, staging.SHA)
		}
		var batch mergebot.BuildTargetReportBatch
		if err := json.Unmarshal(body, &batch); err != nil {
			return err
		}
		alter(&batch)
		data, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		journal.digest = fmt.Sprintf("%x", sha256.Sum256(data))
		storePostRuleReports(t, r, staging, push, journal.digest, data)
		return nil
	}
}

func markBuildStaging(t *testing.T, r *stagingRig, id uuid.UUID) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `with s as (update merge_bot_stagings set tester='build' where repo=$1 and id=$2 returning repo,id)
		update merge_bot_staging_pushes p set ref=replace(p.ref,'automation/merge-bot/','automation/merge-bot-build/') from s where p.repo=s.repo and p.staging=s.id`, stagingRepo, id); err != nil {
		t.Fatal(err)
	}
}

func previousPostRuleStaging(t *testing.T, r *stagingRig, staging mergebot.Staging) mergebot.Staging {
	t.Helper()
	other := staging
	other.ID = uuid.Must(uuid.NewV7())
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings
		(repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,started_mode,ended_mode,verdict,tester)
		select repo,$3,$3,base_sha,members,sha,tree,commits,now()-interval '2 days',now()-interval '1 day','land','land','passed','build'
		from merge_bot_stagings where repo=$1 and id=$2`, staging.Repo, staging.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
		values ($1,$2,1,$3,'first',now()-interval '2 days')`, other.Repo, other.ID, "automation/merge-bot-build/"+other.ID.String()+"/1"); err != nil {
		t.Fatal(err)
	}
	return other
}

func rejectedPostRuleCase(t *testing.T, number int, setup func(*stagingRig)) (*stagingRig, *landingGitHub, mergebot.Staging) {
	t.Helper()
	r, g, records, finish := testerBuildStaging(t)
	postRuleIssue(t, r, number, mergebot.IssueResults{
		Read: true, Failing: []string{"c-exact"},
		GroupTargets: []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:x_test", Test: "fixture.WorkerTest.TestNeverReported"}},
	})
	r.b.GroupTargets = r.s.GroupTargetReports
	setup(r)
	staging := finishPostRuleBuild(t, r, finish, nil)
	result, _ := testerBuildResult(t, r, records, staging, "passed", "")
	deliverPostRuleReports(t, r, staging, result, records)
	r.step(t)
	return r, g, staging
}

func hasPostRuleSuccess(g *landingGitHub) bool {
	return slices.ContainsFunc(g.posts(), func(post string) bool { return strings.HasSuffix(post, " success") })
}

func requirePostRuleRefusal(t *testing.T, r *stagingRig, g *landingGitHub, staging mergebot.Staging, number int) {
	t.Helper()
	if len(g.merges()) != 0 || hasPostRuleSuccess(g) || g.main != "base" {
		t.Fatalf("merge-bot granted authority from a rejected staging: %v", g.calls)
	}
	got := departures(t, r, staging.ID)
	if d := got[number]; len(got) != 1 || d.reason != "own_failure" || d.test != "c-exact" {
		t.Fatalf("departures = %+v; want one own_failure for #%d naming c-exact; logs=%s", got, number, r.logs.String())
	}
}

func githubMergeRows(t *testing.T, r *stagingRig, staging mergebot.Staging) []mergebot.MergeAction {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), staging.Repo, staging.ID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func requirePostRuleWaiting(t *testing.T, r *stagingRig, staging mergebot.Staging) {
	t.Helper()
	got := r.first(t)
	if got.ID != staging.ID || got.Verdict != mergebot.StagingPassed || !got.EndedAt.IsZero() ||
		len(githubMergeRows(t, r, staging)) != 0 || len(departures(t, r, staging.ID)) != 0 {
		t.Fatalf("staging = %+v; want it to await valid evidence with no merge journal or departure", got)
	}
}

func requirePostRuleNoBuildResult(t *testing.T, r *stagingRig, g *landingGitHub, staging mergebot.Staging, records *testerMainFailureStore) mergebot.BuildEvent {
	t.Helper()
	if len(records.targetReports) != 0 {
		t.Fatalf("build with no result published target reports for %v", slices.Sorted(maps.Keys(records.targetReports)))
	}
	requireNoTesterGitHubWrites(t, g)
	if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != "runs_again" ||
		!slices.Equal(stagedNumbers(got), []int{1, 2, 3, 4}) || len(departures(t, r, staging.ID)) != 0 {
		t.Fatalf("staging = %+v; want the same group to retry a lost result; logs=%s", got, r.logs.String())
	}
	events, err := r.s.BuildEvents(t.Context(), staging.Repo, staging.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var results []mergebot.BuildEvent
	for _, event := range events {
		if event.Kind == mergebot.BuildResult {
			results = append(results, event)
		}
	}
	if len(results) != 1 || results[0].Result != "none" || results[0].TargetReportsDigest != "" {
		t.Fatalf("build results = %+v; want exactly one no-result receipt", results)
	}
	return results[0]
}

func TestResumedLandingBindsThePreviouslyProvedTargetChecks(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "same checks"
		if changed {
			name = "edited selector"
		}
		t.Run(name, func(t *testing.T) {
			r, github, _ := newIssueLandingRig(t, 3)
			staging := r.first(t)
			markBuildStaging(t, r, staging.ID)
			testCase := "TestSpec"
			resultsAt := r.b.Results
			r.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				results, err := resultsAt(ctx, issue, head, repo, base, number)
				if number == 2 {
					results.Failing = append(results.Failing, "c-exact")
					results.GroupTargets = []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:test", Test: testCase}}
				}
				return results, err
			}
			proofReads := 0
			r.b.GroupTargets = func(context.Context, mergebot.Staging, int) (mergebot.GroupTargetEvidence, error) {
				proofReads++
				return landingTargetProof(true), nil
			}
			github.lose[1] = true
			r.step(t)
			if got := github.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || proofReads != 1 {
				t.Fatalf("setup merged %v and read proof %d times; want only #1 and one read", got, proofReads)
			}
			if changed {
				testCase = "TestNotInTheAcceptedRun"
			}
			r.landSteps(t, github, 2)
			if changed {
				if got := github.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) ||
					slices.Contains(github.posts(), "post #2 head-2 success") || landingFailure(t, r) == "" {
					t.Fatalf("landing used an edited check: merges=%v posts=%v failure=%q", got, github.posts(), landingFailure(t, r))
				}
			} else if !landed(t, r) || len(github.merges()) != 3 {
				t.Fatalf("landing did not resume with the original checks: merges=%v failure=%q", github.merges(), landingFailure(t, r))
			}
			if proofReads != 1 {
				t.Fatalf("read the report %d times; want one before the first merge", proofReads)
			}
		})
	}
}

type mainFailureDocument struct {
	documents *docs.Service
	id        string
}

func (d mainFailureDocument) text(t *testing.T) string {
	t.Helper()
	text, err := d.documents.Text(t.Context(), d.id)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func newMainFailureDocument(t *testing.T, r *stagingRig, owner string, lastPackageCommit func(context.Context, string, string, string) (string, error)) (mainFailureDocument, func(context.Context, string, mergebot.MainFailureBatch, map[string]string) error) {
	t.Helper()
	ctx := t.Context()
	const issue = "TEST-90"
	if _, err := r.p.Exec(ctx, `insert into projects (key,name,default_assignee,visibility,owner) values('TEST','Test','alice','public','alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(ctx, `insert into issues (key,project_key,number,title,status,repo,created_by,rank,assignee)
		values ('TEST-90','TEST',90,'Failures of main','todo','acme/widgets','{"kind":"user","id":"alice"}','U',$1)`, owner); err != nil {
		t.Fatal(err)
	}
	database := &store.Store{Pool: r.p}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	tx, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	created, _, err := docs.CreateDocument(joined, documents, docs.NewArtifact{
		Project: new("TEST"), IssueKey: new(issue), RefPrefix: issue, Slug: "main-failures-md", Name: "main-failures.md",
		CreatedBy: model.Actor{Kind: "user", ID: "alice"},
	}, "# Failures of main\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := documents.SettleIssueDocuments(ctx, issue); err != nil {
		t.Fatal(err)
	}
	teller := apidelivery.NewMergeBotTeller(core.Deps{Store: database, Docs: documents, Events: events.NewBroker()})
	return mainFailureDocument{documents: documents, id: created.ID}, teller.MainFailureWriter(created.ID, lastPackageCommit)
}
