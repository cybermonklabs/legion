//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheListOfResultsHoldsACarriedPassWhereItsWordsAreSeen carries two passes over two pushes, one that an outsider sees
// and one that they do not. On a request pool, with row security off and on, now and at a past time, a member finds every result
// in the list, in its count and by its id, and the outsider those alone whose words they see. At a past time the outsider
// finds no carried pass whose own pass started later.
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
	asRequest := func(what string, send func()) {
		t.Helper()
		ran := &storetest.RequestRoles{}
		roles.Store(ran)
		send()
		ran.Require(t, what, store.RequestRole)
	}
	cut := apitest.DatabaseCut(t, results.Rig.Database)
	apitest.AwaitDatabasePast(t, results.Rig.Database, cut.Time())
	now := func(path string) string { return path }
	past := func(path string) string { return testserver.WithAsOf(t, path, cut) }
	reads := func(when string, at func(path string) string, reader string, sees []string) {
		t.Helper()
		asRequest("the list "+when, func() {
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
				t.Errorf("%s, %s reads the results %v of %d, want %v", when, reader, listed, list.Total, want)
			}
			if reader == apitest.SightOutsider {
				results.hides(t, "the list "+when, answer, hidden...)
			}
		})
		asRequest("one result "+when, func() {
			for _, id := range slices.Concat(shown, hidden) {
				want, wantOfTheForm := http.StatusNotFound, http.StatusNotFound
				if slices.Contains(sees, id) {
					want, wantOfTheForm = http.StatusOK, http.StatusBadRequest
				}
				if one := get(at("/api/v2/results/"+id), reader); one.Code != want {
					t.Errorf("%s, %s reads the result %s as %d %s, want %d", when, reader, id, one.Code, one.Body, want)
				}
				if one := get(at("/api/v2/results/"+id+"?at="+apitest.FormerA), reader); one.Code != wantOfTheForm {
					t.Errorf("%s, %s reads the result %s with at and no standing as %d %s, want %d", when, reader, id, one.Code, one.Body, wantOfTheForm)
				}
			}
		})
	}
	for _, state := range []string{"off", "on"} {
		if state == "on" {
			storetest.TurnRowSecurityOn(t, results.Rig.Database)
		}
		for reader, sees := range map[string][]string{apitest.SightControl: slices.Concat(shown, hidden), apitest.SightOutsider: shown} {
			reads("now, while row security is "+state, now, reader, sees)
			reads("at a past time, while row security is "+state, past, reader, sees)
		}
	}
	apitest.SeedExec(t, results.Rig.Database, "start the pass after the time that is read",
		`update check_results set created_at = $2 where id = $1::uuid`, hidden[1], cut.Time().Add(time.Minute))
	reads("at a past time before the pass started", past, apitest.SightOutsider, shown)
}
