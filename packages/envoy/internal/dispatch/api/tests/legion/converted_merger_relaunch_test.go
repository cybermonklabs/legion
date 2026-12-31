//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAConvertedMergerLaunchesAgainAtItsPullRequestsPresentHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const repo, pull, task = "acme/widgets", 73, "converted-merge"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, apitest.HeadCommit, "open", issue)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	team, attempt := uuid.NewString(), uuid.NewString()
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull},
		}},
		"attempts": []map[string]any{{"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default",
			"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-converted-merger").Token,
				"binding_id": uuid.NewString(), "agent_key": "legion-converted-merger",
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/work", "repository": repo, "pull_request": pull}}}}},
	}), importID, planID, 1)
	apitest.WantStatus(t, "the daemon ends the converted merger's launch 1 at a handoff", rig.Call(t, http.MethodDelete,
		"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)

	apitest.WriteHead(t, rig.Database, repo, pull, apitest.LifecycleNextHead, "open", issue)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	launch := func(stage string, at int, head string, want int) *report.Confirmation {
		t.Helper()
		worker := rig.Worker(t, "session-converted-merger-"+head[:8])
		response := apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2"+apitest.DurableReportBind,
			rig.Daemon, report.Binding{
				TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
				Repository: repo, PullRequest: at, Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
			}), want)
		if want != http.StatusOK {
			return nil
		}
		confirmed := apitest.DecodeBody[report.Confirmation](t, response)
		return &confirmed
	}
	launch("launch 2 at the head that launch 1 had", pull, apitest.HeadCommit, http.StatusConflict)
	launch("launch 2 on another pull request at the present head", pull+1, apitest.LifecycleNextHead, http.StatusConflict)
	confirmed := launch("launch 2 at the pull request's present head", pull, apitest.LifecycleNextHead, http.StatusOK)
	if p := confirmed.Placement; p == nil || p.Revision != apitest.LifecycleNextHead || p.PullRequest != pull || p.Repository != repo {
		t.Fatalf("the converted merger's launch 2 is placed at %+v, want %s#%d at %s", p, repo, pull, apitest.LifecycleNextHead)
	}
}
