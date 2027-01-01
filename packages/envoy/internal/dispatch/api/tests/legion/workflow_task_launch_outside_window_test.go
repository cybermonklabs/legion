//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// A joined component passes only against the base its work was reviewed on, its launch's review
// base (workflowstore.MergeEvidence). In a repository that the merge window reads, a first launch
// with no pull request base takes the window's base_sha. In one that the window does not read, a
// task whose work another task takes in takes the head of the default branch that GitHub answers
// before the binding, and a failed read leaves it with no base while the launch still confirms.
// A task that merges its own work makes no read.
func TestFirstTaskLaunchOutsideTheMergeWindowTakesGitHubsDefaultHeadAsItsReviewBase(t *testing.T) {
	t.Parallel()
	windowBase, githubHead := strings.Repeat("b", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name      string
		window    bool
		refuse    bool
		merges    bool
		wantBase  string
		wantReads int32
	}{
		{name: "outside_the_window", wantBase: githubHead, wantReads: 1},
		{name: "outside_the_window_when_github_refuses_the_read", refuse: true, wantReads: 1},
		{name: "outside_the_window_for_a_task_that_merges_its_own_work", merges: true},
		{name: "inside_the_window", window: true, wantBase: windowBase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			repo := rig.ArchitectureRepo(t)
			// ArchitectureRepo answers the repository read with no default branch.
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
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": tc.merges})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
			binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: repo, Revision: apitest.TaskWorkflowHead}
			confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the first launch",
				rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, binding), http.StatusOK))
			if confirmation.ReviewBase != tc.wantBase || reads.Load() != tc.wantReads {
				t.Fatalf("the first launch has review base %q after %d reads of main, want %q after %d",
					confirmation.ReviewBase, reads.Load(), tc.wantBase, tc.wantReads)
			}
			var stored string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(review_base, '') from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt).Scan(&stored); err != nil || stored != tc.wantBase {
				t.Fatalf("the stored launch has review base %q, err=%v, want %q", stored, err, tc.wantBase)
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
