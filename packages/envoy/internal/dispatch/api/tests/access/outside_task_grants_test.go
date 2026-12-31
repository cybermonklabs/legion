//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repository = "acme/roster-source"
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repository)
	rig.SetPlan(t, map[string]any{"id": "outside", "role": "reviewer"}, map[string]any{"id": "local", "role": "reviewer"})
	rig.Take(t, "local", uuid.NewString())
	taker, team := testserver.ActiveTaskTeam(t, rig.RouteTour)
	project := core.LegionProjectOfForTest(taker.Issue.Key)
	const taskPath = "/tasks/outside"
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original outside task",
		rig.Call(t, http.MethodPost, taskPath+"/take", taker.Daemon,
			apitest.OutsideTaskTakeBody(taker.Issue.Key, team, rig.Revision(t, "outside"), repository, "reviewer")), http.StatusOK))
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the grant while the executing team retains it",
		rig.Call(t, http.MethodPost, taskPath+"/release/close", taker.Daemon,
			map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/projects/" + project + "/outside-task-grants"}})
	own := rig.Send(t, route, testserver.TourRequest{As: taker.Daemon}, "")
	if release.ID == "" {
		t.Fatalf("closing grant %+v returned no release ID", grant)
	}
	apitest.RequireOutsideRosterGrant(t, own, testserver.RosterGrantFromWorkflow(t, rig, grant.Attempt, team, taker.Issue.Key))
	anonymous := apitest.WantStatus(t, "anonymous callers cannot read the roster", rig.Send(t, route, testserver.TourRequest{}, ""), http.StatusUnauthorized)
	if code := apitest.ResponseCode(t, anonymous); code != apicode.NoIdentity.Name() {
		t.Fatalf("anonymous roster refusal = %s, want %s", code, apicode.NoIdentity.Name())
	}
	apitest.WantStatus(t, "a person cannot read the daemon's roster", rig.Send(t, route, testserver.TourRequest{As: testserver.TourPerson("alice")}, ""), http.StatusForbidden)
	missingRoute := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/projects/NOPE/outside-task-grants"}})
	forbidden := rig.Send(t, route, testserver.TourRequest{As: rig.Daemon}, "")
	apitest.RequireRefused(t, forbidden, http.StatusForbidden, apicode.RunReportForbidden.Name())
	missing := rig.Send(t, missingRoute, testserver.TourRequest{As: rig.Daemon}, "")
	if missing.Body.String() != forbidden.Body.String() {
		t.Fatalf("a daemon from another project got different refusals for the existing and missing roster: %s and %s", forbidden.Body, missing.Body)
	}
	apitest.RequireRefused(t, missing, http.StatusForbidden, apicode.RunReportForbidden.Name())
	visibility, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer visibility.Rollback(t.Context())
	actor := model.Actor{Kind: "user", ID: "alice"}
	sourceProject := core.LegionProjectOfForTest(rig.Issue.Key)
	if _, _, err := access.SetOwner(t.Context(), visibility, api.ServerDepsForTest(rig.Served).Events, sourceProject, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(t.Context(), visibility, api.ServerDepsForTest(rig.Served).Events, sourceProject, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := visibility.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := rig.Send(t, route, testserver.TourRequest{As: taker.Daemon}, "")
	if got := apitest.DecodeBody[struct{ Grants []apitest.RosterGrant }](t, apitest.WantStatus(t, "read the roster after the source becomes private", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("the roster disclosed a grant for the private source: %+v", got)
	}
	apitest.SeedExec(t, rig.Database, "restore source visibility", `update projects set visibility = 'public' where key = $1`, sourceProject)
	apitest.WantStatus(t, "release the exact task once the team has no launches left",
		rig.Call(t, http.MethodPost, taskPath+"/release/open", taker.Daemon,
			map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	answer = rig.Send(t, route, testserver.TourRequest{As: taker.Daemon}, "")
	if got := apitest.DecodeBody[struct{ Grants []apitest.RosterGrant }](t, apitest.WantStatus(t, "read the roster after release", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("released grant roster = %+v, want an empty list", got)
	}
}
