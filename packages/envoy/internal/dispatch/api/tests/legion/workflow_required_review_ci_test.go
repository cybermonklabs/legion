//go:build testhooks

package legion_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestDirectReviewReadsKnownRequiredChecksBeforeCIIsObserved(t *testing.T) {
	for _, tc := range []struct {
		name            string
		required        string
		readiness       string
		decision        report.TaskDecision
		approvalMissing bool
		mergeBeforeCI   bool
		mergeRollup     bool
	}{
		{name: "known empty requirements", required: `[]`, readiness: report.GitHubReadinessYes, decision: report.TaskPass},
		{name: "known required check with an empty rollup", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting},
		{name: "GitHub approval is required", required: `["ci-ok"]`, readiness: report.GitHubReadinessNo, decision: report.TaskWaiting, approvalMissing: true},
		{name: "pull merged before its required check ended", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting, mergeBeforeCI: true},
		{name: "merged head learns completion only from the rollup", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting, mergeBeforeCI: true, mergeRollup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newJoinedInputRig(t)
			const number = 70
			head := r.Commit(t, r.base, "Change proposed for review", map[string]string{"work.txt": "work\n"})
			r.Open(t, number, "authored-work", head)
			r.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			r.Run(t, "work", "session-required-ci-work", head, number, "{}")
			apitest.SeedExec(t, r.Database, "watch the pull's repository", `
				insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, mergewindowtest.Repo)
			apitest.SeedExec(t, r.Database, "record the protected base as current", `
				insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, 'main', $2, now())
				on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`, mergewindowtest.Repo, r.base)
			reviewState := "NONE"
			if tc.approvalMissing {
				reviewState = "REVIEW_REQUIRED"
			}
			apitest.SeedExec(t, r.Database, "observe effective policy and an empty rollup at the pull's current head", `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
				    'conflict', 'MERGEABLE', 'review', $8::text, 'open_review_requests', 0, 'non_candidate', $9::boolean,
				    'read_at', clock_timestamp(), 'repository_id', $5::bigint, 'pull_id', $6::bigint,
				    'rules', jsonb_build_object('ref', 'main', 'required', $7::jsonb, 'checks', jsonb_build_object('read', true),
				        'reviews', jsonb_build_object('approvals', 0), 'policy_at', (select max(recorded_at) from merge_window_readiness_policy_fences where repo = $1)),
				    'head_checks', jsonb_build_object('commit', $3::text, 'contexts', '[]'::jsonb)))
				on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
				mergewindowtest.Repo, number, head, r.base, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(number), tc.required, reviewState, tc.approvalMissing)
			if tc.readiness == report.GitHubReadinessYes {
				writePullID := func(pullID int64) {
					t.Helper()
					apitest.SeedExec(t, r.Database, "record the identity returned with the readiness observation", `
						update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{pull_id}', to_jsonb($3::bigint))
						where repo = $1 and number = $2`, mergewindowtest.Repo, number, pullID)
				}
				original := mergewindowtest.PullRequestID(number)
				for _, observed := range []int64{0, original + 1} {
					writePullID(observed)
					workflow := r.Workflow(t)
					pull := workflow.Pull(mergewindowtest.Repo, number)
					if pull == nil || pull.PullID != original || pull.GitHubReadiness == nil ||
						pull.GitHubReadiness.State != report.GitHubReadinessUnknown {
						t.Errorf("readiness claimed by pull ID %d settled the original pull %d: %+v", observed, original, pull)
					}
				}
				writePullID(original)
			}
			workflow := r.Workflow(t)
			pull := workflow.Pull(mergewindowtest.Repo, number)
			if pull == nil || pull.GitHubReadiness == nil || pull.GitHubReadiness.Head != head || pull.GitHubReadiness.State != tc.readiness {
				t.Fatalf("the configured rule has no exact protected pull read: %+v", pull)
			}
			if evidence, err := core.ReadReviewCIEvidence(t.Context(), r.Database.Pool, mergewindowtest.Repo, head); err != nil || evidence.Known {
				t.Fatalf("CI must have no event observation while the protected policy is already known: %+v, %v", evidence, err)
			}
			review := r.Run(t, "review", "session-required-ci-review", head, number, "{}")
			got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
			if got.Decision != tc.decision || got.PassStands != (tc.decision == report.TaskPass) {
				t.Fatalf("the direct review decision is %q with checks %+v, want %q", got.Decision, got.ReviewChecks, tc.decision)
			}
			if tc.decision == report.TaskPass {
				return
			}
			if len(got.ReviewChecks) != 1 || got.ReviewChecks[0].Number != number || got.ReviewChecks[0].Head != head ||
				got.ReviewChecks[0].Reason != "checks_unread" || !slices.Equal(got.ReviewChecks[0].Checks, []string{"ci-ok"}) {
				t.Fatalf("the review did not name the missing required check at the bound head: %+v", got.ReviewChecks)
			}

			settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			settle := func() {
				t.Helper()
				for round := range 5 {
					more, err := apiDelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
					if err != nil {
						t.Fatalf("settle reviewer CI in round %d: %v", round+1, err)
					}
					if !more {
						return
					}
				}
				t.Fatal("the review still owed a check-state read after five rounds")
			}
			if tc.mergeBeforeCI {
				merge := r.Commit(t, head, "Merge the reviewed change", map[string]string{"merged.txt": "merged\n"})
				r.writeFact(t, number, "authored-work", head, "merged", merge)
				apitest.SeedExec(t, r.Database, "advance the base to the merge", `
					update workflow_task_readiness_base_tips set sha = $2, observed_at = clock_timestamp()
					where repo = $1 and base_ref = 'main'`, mergewindowtest.Repo, merge)
				workflow := r.Workflow(t)
				pull := workflow.Pull(mergewindowtest.Repo, number)
				if pull == nil || pull.State != "merged" || pull.Head != head {
					t.Fatalf("the pull must be merged at the reviewed head: %+v", pull)
				}
			}
			if tc.approvalMissing {
				apitest.SeedExec(t, r.Database, "observe the required check ending in the GitHub rollup", `
					update pull_request_window_facts
					set github_readiness = jsonb_set(github_readiness, '{head_checks,contexts}',
					    '[{"name":"ci-ok","run":9511,"state":"COMPLETED"}]'::jsonb)
					where repo = $1 and number = $2`, mergewindowtest.Repo, number)
				settle()
				got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
				if got.Decision != report.TaskPass || !got.PassStands || got.Report == nil || got.Report.ID != review.ID {
					t.Fatalf("the GitHub rollup did not settle the original review: decision %q, checks %+v", got.Decision, got.ReviewChecks)
				}
				return
			}
			ci := cieventstest.New(t, r.Database.Pool)
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "unrelated", ID: 9501, SuiteID: 9500, Conclusion: "success"})
			if tc.mergeRollup {
				ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, AppID: 42, Status: "in_progress"})
			}
			settle()
			if held := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run); held.Decision != report.TaskWaiting || held.PassStands {
				t.Fatalf("an unrelated success satisfied the known required check: decision %q, checks %+v", held.Decision, held.ReviewChecks)
			}
			if tc.mergeRollup {
				apitest.SeedExec(t, r.Database, "read the completed run at the merged pull's reviewed head", `
					update pull_request_window_facts
					set github_readiness = jsonb_set(github_readiness, '{head_checks,contexts}',
					    '[{"name":"ci-ok","app":42,"run":9511,"state":"COMPLETED"}]'::jsonb)
					where repo = $1 and number = $2`, mergewindowtest.Repo, number)
			} else {
				ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, Conclusion: "success"})
			}
			settle()
			settled := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
			if settled.Decision != report.TaskPass || !settled.PassStands || settled.Report == nil || settled.Report.ID != review.ID {
				t.Fatalf("the required CI did not settle the original reviewer receipt: %+v", settled)
			}
		})
	}
}
