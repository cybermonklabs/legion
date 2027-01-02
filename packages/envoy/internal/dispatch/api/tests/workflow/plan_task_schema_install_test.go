//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "plan_task", "skills", func(attribute *pmdoc.BlockAttribute) {
		attribute.Default = []string{"using-dispatch"}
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
		if len(plan.Tasks) != 1 || plan.Tasks[0].Guidance.Skills != "using-dispatch" {
			t.Fatalf("the plan's tasks are %+v, want the skills that the installed schema gives the block", plan.Tasks)
		}
	}
	if reads := pulls.Load(); reads != 1 {
		t.Fatalf("the selection read the pull request from GitHub %d times, want 1", reads)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestATaskLaunchAnInstallOvertakesKeepsTheHeadItRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ended bool
	}{
		{name: "the daemon's credential stands"},
		{name: "the broker ends the daemon's credential before the repeat", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			installed := pmdoctest.CalloutKindCreatableSince(t, 1)
			var checks atomic.Int32
			docs.OnTransactionSchemaCheckForTest(func() {
				if checks.Add(1) > 1 {
					return
				}
				if tc.ended {
					rig.BrokerSays(rig.Daemon.Token, ciphertoken.Introspection{})
				}
				if err := pmdoc.Install(installed); err != nil {
					t.Errorf("install a schema at the launch's commit: %v", err)
				}
			})
			defer docs.OnTransactionSchemaCheckForTest(nil)
			response := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, body)
			if reads.Load() != 1 {
				t.Errorf("the launch read its default branch %d times, want once", reads.Load())
			}
			stored := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1`, rig.Issue.Key)
			if tc.ended {
				apitest.WantStatus(t, "refuse the launch whose daemon lost its credential", response, http.StatusUnauthorized)
				apitest.WantCode(t, response, apicode.BrokerTokenNotActive.Name())
				if checks.Load() != 1 || stored != 0 {
					t.Fatalf("the launch reached %d commits and stored %d launches, want one commit and none stored", checks.Load(), stored)
				}
				return
			}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the launch that an install overtook", response, http.StatusOK))
			if checks.Load() < 2 || stored != 1 {
				t.Fatalf("the launch reached %d commits and stored %d launches, want a repeat after the first and one stored", checks.Load(), stored)
			}
			if confirmed.Placement == nil || confirmed.Placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the launch is placed at %+v, want %s", confirmed.Placement, apitest.TaskWorkflowHead)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAReviewLaunchAnInstallOvertakesKeepsThePullItRead(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewTaskWorkflowRig(t)
	h := mergewindowtest.NewHarness(t, rig.Database)
	const repo, number, repositoryID = mergewindowtest.Repo, 73, mergewindowtest.RepositoryID
	head := h.Origin.Commit(t, h.Origin.Clone(t), h.Origin.SHA("main"), "Pull to review", map[string]string{"review.txt": "review\n"})
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, repo)
	})
	rig.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_review_installation","expires_at":%q}`, time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	})
	var reads atomic.Int32
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		if reads.Add(1) > 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"sha":%q,"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%[4]d,"full_name":%[5]q}}}`,
			mergewindowtest.PullRequestID(number), number, h.Origin.SHA("main"), repositoryID, repo, head)
	})
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	h.Open(number, rig.Issue.Key, head, "review-evidence", "main")
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	rig.SetPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": number})
	team := uuid.NewString()
	attempt := rig.Take(t, "review", team)
	launch := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: repo, Revision: head, PullRequest: number}
	quietTour(t, rig.RouteTour)
	reads.Store(0)
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, launch)
	docs.OnTransactionSchemaCheckForTest(nil)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the review launch that an install overtook", response, http.StatusOK))
	if checks.Load() < 2 || reads.Load() != 1 {
		t.Errorf("the launch reached %d commits and read the pull request from GitHub %d times, want a repeat after the first commit and one read", checks.Load(), reads.Load())
	}
	if placed := confirmed.Placement; placed == nil || placed.RepositoryID != repositoryID || placed.PullID != mergewindowtest.PullRequestID(number) {
		t.Errorf("the launch is placed at %+v, want the repository %d and the pull request %d that GitHub named", placed, repositoryID, mergewindowtest.PullRequestID(number))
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
