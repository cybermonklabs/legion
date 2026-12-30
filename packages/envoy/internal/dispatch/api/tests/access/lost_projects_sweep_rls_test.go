//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func untilPrivateRoutes(t *testing.T, served *api.ServerForTest, read bool, driven func(name string) bool) map[string]bool {
	t.Helper()
	routes := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Sight != core.SightUntilPrivateForTest || (route.Method == http.MethodGet) != read {
			continue
		}
		name := route.Method + " " + route.Pattern
		if !driven(name) {
			t.Errorf("%s has no drive, so nothing reads its answer to a caller who lost its project", name)
			continue
		}
		routes[name] = true
	}
	if len(routes) == 0 {
		t.Fatal("no driven row is held by its own statements alone")
	}
	return routes
}

func TestNoReadFailsForACallerWhoLostEveryProject(t *testing.T) {
	t.Parallel()
	world := testserver.NewDriveWorld(t)
	served := newAllPublicPair(t, world).Request
	drives := maps.Clone(testserver.ReadRowDrives)
	maps.Copy(drives, apitest.GetWriteDrives)
	routes := untilPrivateRoutes(t, served.Served, true, func(name string) bool { _, driven := drives[name]; return driven })
	apitest.SeedExec(t, world.Raw, "admit the projects' new holder", `insert into people (email, member_kind) values ($1, 'full')`, apitest.EveryProjectsHolder)
	var projects []string
	if err := world.Raw.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from projects`).Scan(&projects); err != nil {
		t.Fatalf("read the seeded projects: %v", err)
	}
	for _, project := range projects {
		apitest.MakeProjectPrivateTo(t, world.Raw, world.Rig.Deps.Events, project, apitest.EveryProjectsHolder)
	}
	answered := 0
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		for _, sender := range []apitest.DriveSend{world.BrokerSend("a session's token", world.Writer), testserver.PersonalSend("a person's token", world.PersonalWriter)} {
			target := world.Fill(t, drives[name].Target)
			answer := served.Serve(t, sender.Request(t, target))
			served.AwaitWork(t)
			if answer.Code >= http.StatusInternalServerError && answer.Code != drives[name].Status {
				t.Errorf("%s by %s answers %d %s", name, sender.Who, answer.Code, apitest.CutBody(answer.Body.String()))
			}
			if answer.Code < http.StatusMultipleChoices {
				answered++
			}
		}
	}
	if answered == 0 {
		t.Error("no read was answered, so the sweep reached no statement")
	}
	t.Logf("%d reads by two callers, %d of them answered", len(routes), answered)
}

func TestNoWriteFailsForACallerWhoLostItsTarget(t *testing.T) {
	t.Parallel()
	world := newCompatibilityWorld(t, true)
	drives := map[string][]compatibilityDrive{}
	for _, family := range compatibilityDrives(t) {
		for _, drive := range family {
			name := drive.route.Method + " " + drive.route.Pattern
			drives[name] = append(drives[name], drive)
		}
	}
	routes := untilPrivateRoutes(t, world.tour.Served, false, func(name string) bool { return len(drives[name]) > 0 })
	testserver.SeedMember(t, world.tour.Database, (*api.ServerDepsForTest(world.tour.Served)), apitest.EveryProjectsHolder, string(model.MemberFull), "")
	reached := 0
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		for _, drive := range drives[name] {
			sent := drive.setup(t, world.tour)
			world.server.AwaitWork(t)
			restore := world.loseEveryProject(t)
			answer := world.Serve(t, drive.route, sent)
			world.server.AwaitWork(t)
			restore()
			if answer.Code >= http.StatusInternalServerError {
				t.Errorf("%s answers %d %s", drive.name, answer.Code, apitest.CutBody(answer.Body.String()))
			}
			reached++
		}
	}
	t.Logf("%d writes of %d routes, each with its target hidden just before it was sent", reached, len(routes))
}

func (world *compatibilityWorld) loseEveryProject(t *testing.T) func() {
	t.Helper()
	database := world.tour.Database
	var projects, grants string
	if err := database.Pool.QueryRow(t.Context(), `select
		(select jsonb_agg(jsonb_build_object('key', key, 'owner', owner, 'visibility', visibility)) from projects)::text,
		(select coalesce(jsonb_agg(to_jsonb(a)), '[]') from project_access a)::text`).Scan(&projects, &grants); err != nil {
		t.Fatalf("read who holds the projects: %v", err)
	}
	apitest.SeedExec(t, database, "drop every grant", `delete from project_access`)
	apitest.SeedExec(t, database, "give every project away", `update projects set owner = $1, visibility = $2`, apitest.EveryProjectsHolder, model.ProjectPrivate)
	return func() {
		t.Helper()
		apitest.SeedExec(t, database, "give the projects back", `update projects p set owner = kept.owner, visibility = kept.visibility
			from jsonb_to_recordset($1::jsonb) as kept(key text, owner text, visibility text) where kept.key = p.key`, projects)
		apitest.SeedExec(t, database, "drop the grants written since", `delete from project_access`)
		apitest.SeedExec(t, database, "restore every grant", `insert into project_access select g.* from jsonb_populate_recordset(null::project_access, $1::jsonb) g
			join projects p on p.key = g.project_key`, grants)
	}
}
