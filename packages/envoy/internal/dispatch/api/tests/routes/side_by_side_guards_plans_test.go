//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type guardedGoingPlan struct {
	Version string `json:"version"`
	Rows    []struct {
		Arguments goingapi.Call `json:"arguments"`
	} `json:"rows"`
}

func (p guardedGoingPlan) issue() string {
	if len(p.Rows) == 0 {
		return ""
	}
	_, key, _ := strings.Cut(p.Rows[0].Arguments.Path, "/issues/")
	return key
}

func readsGoingPlan(t *testing.T, g *guarding) guardedGoingPlan {
	t.Helper()
	plan := apitest.DecodeBody[guardedGoingPlan](t, g.caller(t, callerfixture.CallerSend{Method: http.MethodGet, Target: "/api/v2/going-runs/" + g.record + "/plan"}))
	if plan.Version == "" || plan.issue() == "" {
		t.Fatalf("the plan of the run %s names no version or no issue: %+v", g.record, plan)
	}
	return plan
}

func guardedTasks(request func(t *testing.T, g *guarding) callerfixture.CallerSend) func(t *testing.T, g *guarding) {
	return func(t *testing.T, g *guarding) {
		t.Helper()
		g.built = g.w.WritesBuild(g.mount, func(t *testing.T) callerfixture.CallerSend {
			t.Helper()
			issue := g.w.Tour.Issue(t)
			g.record = issue.Key
			g.tasks = testserver.TaskWorkflowRig{RouteTour: g.w.Tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, g.w.Tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			return request(t, g)
		})(t)
	}
}

func buildTask(merges bool) map[string]any {
	return map[string]any{"id": "build", "role": "implementer", "merges": merges}
}

func (g *guarding) selects(t *testing.T, plan string, body map[string]any) callerfixture.CallerSend {
	t.Helper()
	return callerfixture.CallerSend{Method: g.mount.Method, Target: callerfixture.CallerFilled(t, g.mount.Pattern, map[string]string{"key": g.record, "id": plan}, nil), Body: body}
}

func selectPlan(t *testing.T, g *guarding, plan string, body map[string]any) {
	t.Helper()
	g.caller(t, callerfixture.CallerSend{Method: http.MethodPut, Target: "/api/v2/issues/" + g.record + "/plans/" + plan, Body: body})
}

func selectSteps(t *testing.T, g *guarding, generation int) {
	t.Helper()
	selectPlan(t, g, uuid.NewString(), map[string]any{"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(g.record)), "source": "default", "generation": generation,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"implementer"}}}})
}

func replannedSince(t *testing.T, g *guarding) {
	t.Helper()
	selectPlan(t, g, uuid.NewString(), map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{buildTask(true)}})
}

func planDocument(t *testing.T, g *guarding, versions int) string {
	t.Helper()
	document := testserver.CreateIssueDocument(t, g.w.Handler, g.record, "plan.md", ":::plan_task{#build steps=\"implementer\"}\nBuild the parser.\n:::\n").ID
	testserver.AwaitSettled(t, g.w.Database, document)
	for version := 2; version <= versions; version++ {
		revisePlanDocument(t, g, document, version)
	}
	return document
}

func revisePlanDocument(t *testing.T, g *guarding, document string, version int) {
	t.Helper()
	apitest.EditToVersion(t, g.w.Handler, document, version, map[string]any{"op": "replace", "find": "the parser", "with": "the parser again"})
	testserver.AwaitSettled(t, g.w.Database, document)
}

func ownedPlan(document string) map[string]any {
	return map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "tasks": []map[string]any{buildTask(false)}}
}

func editedPlan(document string) map[string]any {
	return apitest.WithFields(ownedPlan(document), map[string]any{"plan_group": "owner", "tasks": []map[string]any{}})
}

func importedPlan(t *testing.T, g *guarding) callerfixture.CallerSend {
	t.Helper()
	document, plan, imported := planDocument(t, g, 3), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, g.tasks.Call(t, http.MethodPut, "/workflow/import", g.tasks.Daemon, map[string]any{
		"import_id": imported, "attempts": []map[string]any{},
		"plan": map[string]any{"id": plan, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document, "version": 1,
			"tasks": []map[string]any{apitest.WithFields(buildTask(false), map[string]any{"text": "Build the parser."})}},
	}), imported, plan, 1)
	return g.selects(t, plan, apitest.WithFields(editedPlan(document), map[string]any{"version": 3}))
}

type guardedPlanRead struct {
	Generation int64  `json:"generation"`
	Document   string `json:"artifact_id"`
	Version    *int   `json:"version"`
}

func readsPlan(t *testing.T, g *guarding) guardedPlanRead {
	t.Helper()
	plan := apitest.DecodeBody[struct {
		Plan *guardedPlanRead `json:"plan"`
	}](t, g.alice(t, http.MethodGet, "/api/v2/issues/"+g.record+"/workflow", nil)).Plan
	if plan == nil || plan.Generation < 1 {
		t.Fatalf("the issue %s has no plan selected: %+v", g.record, plan)
	}
	return *plan
}

func planVersionRead(member string) func(t *testing.T, g *guarding) map[string]any {
	return func(t *testing.T, g *guarding) map[string]any {
		t.Helper()
		selected := readsPlan(t, g).Version
		if selected == nil {
			t.Fatalf("the plan selected on %s names no version of its document", g.record)
		}
		return map[string]any{member: *selected}
	}
}

func planGenerationRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	return map[string]any{"generation": readsPlan(t, g).Generation}
}

func (g *guarding) launches(t *testing.T, task string) callerfixture.CallerSend {
	t.Helper()
	team := uuid.NewString()
	return callerfixture.CallerSend{Method: g.mount.Method,
		Target: callerfixture.CallerFilled(t, g.mount.Pattern, map[string]string{"key": g.record, "run": g.tasks.Take(t, task, team), "number": "1"}, nil),
		Body:   map[string]any{"team_run": team, "binding_id": uuid.NewString()}}
}

func launchReadinessRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	return map[string]any{"readiness_revision": g.tasks.LaunchRevision(t, g.mount.PathValues(g.built.Send.Target)["run"])}
}

func launchedOnAPull(t *testing.T, g *guarding) callerfixture.CallerSend {
	t.Helper()
	const number = 73
	project := core.LegionProjectOfForTest(g.record)
	repository := "acme/" + strings.ToLower(project)
	repositoryID, _ := apitest.TestPullIDs(repository, number)
	apitest.SeedExec(t, g.w.Database, "GitHub's id of the project's repository",
		`insert into project_repository_ids (project, repo, repository_id) values ($1, $2, $3)`, project, repository, repositoryID)
	testserver.SetDefaultRepository(t, g.w.Handler, project, repository)
	readPullHead(t, g, repository, number, apitest.TaskWorkflowHead)
	g.tasks.SetPlan(t, map[string]any{"id": "check", "role": "tester", "repository": repository, "pull_request": number})
	g.last = func(t *testing.T) {
		t.Helper()
		g.body = apitest.WithFields(g.members(t), launchReadinessRead(t, g))
	}
	return g.launches(t, "check")
}

func readPullHead(t *testing.T, g *guarding, repository string, number int, head string) {
	t.Helper()
	apitest.WriteHead(t, g.w.Database, repository, number, head, "open", g.record)
	apitest.VerifyFixturePullRepository(t, g.w.Database, repository, number)
}

func boundPull(t *testing.T, g *guarding) apitest.OriginalPullSnapshot {
	t.Helper()
	pulls := testserver.ReadOriginalPullWorkflow(t, g.tasks).PullRequests
	if len(pulls) != 1 || pulls[0].Head == "" {
		t.Fatalf("the workflow of %s names no head of its one pull request: %+v", g.record, pulls)
	}
	return pulls[0]
}

func deploysAt(t *testing.T, g *guarding, generation int64) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v2/deploys", apitest.WithFields(g.members(t), map[string]any{"generation": generation}))
}

func deployedAt(t *testing.T, g *guarding) int64 {
	t.Helper()
	listed := apitest.CurrentGenerationDeploys(t, g.w.Handler, "v1")
	for _, deploy := range listed {
		if deploy.Program == g.record && deploy.Generation != nil {
			return *deploy.Generation
		}
	}
	t.Fatalf("no deploy of %d is one of %s at a generation", len(listed), g.record)
	return 0
}
