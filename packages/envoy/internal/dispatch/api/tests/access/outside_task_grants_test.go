//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	roster := func(of string, as testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}})
			return rig.Send(t, *route, testserver.TourRequest{As: as}, "")
		}
		today, work := read("/api/v2/projects/"+of+"/outside-task-grants"), read("/api/internal/projects/"+of+"/work?include=held_tasks")
		same := work.Code == today.Code
		if same && today.Code == http.StatusOK {
			held := apitest.DecodeBody[struct{ Grants []apitest.RosterGrant }](t, today).Grants
			beside := apitest.DecodeBody[struct {
				HeldTasks []apitest.RosterGrant `json:"held_tasks"`
			}](t, work).HeldTasks
			same = beside != nil && reflect.DeepEqual(beside, held)
			testserver.RequireWorkBeside(t, read("/api/internal/projects/"+of+"/work"), work, "held_tasks")
		} else if same {
			same = apitest.ResponseCode(t, work) == apitest.ResponseCode(t, today)
		}
		if !same {
			t.Errorf("the work of %s answers its held tasks %d %s, want what the roster answers: %d %s", of, work.Code, work.Body, today.Code, today.Body)
		}
		return today
	}
	own := roster(project, taker.Daemon)
	if release.ID == "" {
		t.Fatalf("closing grant %+v returned no release ID", grant)
	}
	apitest.RequireOutsideRosterGrant(t, own, testserver.RosterGrantFromWorkflow(t, rig, grant.Attempt, team, taker.Issue.Key))
	anonymous := apitest.WantStatus(t, "anonymous callers cannot read the roster", roster(project, testserver.TourCaller{}), http.StatusUnauthorized)
	if code := apitest.ResponseCode(t, anonymous); code != apicode.NoIdentity.Name() {
		t.Fatalf("anonymous roster refusal = %s, want %s", code, apicode.NoIdentity.Name())
	}
	apitest.WantStatus(t, "a person cannot read the daemon's roster", roster(project, testserver.TourPerson("alice")), http.StatusForbidden)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), "restricted@other.example", string(model.MemberRestricted), "")
	apitest.WantStatus(t, "a restricted member cannot read the daemon's roster", roster(project, testserver.TourPerson("restricted@other.example")), http.StatusForbidden)
	forbidden := roster(project, rig.Daemon)
	apitest.RequireRefused(t, forbidden, http.StatusForbidden, apicode.RunReportForbidden.Name())
	missing := roster("NOPE", rig.Daemon)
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
	answer := roster(project, taker.Daemon)
	if got := apitest.DecodeBody[struct{ Grants []apitest.RosterGrant }](t, apitest.WantStatus(t, "read the roster after the source becomes private", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("the roster disclosed a grant for the private source: %+v", got)
	}
	apitest.SeedExec(t, rig.Database, "restore source visibility", `update projects set visibility = 'public' where key = $1`, sourceProject)
	apitest.WantStatus(t, "release the exact task once the team has no launches left",
		rig.Call(t, http.MethodPost, taskPath+"/release/open", taker.Daemon,
			map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	answer = roster(project, taker.Daemon)
	if got := apitest.DecodeBody[struct{ Grants []apitest.RosterGrant }](t, apitest.WantStatus(t, "read the roster after release", answer, http.StatusOK)).Grants; got == nil || len(got) != 0 {
		t.Fatalf("released grant roster = %+v, want an empty list", got)
	}
}
