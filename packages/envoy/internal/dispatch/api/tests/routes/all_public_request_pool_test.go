//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// onRequestPoolUnderOwnerRules are the reads whose every statement, as their drive sends them, runs under an owner rule.
var onRequestPoolUnderOwnerRules = []string{"GET /api/v2/me/agent-tokens", "GET /api/v2/settings/new-issue"}

// TestAllPublicDeploymentUnchanged sends each read that runs on the request pool, as its drive does, to a server without such
// a pool and to one beside it, over one seeded database where every project is public. Both answer the same, with row
// security off and with it on. A read whose drive says that it answers FromMemory asks the request pool nothing, one of
// onRequestPoolUnderOwnerRules asks it as the tables' owner alone, and every other asks it in the role of requests. A read
// that moves is in it as soon as its declaration sets OnRequestPool.
func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t, apptest.RegisterModules)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	mux := http.NewServeMux()
	beside := testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)(mux, t.Context(), world.Rig.Deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, beside) })
	senders := []apitest.DriveSend{
		world.BrokerSend("the machine login's token", world.Writer),
		testserver.PersonalSend("a person's token", world.PersonalWriter),
	}
	table := apptest.ReadOnlyTable()
	inClass := func(route core.ApiRouteForTest) bool {
		return route.OnRequestPool && route.Method == http.MethodGet && !route.AtSecondAddress()
	}
	visits := apptest.VisitsOfEntries(t, true, inClass)
	testserver.InEachRowSecurityState(t, world.Raw, &roles, nil, func(state testserver.RowSecurityState) {
		for _, route := range core.RoutesAndEntries(table) {
			if !inClass(route) {
				continue
			}
			name := apptest.RouteName(route)
			drive, driven := driveOf(name)
			if !driven {
				t.Errorf("%s has no drive in ReadRowDrives, GetWriteDrives or MadeUpDrives", name)
				continue
			}
			target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
			send := func() {
				for _, sender := range senders {
					answers := make([]*httptest.ResponseRecorder, 2)
					for index, handler := range []http.Handler{world.Rig.Handler, mux} {
						answers[index] = httptest.NewRecorder()
						handler.ServeHTTP(answers[index], sender.Request(t, target))
					}
					want, got := answers[0], answers[1]
					if want.Code != max(drive.Status, http.StatusOK) {
						t.Errorf("%s as %s: %d %s", target, sender.Who, want.Code, apitest.CutBody(want.Body.String()))
					}
					if difference := apitest.AnswerDifference(got, want, drive.Volatile, nil); difference != "" {
						t.Errorf("while %s, %s as %s, with the answer beside a request pool as the read-only one: %s", state.Name, target, sender.Who, difference)
					}
				}
			}
			switch {
			case drive.FromMemory != "":
				state.RequireNoStatement(t, name, send)
			case slices.Contains(onRequestPoolUnderOwnerRules, name):
				state.RequireOwnerRules(t, name, send)
			default:
				state.RequireRole(t, name, send)
			}
			visits.Add(route)
		}
	})
}
