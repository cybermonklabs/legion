//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheListOfResultsHoldsACarriedPassWhereItsWordsAreSeen carries two passes over two pushes, one that an outsider sees
// and one that they do not. On a request pool, with row security off and on, now and at a past time, a member finds every result
// in the list, in its count and by its id, and the outsider those alone whose words they see.
func TestTheListOfResultsHoldsACarriedPassWhereItsWordsAreSeen(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	results := newHiddenResults(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	shown := []string{results.record(t, results.parent, "both", shownResultRun).ID}
	hidden := []string{results.record(t, results.child, "both", hiddenResultRun).ID, results.record(t, results.child, "hidden", hiddenResultRun).ID}
	carry := func(check, login, from, to string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost, "/api/v1/issues/"+results.parent+"/result-carries",
			map[string]any{"check": check, "commit": to, "carried_from": from, "reason": "The push changes a comment alone."}, login)
		apitest.RequireTaken(t, login+" carries "+check, answer, http.StatusCreated)
		return apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.ID
	}
	for at, push := range [][2]string{{apitest.FormerA, apitest.FormerB}, {apitest.FormerB, apitest.FormerC}} {
		apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(push[0], push[1], 10*(at+1)))
		shown = append(shown, carry("both", apitest.SightOutsider, push[0], push[1]))
		hidden = append(hidden, carry("hidden", apitest.SightControl, push[0], push[1]))
	}

	get := func(path, reader string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path, nil, reader)
	}
	cut := apitest.DatabaseCut(t, results.Rig.Database)
	apitest.AwaitDatabasePast(t, results.Rig.Database, cut.Time())
	times := map[string]func(string) string{
		"now":            func(path string) string { return path },
		"at a past time": func(path string) string { return testserver.WithAsOf(t, path, cut) },
	}
	readers := map[string][]string{apitest.SightControl: slices.Concat(shown, hidden), apitest.SightOutsider: shown}
	asRequest := func(route, state string, send func()) {
		t.Helper()
		ran := &storetest.RequestRoles{}
		roles.Store(ran)
		send()
		ran.Require(t, route+" while row security is "+state, store.RequestRole)
	}
	for _, state := range []string{"off", "on"} {
		if state == "on" {
			storetest.TurnRowSecurityOn(t, results.Rig.Database)
		}
		for when, at := range times {
			asRequest("GET /api/v2/results "+when, state, func() {
				for reader, sees := range readers {
					answer := get(at("/api/v2/results?issue="+results.parent), reader)
					apitest.RequireTaken(t, "list the results as "+reader, answer, http.StatusOK)
					list := apitest.DecodeBody[struct {
						Items []struct{ ID string }
						Total int
					}](t, answer)
					listed := []string{}
					for _, row := range list.Items {
						listed = append(listed, row.ID)
					}
					slices.Sort(listed)
					if want := slices.Sorted(slices.Values(sees)); !slices.Equal(listed, want) || list.Total != len(want) {
						t.Errorf("while row security is %s, %s reads %s the results %v of %d, want %v", state, reader, when, listed, list.Total, want)
					}
					if reader == apitest.SightOutsider {
						results.hides(t, "the list "+when+" while row security is "+state, answer, hidden...)
					}
				}
			})
			asRequest("GET /api/v2/results/{id} "+when, state, func() {
				for reader, sees := range readers {
					for _, id := range slices.Concat(shown, hidden) {
						want := http.StatusNotFound
						if slices.Contains(sees, id) {
							want = http.StatusOK
						}
						if one := get(at("/api/v2/results/"+id), reader); one.Code != want {
							t.Errorf("while row security is %s, %s reads %s the result %s as %d %s, want %d", state, reader, when, id, one.Code, one.Body, want)
						}
					}
				}
			})
		}
	}
}
