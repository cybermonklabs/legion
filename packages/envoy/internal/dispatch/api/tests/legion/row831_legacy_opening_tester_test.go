//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestLegacyOpeningTesterRequiresCurrentRepositoryProof(t *testing.T) {
	for _, tc := range []struct {
		name    string
		claim   bool
		replace bool
		fresh   bool
	}{
		{name: "direct_current"},
		{name: "direct_replacement", replace: true},
		{name: "freshly_verified_replacement", replace: true, fresh: true},
		{name: "merge_bot_current", claim: true},
		{name: "merge_bot_replacement", claim: true, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			ctx := t.Context()
			const repo, number = "acme/widgets", 73
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			apitest.SeedExec(t, rig.Database, "retain an opening reference from before immutable IDs were imported", `
				update events set payload = jsonb_set(payload, '{opening_github_reference}',
					jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request'))
				where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key, repo, number)
			originalID, originalPull := apitest.TestPullIDs(repo, number)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			head := delivery.PullRequestHead{
				Repo: repo, Number: number, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "opening-check", BaseRef: "main",
				State: "open", EventAt: &at, CheckedAt: &at, PullRepositoryID: originalID, PullRequestID: originalPull,
				IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				URL: "https://github.com/acme/widgets/pull/73",
			}
			if !tc.claim {
				head.VerifiedHeadRepository = repo
			}
			if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
				t.Fatal(err)
			}
			if tc.claim {
				apitest.SeedExec(t, rig.Database, "store only the merge-bot observation on the original opening", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					values ($1, $2, $3, $4, $5, true)`, repo, number, head.HeadSHA, at, rig.Issue.Key)
				var exactColumns bool
				if err := rig.Database.Pool.QueryRow(ctx, `select exists (select from information_schema.columns
					where table_schema = 'public' and table_name = 'merge_bot_pull_request_claims'
					and column_name = 'verified_pull_repository_id')`).Scan(&exactColumns); err != nil {
					t.Fatal(err)
				}
				if exactColumns {
					apitest.SeedExec(t, rig.Database, "attach the supplying provider IDs on schemas that record them", `
						update merge_bot_pull_request_claims set verified_pull_repository_id = $3, verified_pull_request_id = $4
						where repo = $1 and number = $2`, repo, number, originalID, originalPull)
				}
			}
			if got, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number); err != nil || got.InRepository == nil || !*got.InRepository {
				t.Fatalf("fixture premise: exact opening has current own-repository proof: %+v, %v", got, err)
			}
			opening := testserver.ReadOriginalPullWorkflow(t, rig).OpeningPullRequest
			if opening == nil || opening.Repository != repo || opening.Number != number || opening.RepositoryID != 0 || opening.PullID != 0 {
				t.Fatalf("fixture premise: use a legacy opening with no immutable IDs: %+v", opening)
			}
			apitest.WantStatus(t, "select the authenticated check-only default", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1,
				"tasks": []map[string]any{
					{"id": "test", "role": "tester"},
					{"id": "acceptance", "role": "acceptance", "needs": []string{"test"}, "repository": repo, "pull_request": number, "merges": true},
				},
			}), http.StatusOK)
			var boundRepo, boundPull int64
			if err := rig.Database.Pool.QueryRow(ctx, `select original_repository_id, original_pull_request_id
				from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3`,
				repo, number, rig.Issue.Key).Scan(&boundRepo, &boundPull); err != nil || boundRepo != originalID || boundPull != originalPull {
				t.Fatalf("fixture premise: selected plan binds the original provider IDs: %d/%d, %v", boundRepo, boundPull, err)
			}
			team := uuid.NewString()
			attempt := rig.Take(t, "test", team)
			if tc.replace {
				head.State, head.MergeCommitSHA, head.MergedAt = "merged", strings.Repeat("e", 40), &at
				head.PullRepositoryID, head.PullRequestID = originalID+1, originalPull+1
				head.VerifiedHeadRepository = ""
				if tc.fresh {
					head.VerifiedHeadRepository = repo
				}
				head.FromEvent = true
				if err := delivery.UpsertPullRequestHead(ctx, rig.Database.Pool, nil, head); err != nil {
					t.Fatal(err)
				}
				current, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
				if err != nil || current.RepositoryID != originalID+1 || current.PullRequestID != originalPull+1 ||
					current.Head != head.HeadSHA || current.State != "merged" || current.EventAt == nil || !current.EventAt.Equal(at) {
					t.Fatalf("fixture premise: exact replacement with the same head and time: %+v, %v", current, err)
				}
				if tc.fresh && (current.InRepository == nil || !*current.InRepository) {
					t.Fatalf("fixture premise: the replacement has fresh proof of its own repository: %+v", current)
				}
			}
			pullReads := testserver.ServeOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
			path := "/runs/" + attempt + "/launches/1"
			worker := rig.Worker(t, "session-legacy-opening-test").Token
			binding := report.Binding{
				TeamRun: team, Session: worker, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, attempt), Revision: head.HeadSHA,
			}
			if tc.name == "direct_current" {
				binding.Session = ""
			}
			response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
			var launches int
			if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt).Scan(&launches); err != nil {
				t.Fatal(err)
			}
			if tc.replace {
				if response.Code != http.StatusConflict || launches != 0 || pullReads.Load() != 0 || !strings.Contains(response.Body.String(), "RUN_REPORT_CONFLICT") {
					t.Fatalf("legacy tester launch used a replaced opening: status=%d launches=%d provider reads=%d body=%s", response.Code, launches, pullReads.Load(), response.Body)
				}
				return
			}
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the tester with the still-current observation", response, http.StatusOK))
			if p := confirmation.Placement; p == nil || p.Repository != repo || p.PullRequest != number ||
				p.RepositoryID != originalID || p.PullID != originalPull ||
				p.Revision != head.HeadSHA || launches != 1 || pullReads.Load() != 0 {
				t.Fatalf("current legacy proof placement=%+v launches=%d provider reads=%d", p, launches, pullReads.Load())
			}
			apitest.SeedExec(t, rig.Database, "restore the zero-ID placement saved before upgrade", `
				update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
			if tc.claim {
				marked, err := delivery.NewAttributor().LeaveClosedHeadsUnread(ctx, rig.Database.Pool, repo, head.HeadRef, strings.Repeat("0", 40), "")
				if err != nil || marked != 1 {
					t.Fatalf("fixture premise: the ordinary deleted-branch observation marks the open head unread: count=%d err=%v", marked, err)
				}
				current, err := workflowstore.ReadTaskPullHead(ctx, rig.Database.Pool, repo, number)
				if err != nil || current.InRepository != nil || current.RepositoryID != originalID || current.PullRequestID != originalPull {
					t.Fatalf("fixture premise: the same original pull temporarily has unread claim proof: %+v, %v", current, err)
				}
				workflow, err := workflowstore.ReadTaskWorkflow(ctx, rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if projected := workflow.Pull(repo, number); projected == nil || projected.Head != "" || current.Head != head.HeadSHA {
					t.Fatalf("fixture premise: the locked read still has the exact head, but the workflow omits its unproved head: current=%+v workflow=%+v", current, projected)
				}
			}
			binding.Session = worker
			reconfirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the saved legacy placement",
				rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK))
			want := *confirmation.Placement
			want.RepositoryID, want.PullID = 0, 0
			if p := reconfirmed.Placement; p == nil || *p != want || pullReads.Load() != 0 {
				t.Fatalf("reconfirmation rewrote the saved placement or read GitHub: placement=%+v want=%+v reads=%d",
					p, want, pullReads.Load())
			}
			if tc.claim {
				wrongBinding := binding
				wrongBinding.BindingID = uuid.NewString()
				apitest.RequireRefusedNaming(t, "refuse a different binding for the same session while proof is unread",
					rig.Call(t, http.MethodPut, path, rig.Daemon, wrongBinding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				apitest.SeedExec(t, rig.Database, "move the unread original pull to a different head", `
					update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
					repo, number, strings.Repeat("a", len(head.HeadSHA)))
				apitest.RequireRefusedNaming(t, "refuse replay after the unread original changes head",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if pullReads.Load() != 0 {
					t.Fatalf("the refused replays read GitHub %d times, want zero", pullReads.Load())
				}
			}
			var storedSession, storedBinding string
			var storedPlacement report.Placement
			if err := rig.Database.Pool.QueryRow(ctx, `select session, binding_id::text, placement,
				(select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2)
				from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
				rig.Issue.Key, attempt).Scan(&storedSession, &storedBinding, &storedPlacement, &launches); err != nil ||
				storedSession != worker || storedBinding != binding.BindingID || storedPlacement != want || launches != 1 {
				t.Fatalf("reconfirmation changed the launch: session=%q binding=%q placement=%+v launches=%d err=%v",
					storedSession, storedBinding, storedPlacement, launches, err)
			}
		})
	}
}
