//go:build testhooks

package routes_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachPastReadOnTheRequestPoolAnswersAsOnTheOwnersPool sends each read that answers a past time and runs on the request
// pool, at one past time, to a server without such a pool and to one beside it, as a full member of every project, as a full
// member outside a private one and as a limited member. Both servers answer the same in each state of row security. A read that
// moves is in it as soon as its declaration sets OnRequestPool.
func TestEachPastReadOnTheRequestPoolAnswersAsOnTheOwnersPool(t *testing.T) {
	t.Parallel()
	const outsider, limited = "erin@example.com", "dave@example.com"
	rig := testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedAnsweredThenResolved(t, rig.Handler, rig.Database)
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	for _, person := range []string{outsider, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.AsOfOtherProject)

	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	onRequestPool := http.NewServeMux()
	beside := testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)(onRequestPool, t.Context(), rig.Deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, beside) })
	table := apptest.ReadOnlyTable()
	moved := map[string]bool{}
	for _, route := range core.RoutesAndEntries(table) {
		moved[apptest.RouteName(route)] = route.OnRequestPool
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.AsOfProject)
	}
	compared := 0
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, row := range testserver.AsOfEqualityRows {
			if !moved[row.Route] {
				continue
			}
			for _, read := range row.ReadsAt(t, table, world) {
				target := testserver.WithAsOf(t, read.Target, cut)
				for _, login := range []string{apitest.BrokerTestPerson, outsider, limited} {
					want := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
					got := apitest.DispatchRequest(t, onRequestPool, http.MethodGet, target, nil, login)
					if want.Code != http.StatusOK {
						t.Errorf("%s as %s answers %d %s, want 200", target, login, want.Code, apitest.CutBody(want.Body.String()))
					}
					if difference := apitest.AnswerDifference(got, want, nil, nil); difference != "" {
						t.Errorf("while %s, %s as %s, with the answer on the request pool as the read-only one: %s", state.Name, target, login, difference)
					}
					compared++
				}
			}
		}
	})
	if compared == 0 {
		t.Error("no read at a past time was compared, want each that runs on the request pool")
	}
}
