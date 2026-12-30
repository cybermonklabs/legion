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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func quietTour(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, tour.Served)
	testserver.AwaitSettledDocuments(t, tour.Database)
	testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAPlanSelectionAnInstallOvertakesReadsItsBlocksAgain(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead("acme/widgets")
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/widgets")
	pulls := testserver.ServeOriginalPull(t, rig, http.StatusOK, "acme/widgets")
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#check role=\"reviewer\"}\nCheck the pull request.\n:::\n")
	quietTour(t, rig.RouteTour)
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "plan_task", "workspace", func(attribute *pmdoc.BlockAttribute) {
		attribute.Default, attribute.CreatableSince = "worktree", attribute.Since
	}))
	response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	docs.OnTransactionSchemaCheckForTest(nil)
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the plan that an install overtook", response, http.StatusOK))
	if checks.Load() < 2 {
		t.Fatalf("the selection reached %d commits, want a repeat after the first", checks.Load())
	}
	stored := testserver.ReadOriginalPullWorkflow(t, rig).Plan
	if stored == nil || stored.ID != selected.ID {
		t.Fatalf("the stored plan is %+v, want the selected plan %s", stored, selected.ID)
	}
	for _, plan := range []*model.PlanRecord{&selected, stored} {
		if len(plan.Tasks) != 1 || plan.Tasks[0].Workspace == nil || *plan.Tasks[0].Workspace != "worktree" {
			t.Fatalf("the plan's tasks are %+v, want the workspace that the installed schema gives the block", plan.Tasks)
		}
	}
	if reads := pulls.Load(); reads != 1 {
		t.Fatalf("the selection read the pull request from GitHub %d times, want 1", reads)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestATaskLaunchAnInstallOvertakesKeepsTheHeadItRead(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewTaskWorkflowRig(t)
	repo := rig.ArchitectureRepo(t)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
	})
	var reads atomic.Int32
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, _ *http.Request) {
		if reads.Add(1) > 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, apitest.TaskWorkflowHead)
	})
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	const task = "check"
	rig.SetPlan(t, map[string]any{"id": task, "role": "checker", "workspace": "worktree"})
	team := uuid.NewString()
	attempt := rig.Take(t, task, team)
	body := map[string]any{"binding_id": uuid.NewString(), "team_run": team, "readiness_revision": rig.LaunchRevision(t, attempt)}
	quietTour(t, rig.RouteTour)
	reads.Store(0)
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, body)
	docs.OnTransactionSchemaCheckForTest(nil)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the launch that an install overtook", response, http.StatusOK))
	if checks.Load() < 2 {
		t.Fatalf("the launch reached %d commits, want a repeat after the first", checks.Load())
	}
	if confirmed.Placement == nil || confirmed.Placement.Revision != apitest.TaskWorkflowHead || reads.Load() != 1 {
		t.Fatalf("the launch is placed at %+v after %d reads of its default branch, want %s after one", confirmed.Placement, reads.Load(), apitest.TaskWorkflowHead)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestATaskTakeAnInstallOvertakesJudgesItsSourceApprovalAgain(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		hidden        bool
		status, takes int
	}{
		{"the installed schema shows a citation of an unapproved version", "@v3", true, http.StatusConflict, 0},
		{"the installed schema changes no citation", "@v2", false, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apitest.UseServedBlockSchema(t)
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
			apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two entries from this archive.")
			apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
			testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three entries from this archive.")
			keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{
				{id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit" + tc.version},
			})
			installed := pmdoctest.CalloutKindCreatableSince(t, 2)
			if tc.hidden {
				installed = pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion())
				if err := pmdoc.Install(apitest.SchemaWithAttribute(t, "plan_task", "serves", apitest.HideFromMarkdown)); err != nil {
					t.Fatalf("install the schema that hides the citation: %v", err)
				}
			}
			quietTour(t, rig.RouteTour)
			checks := apitest.InstallAtDirectCommit(t, installed)
			response := takeTaskApprovalFixture(t, rig, "work", keys["work"], uuid.NewString())
			docs.OnTransactionSchemaCheckForTest(nil)
			apitest.WantStatus(t, "take the task that an install overtook", response, tc.status)
			if tc.status == http.StatusConflict {
				if code, reason := testserver.RefusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
					t.Fatalf("the refusal is %s %s, want the source's missing approval", code, reason)
				}
			}
			if int(checks.Load()) < 1+tc.takes {
				t.Fatalf("the take reached %d commits, want at least %d", checks.Load(), 1+tc.takes)
			}
			if attempts := rig.Snapshot(t).Attempts; len(attempts) != tc.takes {
				t.Fatalf("the take stored %d attempts, want %d", len(attempts), tc.takes)
			}
		})
	}
}
