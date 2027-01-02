//go:build testhooks

package legion_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestDirectReviewReadsKnownRequiredChecksBeforeCIIsObserved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		required        string
		readiness       string
		decision        report.TaskDecision
		approvalMissing bool
		mergeBeforeCI   bool
		runsAtTheMerge  bool
	}{
		{name: "known empty requirements", required: `[]`, readiness: report.GitHubReadinessYes, decision: report.TaskPass},
		{name: "known required check that CI never ran", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting},
		{name: "GitHub approval is required", required: `["ci-ok"]`, readiness: report.GitHubReadinessNo, decision: report.TaskWaiting, approvalMissing: true},
		{name: "pull merged before its required check ended", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting, mergeBeforeCI: true},
		{name: "required check still runs when the pull merges", required: `["ci-ok"]`, readiness: report.GitHubReadinessUnknown, decision: report.TaskWaiting, mergeBeforeCI: true, runsAtTheMerge: true},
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
			apitest.SeedExec(t, r.Database, "observe effective policy at the pull's current head", `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
				    'conflict', 'MERGEABLE', 'review', $8::text, 'open_review_requests', 0, 'non_candidate', $9::boolean,
				    'read_at', clock_timestamp(), 'repository_id', $5::bigint, 'pull_id', $6::bigint,
				    'rules', jsonb_build_object('ref', 'main', 'required', $7::jsonb, 'checks', jsonb_build_object('read', true),
				        'reviews', jsonb_build_object('approvals', 0))))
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
			ci := cieventstest.New(t, r.Database.Pool)
			if tc.approvalMissing {
				ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, Conclusion: "success"})
				settle()
				got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
				if got.Decision != report.TaskPass || !got.PassStands || got.Report == nil || got.Report.ID != review.ID {
					t.Fatalf("the ended check did not settle the original review: decision %q, checks %+v", got.Decision, got.ReviewChecks)
				}
				return
			}
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "unrelated", ID: 9501, SuiteID: 9500, Conclusion: "success"})
			var requiredApp int64
			if tc.runsAtTheMerge {
				requiredApp = 42
				ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, AppID: requiredApp, Status: "in_progress"})
			}
			settle()
			if held := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run); held.Decision != report.TaskWaiting || held.PassStands {
				t.Fatalf("an unrelated success satisfied the known required check: decision %q, checks %+v", held.Decision, held.ReviewChecks)
			}
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, AppID: requiredApp, Conclusion: "success"})
			settle()
			settled := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
			if settled.Decision != report.TaskPass || !settled.PassStands || settled.Report == nil || settled.Report.ID != review.ID {
				t.Fatalf("the required CI did not settle the original reviewer receipt: %+v", settled)
			}
		})
	}
}

// TestAPassedReviewStartsItsNextStepFromTheCIRecord: the step after a review waits while the record
// says that the required check runs, and starts once the record says that it ended. The stored
// readiness of GitHub holds no head_checks at any time.
func TestAPassedReviewStartsItsNextStepFromTheCIRecord(t *testing.T) {
	t.Parallel()
	r := newJoinedInputRig(t)
	const repo, number = mergewindowtest.Repo, 70
	head := r.Commit(t, r.base, "Change proposed for review", map[string]string{"work.txt": "work\n"})
	r.Open(t, number, "authored-work", head)
	r.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	r.Run(t, "work", "session-next-step-work", head, number, "{}")
	apitest.SeedExec(t, r.Database, "watch the pull's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, repo)
	apitest.SeedExec(t, r.Database, "record the protected base as current", `
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, 'main', $2, now())
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`, repo, r.base)
	apitest.SeedExec(t, r.Database, "observe a pull that only its required check holds", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
		    'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0, 'read_at', clock_timestamp(),
		    'repository_id', $5::bigint, 'pull_id', $6::bigint,
		    'rules', jsonb_build_object('ref', 'main', 'required', '["ci-ok"]'::jsonb, 'checks', jsonb_build_object('read', true),
		        'reviews', jsonb_build_object('approvals', 0))))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		repo, number, head, r.base, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(number))
	ci := cieventstest.New(t, r.Database.Pool)
	required := cieventstest.Run{Repo: repo, SHA: head, Name: "ci-ok", ID: 9511, SuiteID: 9510, AppID: 42, Status: "in_progress"}
	ci.Runs(required)
	review := r.Run(t, "review", "session-next-step-review", head, number, "{}")
	nextStep := func(stage string, decision report.TaskDecision, readiness string, ready bool) {
		t.Helper()
		workflow := r.Workflow(t)
		if got := apitest.TaskAttemptIn(t, workflow, review.Run); got.Decision != decision {
			t.Errorf("%s: the review is %q with checks %+v, want %q", stage, got.Decision, got.ReviewChecks, decision)
		}
		if pull := workflow.Pull(repo, number); pull == nil || pull.GitHubReadiness == nil || pull.GitHubReadiness.State != readiness {
			t.Errorf("%s: the pull reads %+v, want GitHub readiness %s", stage, pull, readiness)
		}
		if slot := apitest.TaskSlotIn(t, workflow, "accept"); slot.Ready != ready {
			t.Errorf("%s: the next step is ready: %t, want %t", stage, slot.Ready, ready)
		}
	}
	nextStep("while the required check runs", report.TaskWaiting, report.GitHubReadinessUnknown, false)

	required.Status, required.Conclusion = "completed", "success"
	ci.Runs(required)
	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for more, round := true, 1; more; round++ {
		if round > 5 {
			t.Fatal("the issue still owed a check-state read after five rounds")
		}
		var err error
		if more, err = apiDelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key); err != nil {
			t.Fatalf("settle round %d: %v", round, err)
		}
	}
	nextStep("once the required check ended", report.TaskPass, report.GitHubReadinessYes, true)
	var stored bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select github_readiness ? 'head_checks' from pull_request_window_facts
		where repo = $1 and number = $2`, repo, number).Scan(&stored); err != nil || stored {
		t.Errorf("the stored readiness holds head_checks: %t, %v", stored, err)
	}
}
