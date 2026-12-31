//go:build testhooks

package legion_test

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestDirectReviewReadsKnownRequiredChecksBeforeCIIsObserved(t *testing.T) {
	for _, tc := range []struct {
		name      string
		required  string
		readiness string
		decision  report.TaskDecision
	}{
		{"known empty requirements", `[]`, report.GitHubReadinessYes, report.TaskPass},
		{"known required check with an empty rollup", `["ci-ok"]`, report.GitHubReadinessUnknown, report.TaskWaiting},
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
			apitest.SeedExec(t, r.Database, "observe effective policy and an empty rollup at the pull's current head", `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
				    'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0,
				    'read_at', clock_timestamp(), 'repository_id', $5::bigint, 'pull_id', $6::bigint,
				    'rules', jsonb_build_object('ref', 'main', 'required', $7::jsonb, 'checks', jsonb_build_object('read', true),
				        'reviews', jsonb_build_object('approvals', 0), 'policy_at', (select max(recorded_at) from merge_window_readiness_policy_fences where repo = $1)),
				    'head_checks', jsonb_build_object('commit', $3::text, 'contexts', '[]'::jsonb)))
				on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
				mergewindowtest.Repo, number, head, r.base, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(number), tc.required)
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
		})
	}
}
