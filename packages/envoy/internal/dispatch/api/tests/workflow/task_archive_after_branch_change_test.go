//go:build testhooks

package workflow_test

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// v-work-disposition: after the owner cancels a running task with its verified archival tag,
// the task branch is deleted in one case and rewritten in the other, and the origin is pruned.
// The archive Dispatch recorded must still reach the retained revision. An archive that names
// the ordinary task branch passes the cancellation and fails this later read.
func TestACancelledTasksRecordedArchiveReachesItsRevisionAfterItsBranchChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
		rewrite      bool
	}{
		{name: "deleted", change: "was deleted"},
		{name: "rewritten", change: "was rewritten", rewrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo = apitest.DispositionRepo
			const tag = "legion-cancelled/obsolete"
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			const gate = ":::plan_task{#gate}\nReview the remaining work.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#obsolete}\nOriginal implementation.\n:::\n\n"+gate, gate)
			plan := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			apitest.WantStatus(t, "select the plan with the original task", rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "obsolete", "role": "implementer", "merges": false}, kept},
			}), http.StatusOK)
			read := func(label string) workflowstore.TaskWorkflow {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, label,
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			slot := apitest.TaskSlotIn(t, read("read the original task"), "obsolete")
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, slot, team)
			apitest.WantStatus(t, "confirm the running launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
				TeamRun: team, BindingID: uuid.NewString(), Session: rig.Worker(t, "session-archive-after-branch-change").Token,
				Repository: repo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt),
			}), http.StatusOK)

			origin := mergewindowtest.NewOrigin(t)
			work := origin.Clone(t)
			main := origin.SHA("main")
			head := origin.Commit(t, work, main, "Save the work to retain", map[string]string{"work.txt": "retained\n"})
			branch := "legion/" + rig.Issue.Key + ".obsolete"
			origin.Git(t, work, "push", "origin", head+":refs/heads/"+branch, head+":refs/tags/"+tag)
			reads := serveTaskArchiveTag(t, rig, repo, tag, head)
			apitest.WantStatus(t, "cancel the running task with its archival tag", rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2, "tasks": []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": "Stop the obsolete implementation and keep its pushed work."}},
				"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: head}},
			}), http.StatusOK)
			if reads.Load() == 0 {
				t.Fatal("Dispatch recorded the archive without reading the remote tag")
			}

			if tc.rewrite {
				other := origin.Commit(t, work, main, "Start the branch again", map[string]string{"other.txt": "rewritten\n"})
				origin.Git(t, work, "push", "--force", "origin", other+":refs/heads/"+branch)
			} else {
				origin.Git(t, work, "push", "origin", ":refs/heads/"+branch)
			}
			repository := origin.Repository()
			origin.Git(t, work, "--git-dir", repository, "reflog", "expire", "--expire=now", "--all")
			origin.Git(t, work, "--git-dir", repository, "gc", "--quiet", "--prune=now")

			cancelled := apitest.TaskSlotIn(t, read("read the recorded archive after the branch change"), "obsolete")
			archive := cancelled.Archive
			if !cancelled.Cancelled || archive == nil || archive.Repository != repo || archive.Commit != head {
				t.Fatalf("the cancelled task lost its archive of %s at %s: %+v", repo, head, cancelled)
			}
			if tip, found := originRefCommit(t, repository, archive.Tag); !found || !originReaches(t, repository, head, tip) {
				t.Fatalf("after the task branch %s, the recorded archive %q does not reach the retained revision %s (it names %q)",
					tc.change, archive.Tag, head, tip)
			}
		})
	}
}

// originRefCommit resolves a recorded archive name in the origin as a tag, or else as a branch.
func originRefCommit(t *testing.T, repository, name string) (string, bool) {
	t.Helper()
	for _, ref := range []string{"refs/tags/" + name, "refs/heads/" + name} {
		out, err := exec.CommandContext(t.Context(), "git", "--git-dir", repository, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
		if err == nil {
			return strings.TrimSpace(string(out)), true
		}
	}
	return "", false
}

func originReaches(t *testing.T, repository, revision, tip string) bool {
	t.Helper()
	return exec.CommandContext(t.Context(), "git", "--git-dir", repository, "merge-base", "--is-ancestor", revision, tip).Run() == nil
}
