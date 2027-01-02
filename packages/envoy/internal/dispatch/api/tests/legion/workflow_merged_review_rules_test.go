//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/roundtrip"
)

func TestMergedReviewSettlesFromRollupAfterRulesetEdit(t *testing.T) {
	t.Parallel()
	t.Run("reviewer", func(t *testing.T) { testMergedReviewSettlesFromRollup(t, "") })
	t.Run("recorded implementation attester with its own pull", func(t *testing.T) { testMergedReviewSettlesFromRollup(t, "review") })
	t.Run("attester with recorded implementation role", func(t *testing.T) { testMergedReviewSettlesFromRollup(t, "implementation") })
}

func testMergedReviewSettlesFromRollup(t *testing.T, roleType string) {
	ownPull := roleType != ""
	r := newJoinedInputRig(t)
	ctx := t.Context()
	const repo, number = mergewindowtest.Repo, 70
	head := r.Commit(t, r.base, "Change proposed for review", map[string]string{"work.txt": "work\n"})
	r.Open(t, number, "authored-work", head)
	inputPull := number
	check := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	if ownPull {
		inputPull++
		r.Open(t, inputPull, "checked-input", head)
		check["role"], check["type"], check["merges"] = "repo-implementation", "implementation", true
		check["repository"], check["pull_request"] = repo, number
	}
	r.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false}, check)
	r.Run(t, "work", "rules-edit-work", head, inputPull, "{}")
	apitest.SeedExec(t, r.Database, "watch the pull's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, repo)
	apitest.SeedExec(t, r.Database, "record the protected base as current", `
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, 'main', $2, now())
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`, repo, r.base)
	apitest.SeedExec(t, r.Database, "observe the required check while it is still running", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
		    'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0, 'read_at', clock_timestamp(),
		    'repository_id', $5::bigint, 'pull_id', $6::bigint,
		    'rules', jsonb_build_object('ref', 'main', 'required', '["ci-ok"]'::jsonb, 'checks', jsonb_build_object('read', true),
		        'reviews', jsonb_build_object('approvals', 0), 'read_at', clock_timestamp()),
		    'head_checks', jsonb_build_object('commit', $3::text, 'contexts',
		        '[{"name":"ci-ok","run":9511,"app":42,"state":"IN_PROGRESS"}]'::jsonb)))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		repo, number, head, r.base, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(number))

	var review report.Receipt
	if ownPull {
		run := r.Take(t, "review", r.Team)
		worker, binding := r.Worker(t, "rules-edit-review"), uuid.NewString()
		apitest.WantStatus(t, "confirm the implementation attester as review", r.Call(t, http.MethodPut,
			"/runs/"+run+"/launches/1"+apitest.DurableReportBind, r.Daemon, report.Binding{
				TeamRun: r.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, RoleType: roleType,
				Repository: repo, PullRequest: number, Revision: head, ReadinessRevision: r.LaunchRevision(t, run),
			}), http.StatusOK)
		review = r.ReportFor(t, run, binding, worker, report.Facts{
			Summary: "Checked the input and published the output", Commit: head, Verdict: "pass",
			PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: mergewindowtest.RepositoryID,
				PullID: mergewindowtest.PullRequestID(number)},
		})
	} else {
		review = r.Run(t, "review", "rules-edit-review", head, number, "{}")
	}
	assertDecision := func(stage string, want report.TaskDecision) {
		t.Helper()
		got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
		t.Logf("%s: decision=%s pass_stands=%t", stage, got.Decision, got.PassStands)
		if got.Decision != want || got.PassStands != (want == report.TaskPass) || got.Report == nil || got.Report.ID != review.ID {
			t.Errorf("%s: decision=%s pass_stands=%t checks=%+v, want %s on the original receipt", stage, got.Decision, got.PassStands, got.ReviewChecks, want)
		}
	}
	assertDecision("before the merge, check running", report.TaskWaiting)
	merge := r.Commit(t, head, "Merge the reviewed change", map[string]string{"merged.txt": "merged\n"})
	r.writeFact(t, number, "authored-work", head, "merged", merge)
	apitest.SeedExec(t, r.Database, "advance the base to the merge", `
		update workflow_task_readiness_base_tips set sha = $2, observed_at = clock_timestamp()
		where repo = $1 and base_ref = 'main'`, repo, merge)
	apitest.SeedExec(t, r.Database, "observe main at the merge for the sweep", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{ci-ok}', clock_timestamp())
		on conflict (repo) do update set base_sha = excluded.base_sha, required_checks = excluded.required_checks, read_at = excluded.read_at`, repo, merge)
	policy := map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": repo, "default_branch": "main"},
		"repository_ruleset": map[string]any{"id": 71, "target": "branch", "enforcement": "active", "updated_at": time.Now().UTC(),
			"conditions": map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
			"rules": []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
				"required_status_checks": []any{map[string]any{"context": "ci-ok", "integration_id": 42}}}}},
		},
	}
	body, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	envelope, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{
		Event: "repository_ruleset", Delivery: "rules-after-merge", Body: policy, BodyProjection: string(body),
	})
	if !ok {
		t.Fatal("the ruleset edit did not produce a readiness envelope")
	}
	if err := delivery.ApplyWindowEnvelope(ctx, r.Database.Pool, []string{repo}, envelope); err != nil {
		t.Fatalf("apply the ruleset edit: %v", err)
	}
	var fenceAfterMerge bool
	if err := r.Database.Pool.QueryRow(ctx, `select exists (
		select from merge_window_readiness_policy_fences f join pull_request_heads h on h.repo = f.repo
		where h.repo = $1 and h.number = $2 and h.state = 'merged' and h.head_sha = $3
		  and f.ruleset_id = $4 and f.recorded_at > h.merged_at)`, repo, number, head, mergewindow.RulesetWakeFenceID).Scan(&fenceAfterMerge); err != nil || !fenceAfterMerge {
		t.Fatalf("the ruleset edit must follow the recorded merge: matched=%t, %v", fenceAfterMerge, err)
	}
	assertDecision("after the ruleset edit, check running", report.TaskWaiting)
	apitest.SeedExec(t, r.Database, "advance the wake past its settle margin", `
		update merge_window_readiness_policy_fences set recorded_at = recorded_at - interval '1 hour'
		where repo = $1 and ruleset_id = $2`, repo, mergewindow.RulesetWakeFenceID)

	rollupReads := 0
	client := r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(req.URL.Path, "/graphql") {
			return http.DefaultTransport.RoundTrip(req)
		}
		var body struct{ Query string }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		t.Logf("GitHub fixture query: %s", body.Query)
		repository := map[string]any{"nameWithOwner": repo}
		switch {
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": merge}}
			repository["pullRequests"] = map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		case strings.Contains(body.Query, "mergeQueue{"):
			repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": merge}}
			repository["mergeQueue"] = nil
		case strings.Contains(body.Query, "readinessHead:statusCheckRollup"):
			rollupReads++
			repository["p0"] = map[string]any{"number": number, "state": "MERGED", "headRefOid": head, "baseRefName": "main",
				"fullDatabaseId": mergewindowtest.PullRequestID(number), "repository": map[string]any{"fullDatabaseId": mergewindowtest.RepositoryID},
				"readinessHead": map[string]any{"commit": map[string]any{"oid": head}, "contexts": map[string]any{
					"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{map[string]any{
						"__typename": "CheckRun", "id": "run", "databaseId": 9511, "name": "ci-ok", "status": "COMPLETED", "conclusion": "SUCCESS",
						"checkSuite": map[string]any{"app": map[string]any{"databaseId": 42}}}}}}}
		default:
			t.Errorf("unexpected GitHub query: %s", body.Query)
		}
		response := httptest.NewRecorder()
		response.Header().Set("Content-Type", "application/json")
		err := json.NewEncoder(response).Encode(map[string]any{"data": map[string]any{"repository": repository,
			"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}})
		return response.Result(), err
	})}))
	window := delivery.NewWindowReconcile(r.Database.Pool, client, r.h.CI, []string{repo}, nil).WithGitHubReadiness([]string{repo})
	if err := window.SweepGitHubReadinessForTest(ctx); err != nil {
		t.Fatalf("sweep GitHub readiness after the check ends: %v", err)
	}
	if rollupReads != 1 {
		t.Errorf("merged-head completion rollup reads=%d, want 1", rollupReads)
	}
	if evidence, err := core.ReadReviewCIEvidence(ctx, r.Database.Pool, repo, head); err != nil || evidence.Known {
		t.Fatalf("the check must end only in GitHub's rollup, local evidence=%+v, %v", evidence, err)
	}
	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for range 5 {
		more, err := apiDelivery.CheckStatesSettlerSettleRoundForTest(settler, ctx, r.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			assertDecision("after the rollup reports completion", report.TaskPass)
			if ownPull && !t.Failed() {
				r.writeFact(t, inputPull, "checked-input", head, "closed", "")
				w, err := workflowstore.ReadTaskWorkflow(ctx, r.Database.Pool, r.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if got := w.Attempt(review.Run); w.AttemptDeliveryMerge(got) != merge {
					t.Fatalf("the settled review did not deliver its own protected pull: %+v", got)
				}
				testserver.CloseRig{RouteTour: r.RouteTour, Issue: r.Issue.Key, Daemon: r.Daemon}.RequireVerifiedCloseOnce(t)
			}
			return
		}
	}
	t.Fatal("the review still owed a check-state read after five rounds")
}
