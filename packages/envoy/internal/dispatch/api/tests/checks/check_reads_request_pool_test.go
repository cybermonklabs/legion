//go:build testhooks

package checks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAReadOfChecksAnswersTheSameOnBothPools reads the checks of an issue, which an issue of a private project runs too, by both
// routes and in each of their forms: whole, the standing results alone, at one commit and at a past time. In each state of row
// security every caller gets from the request pool what the server's own pool answers.
func TestAReadOfChecksAnswersTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	const agent = "an agent"
	world := newResultWorld(t, nil, storetest.RequestAsReleased)
	world.carry(t, "private", apitest.BrokerTestPerson, privateRun)
	world.MakePrivate(t)
	world.carry(t, "both", poolOutsider, openRun)
	answer := apitest.LiveNamedToken(world.Caller.Jkt)
	answer.Session = apitest.BrokerTestSession
	world.Broker.Says(agent, answer)
	past := "?as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	forms := map[string][]string{resultsRoute: {"", "?results=standing", "?at=" + apitest.FormerB, past}, checksRoute: {"", "?at=" + apitest.FormerB, past}}
	onTheServers := testserver.OnTheServersPool(t, world.Served, resultsRoute, checksRoute)
	limit := func() {
		testserver.SeedMember(t, world.Database, world.Deps, poolLimited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, world.Database, &world.roles, limit, func(state testserver.RowSecurityState) {
		for route, queries := range forms {
			state.RequireRole(t, route, func() {
				for _, caller := range []resultCaller{
					{name: "a member of the private project", person: apitest.BrokerTestPerson, sees: true},
					{name: "a full member outside it", person: poolOutsider},
					{name: "another member outside it", person: poolLimited},
					{name: agent, token: agent},
				} {
					for _, query := range queries {
						what := route + query + " by " + caller.name + ", while " + state.Name
						asked := strings.Replace(route, "{key}", world.parent, 1) + query
						got := world.send(t, world.Handler, caller, asked, "", "", nil)
						want := world.send(t, onTheServers, caller, asked, "", "", nil)
						apitest.RequireTaken(t, what, want, http.StatusOK)
						if got.Code != want.Code || got.Body.String() != want.Body.String() {
							t.Errorf("%s: %d %s, want what the server's own pool answers: %d %s", what, got.Code, got.Body, want.Code, want.Body)
						}
						if shows := strings.Contains(got.Body.String(), privateRun); shows != caller.sees {
							t.Errorf("%s shows the run of the private project: %t, want %t: %s", what, shows, caller.sees, got.Body)
						}
					}
				}
			})
		}
	})
}
