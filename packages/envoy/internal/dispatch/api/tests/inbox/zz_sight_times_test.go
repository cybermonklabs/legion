package inbox_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

func TestTimeOfSight(t *testing.T) {
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	start := time.Now()
	if _, err := listseed.Seed(t.Context(), rig.database.Pool, listseed.TestSizes()); err != nil {
		t.Fatal(err)
	}
	t.Logf("TIMES the seed took %s", time.Since(start))
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	project := fmt.Sprintf(`case when i %% 10 = 0 then '%s' else '%s' end`, countsPrivateProject, countsPublicProject)
	sessions := fmt.Sprintf(`(select 'ses-list-' || lpad(i::text, 5, '0') as id, %s as project from generate_series(0, %d) i) s`, project, listseed.TestSizes().Sessions-1)
	for _, statement := range []string{
		`insert into session_projects (session_id, project_key) select id, project from ` + sessions + ` on conflict do nothing`,
		`insert into session_owners (session_id, login) select id, 'alice' from ` + sessions + ` on conflict do nothing`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into route_roster_session_projects (id, projects) select true, jsonb_object_agg(id, jsonb_build_array(project)) from ` + sessions + `
			on conflict (id) do update set projects = excluded.projects`,
	} {
		apitest.SeedExec(t, rig.database, "the sessions' projects", statement)
	}
	login := listseed.Login(1)
	testserver.SeedMember(t, rig.database, rig.deps, login, "full", "")
	if _, err := rig.database.Pool.Exec(t.Context(), `vacuum analyze`); err != nil {
		t.Fatal(err)
	}
	measure := func(when string, send func(path string) *httptest.ResponseRecorder, paths ...string) {
		t.Helper()
		for _, path := range paths {
			var times []time.Duration
			spent, status, size := time.Duration(0), 0, 0
			for len(times) < 10 && (len(times) < 2 || spent < 8*time.Second) {
				start := time.Now()
				answer := send(path)
				times = append(times, time.Since(start))
				spent += times[len(times)-1]
				status, size = answer.Code, answer.Body.Len()
			}
			first := times[0]
			slices.Sort(times)
			t.Logf("TIMES %s | %s | median %s | slowest %s | first %s | %d requests, status %d, %d bytes", when, path, times[len(times)/2], times[len(times)-1], first, len(times), status, size)
			if times[len(times)/2] < 150*time.Millisecond {
				continue
			}
			before := sent.StatementCount()
			send(path)
			for _, statement := range sent.StatementsSince(before) {
				if strings.Contains(statement.SQL, "user_agent_") {
					_, raw := apitest.AnalyzeSent(t, rig.database, statement)
					t.Logf("PLAN %s | %s | %s", when, path, raw)
				}
			}
		}
	}
	browser := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	paths := []string{
		"/api/v2/me/marks?kind=message&limit=50", "/api/v2/me/marks?kind=message&limit=50&offset=6700",
		"/api/v2/me/marks?kind=agent&limit=50", "/api/v2/me/marks?kind=agent&limit=50&offset=8900",
		"/api/v1/me/agents/state",
	}
	measure("no private project, at the browser", browser, paths...)
	makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
	measure("outside the private project, at the browser", browser, paths...)
	agent := rig.agentOf(t, login, countsPublicProject)
	measure("outside the private project, their agent", func(path string) *httptest.ResponseRecorder { return agent(http.MethodGet, path, nil) }, paths...)
}
