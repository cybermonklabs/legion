package inbox_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
	sizes := listseed.TestSizes()
	if os.Getenv("FULL_SEED") == "" {
		sizes.IssueComments, sizes.DocumentComments, sizes.IssueEvents, sizes.SessionEvents, sizes.Asks = 50, 50, 50, 50, 50
		sizes.People[0], sizes.People[1].ThreadMarks, sizes.People[1].AskMarks = sizes.People[3], 20, 20
	}
	sizes.People[1].MessageMarks = 7500
	sizes.People = append(sizes.People, listseed.Person{Threads: 2250, ThreadSessions: 412, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 1700, AskMarks: 20})
	if _, err := listseed.Seed(t.Context(), rig.database.Pool, sizes); err != nil {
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
	people := map[string]string{"the load test's person": listseed.Login(1), "production's size": listseed.Login(len(sizes.People) - 1)}
	for _, login := range people {
		testserver.SeedMember(t, rig.database, rig.deps, login, "full", "")
	}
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
	paths := map[string][]string{}
	for who := range people {
		messages, agents := 6700, 8900
		if who == "production's size" {
			messages, agents = 1500, 320
		}
		paths[who] = []string{
			"/api/v2/me/marks?kind=message&limit=50", fmt.Sprintf("/api/v2/me/marks?kind=message&limit=50&offset=%d", messages),
			"/api/v2/me/marks?kind=agent&limit=50", fmt.Sprintf("/api/v2/me/marks?kind=agent&limit=50&offset=%d", agents),
			"/api/v1/me/agents/state",
		}
	}
	for _, private := range []bool{false, true} {
		when := "no private project"
		if private {
			makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
			when = "outside the private project"
		}
		for _, who := range []string{"production's size", "the load test's person"} {
			login := people[who]
			if private && who != "production's size" {
				paths[who] = paths[who][:2]
			}
			measure(who+", "+when+", at the browser", func(path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			}, paths[who]...)
			if private {
				agent := rig.agentOf(t, login, countsPublicProject)
				measure(who+", "+when+", their agent", func(path string) *httptest.ResponseRecorder { return agent(http.MethodGet, path, nil) }, paths[who]...)
			}
		}
	}
}
