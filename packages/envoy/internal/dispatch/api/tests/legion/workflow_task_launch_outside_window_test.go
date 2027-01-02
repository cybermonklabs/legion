//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A joined component passes only against the base its work was reviewed on, its launch's review
// base (workflowstore.MergeEvidence). In a repository that the merge window reads, a first launch
// with no pull request base takes the newest commit of the default branch that Dispatch knows, and
// while it knows none, the one that the window read last. In one that the window does not read, a
// task whose work another task takes in takes the head of the default branch that GitHub answers
// before the binding, and a failed read leaves it with no base while the launch still confirms.
// A task that merges its own work, or whose work no task takes in, makes no read.
func TestFirstTaskLaunchOutsideTheMergeWindowTakesGitHubsDefaultHeadAsItsReviewBase(t *testing.T) {
	t.Parallel()
	windowBase, githubHead := strings.Repeat("b", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name      string
		window    bool
		then      string
		refuse    bool
		merges    bool
		untaken   bool
		wantBase  string
		wantReads int32
	}{
		{name: "outside_the_window", wantBase: githubHead, wantReads: 1},
		{name: "outside_the_window_when_github_refuses_the_read", refuse: true, wantReads: 1},
		{name: "outside_the_window_for_a_task_that_merges_its_own_work", merges: true},
		{name: "outside_the_window_for_a_task_whose_work_no_task_takes_in", untaken: true},
		{name: "inside_the_window", window: true, wantBase: windowBase},
		{name: "inside_the_window_where_dispatch_knows_a_newer_commit", window: true, wantBase: strings.Repeat("e", 40),
			then: `update workflow_task_readiness_base_tips set sha = repeat('e', 40), pushed_sha = repeat('e', 40) where repo = $1`},
		{name: "inside_the_window_after_a_lost_push", window: true, wantBase: windowBase,
			then: `update workflow_task_readiness_base_tips set sha = null, pushed_sha = null where repo = $1`},
		{name: "inside_the_window_before_it_read_the_renamed_default_branch", window: true, wantBase: windowBase,
			then: `update repository_default_branches set default_branch = 'trunk' where repo = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			repo := rig.ArchitectureRepo(t)
			rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
			})
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			var reads atomic.Int32
			rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if tc.refuse {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, githubHead)
			})
			if tc.window {
				apitest.SeedExec(t, rig.Database, "record the merge window's read of the repository", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, repo, windowBase)
			}
			if tc.then != "" {
				apitest.SeedExec(t, rig.Database, "change what Dispatch knows since that read", tc.then, repo)
			}
			tasks := []map[string]any{{"id": "work", "role": "implementer", "merges": tc.merges}}
			if !tc.merges && !tc.untaken {
				tasks = append(tasks, map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{"work"}})
			}
			rig.SetPlan(t, tasks...)
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
			binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: repo, Revision: apitest.TaskWorkflowHead,
				WorkerKey: &worker.Broker.Jkt}
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the first launch",
				rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, binding), http.StatusOK))
			if confirmation.ReviewBase != tc.wantBase || reads.Load() != tc.wantReads {
				t.Fatalf("the first launch has review base %q after %d reads of main, want %q after %d",
					confirmation.ReviewBase, reads.Load(), tc.wantBase, tc.wantReads)
			}
			var storedBase, storedKey string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(review_base, ''), coalesce(worker_key_thumbprint, '') from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt).Scan(&storedBase, &storedKey); err != nil ||
				storedBase != tc.wantBase || storedKey != worker.Broker.Jkt {
				t.Fatalf("the stored launch has review base %q and worker key %q, err=%v, want %q and %q", storedBase, storedKey, err, tc.wantBase, worker.Broker.Jkt)
			}
			var launch workflowstore.RunLaunch
			var workflow *workflowstore.TaskWorkflow
			if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) (err error) {
				if launch, err = workflowstore.ReadTaskLaunch(t.Context(), tx, rig.Issue.Key, attempt, 1); err != nil {
					return err
				}
				workflow, err = workflowstore.ReadTaskWorkflow(t.Context(), tx, rig.Issue.Key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if launch.WorkerKey == nil {
				t.Fatal("the launch reads back with no worker key")
			}
			if base := workflow.Attempt(attempt).LatestLaunch().ReviewBase; base != tc.wantBase || *launch.WorkerKey != worker.Broker.Jkt {
				t.Fatalf("the launch reads back with review base %q and worker key %q, want %q and %q", base, *launch.WorkerKey, tc.wantBase, worker.Broker.Jkt)
			}
			replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the first launch",
				rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, binding), http.StatusOK))
			if replay.ReviewBase != tc.wantBase || reads.Load() != tc.wantReads {
				t.Fatalf("the replay has review base %q after %d reads of main, want the frozen %q after %d",
					replay.ReviewBase, reads.Load(), tc.wantBase, tc.wantReads)
			}
		})
	}
}

// A joined input passes only where each report about it, a check's included, comes from a launch
// with a review base (workflowstore.MergeEvidence). Outside the merge window, every new launch of
// a joined input, one after a retired launch too, and each new launch of a check that attests it
// takes the head of the default branch that GitHub answers then. Inside the window, each takes the
// commit that the window followed last and makes no read.
func TestLaunchesOfAJoinedInputAndItsChecksTakeAReviewBaseOutsideTheMergeWindow(t *testing.T) {
	t.Parallel()
	windowBase, githubHead := strings.Repeat("b", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name      string
		window    bool
		wantBase  string
		wantReads int32
	}{
		{name: "outside_the_window", wantBase: githubHead, wantReads: 3},
		{name: "inside_the_window", window: true, wantBase: windowBase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, pull, head := apitest.SettlementRepo, apitest.SettlementPull+1, apitest.TaskWorkflowHead
			f := testserver.NewTaskSettlementFixture(t,
				map[string]any{"id": "runner", "role": "implementer", "merges": false},
				map[string]any{"id": "runner-test", "role": "tester", "attests": []string{"runner"}},
				map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{"runner"}})
			f.ServeTaskPullIdentity(repo, pull)
			apitest.WriteHead(t, f.Database, repo, pull, head, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
			apitest.SeedExec(t, f.Database, "attribute the runner's pull request to the issue",
				`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, repo, pull)
			apitest.SeedExec(t, f.Database, "leave the repository outside the merge window",
				`delete from merge_window_repositories where repo = $1`, repo)
			apitest.SeedExec(t, f.Database, "record the repository's default branch", `
				insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())
				on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at`, repo)
			if tc.window {
				apitest.SeedExec(t, f.Database, "record the merge window's read of the repository", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, repo, windowBase)
			}
			var reads atomic.Int32
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, githubHead)
			})

			runner, _ := f.StartOn(t, "runner", repo, pull, head)
			apitest.WantStatus(t, "cancel the runner's first launch", f.Call(t, http.MethodDelete,
				"/runs/"+runner+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
			worker, binding := f.Worker(t, "session-runner-2"), uuid.NewString()
			apitest.WantStatus(t, "launch the runner again", f.Call(t, http.MethodPut,
				"/runs/"+runner+"/launches/2"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
					"repository": repo, "pull_request": pull, "revision": head, "readiness_revision": f.LaunchRevision(t, runner),
				}), http.StatusOK)
			apitest.WantStatus(t, "the runner's second launch reports a pass", f.Serve(f.ReportRequest(t, runner, worker,
				report.Submission{Launch: 2, BindingID: binding, Facts: report.Facts{Summary: "runner is done", Verdict: "pass", Commit: head, Body: "{}"}},
				uuid.NewString())), http.StatusOK)
			tester, _ := f.StartOn(t, "runner-test", repo, pull, head)

			bases := func(attempt string) []string {
				t.Helper()
				rows, err := f.Database.Pool.Query(t.Context(), `select coalesce(review_base, '') from workflow_run_launches
					where issue_key = $1 and run_id = $2 order by launch`, f.Issue.Key, attempt)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got []string
				for rows.Next() {
					var base string
					if err := rows.Scan(&base); err != nil {
						t.Fatal(err)
					}
					got = append(got, base)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return got
			}
			if got := bases(runner); len(got) != 2 || got[0] != tc.wantBase || got[1] != tc.wantBase {
				t.Fatalf("the runner's launches have review bases %q, want %q twice", got, tc.wantBase)
			}
			if got := bases(tester); len(got) != 1 || got[0] != tc.wantBase {
				t.Fatalf("the tester's launch has review bases %q, want %q", got, tc.wantBase)
			}
			if got := reads.Load(); got != tc.wantReads {
				t.Fatalf("the launches read main %d times, want %d", got, tc.wantReads)
			}
		})
	}
}
