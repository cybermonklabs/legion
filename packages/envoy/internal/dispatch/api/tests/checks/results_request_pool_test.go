//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheResultsAnswerTheSameInEachStateOfRowSecurity reads the results of one issue beside a request pool: with row security
// off, with it off and a member limited, and with it on. Each caller gets their own list, its count, where each result stands
// and each result by its id, the same in all three, and the database role shows that the statements ran as a request. At the
// end one result is hidden from the role of requests, and it is gone from the list, from the count and by its id.
func TestTheResultsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newSharedCheckRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "full", "")
	get := func(login, target string) *httptest.ResponseRecorder {
		return rig.Send(t, http.MethodGet, target, nil, login)
	}
	forms := [][]string{nil, {"include", "standing"}, {"include", "standing", "at", apitest.HeadCommit}, {"limit", "1"}, {"limit", "0"}}
	whole, own := rig.every(), []string{rig.last, rig.first}
	answered := map[string]string{}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() { rig.MakeRestricted(t, apitest.AccessRestricted) }, func(state testserver.RowSecurityState) {
		requireAsBefore := func(what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			got := fmt.Sprint(answer.Code, " ", answer.Body)
			if before, seen := answered[what]; seen && got != before {
				t.Errorf("while %s, %s answers\n\t%s\nwant what it answered before\n\t%s", state.Name, what, got, before)
			}
			answered[what] = got
		}
		callers := map[string][]string{apitest.AccessOwner: whole, apitest.AccessFull: own, apitest.AccessRestricted: own}
		state.RequireRole(t, "GET /api/v2/results", func() {
			for login, sees := range callers {
				for _, form := range forms {
					answer := get(login, resultsListPath(rig.seen, form...))
					requireAsBefore(fmt.Sprintf("the list %v of %s", form, login), answer)
					if listed := readResultsList(t, answer); listed.Total != len(sees) || !slices.Equal(listed.ids(), sees[:len(listed.Items)]) || form == nil && len(listed.Items) != len(sees) {
						t.Errorf("while %s, %s reads %v of %d with %v, want %v", state.Name, login, listed.ids(), listed.Total, form, sees)
					}
				}
			}
		})
		state.RequireRole(t, "GET /api/v2/results/{id}", func() {
			for login, sees := range callers {
				missing := get(login, "/api/v2/results/"+uuid.NewString())
				apitest.RequireRefused(t, missing, http.StatusNotFound, "RESULT_NOT_FOUND")
				for _, id := range whole {
					for _, form := range []string{"", "?include=standing"} {
						answer := get(login, "/api/v2/results/"+id+form)
						requireAsBefore("the result "+id+form+" of "+login, answer)
						switch held := slices.Contains(sees, id); {
						case held && answer.Code != http.StatusOK:
							t.Errorf("while %s, %s reads the result %s as %d %s, want it", state.Name, login, id, answer.Code, answer.Body)
						case !held && (answer.Code != missing.Code || answer.Body.String() != missing.Body.String()):
							t.Errorf("while %s, %s reads the result %s as %d %s, want what an id that no result has answers, %s", state.Name, login, id, answer.Code, answer.Body, missing.Body)
						}
					}
				}
			}
		})
	})
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		standing := readResultsList(t, get(login, resultsListPath(rig.seen, "include", "standing")))
		for _, row := range standing.Items {
			if row["check_removed"] != false || row["commit_stands"] == nil {
				t.Errorf("%s reads the result %v with no standing: %v", login, row["id"], row)
			}
			if one := apitest.DecodeBody[map[string]any](t, get(login, "/api/v2/results/"+row["id"].(string)+"?include=standing")); !reflect.DeepEqual(one, row) {
				t.Errorf("%s reads the result %v as\n\t%v\nwant its row of the list\n\t%v", login, row["id"], one, row)
			}
		}
	}

	storetest.HideFromRequests(t, rig.Database, "check_results", "id = '"+rig.last+"'")
	left := slices.DeleteFunc(slices.Clone(whole), func(id string) bool { return id == rig.last })
	for _, form := range forms[:2] {
		if listed := readResultsList(t, get(apitest.AccessOwner, resultsListPath(rig.seen, form...))); !slices.Equal(listed.ids(), left) || listed.Total != len(left) {
			t.Errorf("with %s hidden from the role of requests the list %v answers %v of %d, want %v", rig.last, form, listed.ids(), listed.Total, left)
		}
	}
	for _, form := range []string{"", "?include=standing"} {
		if answer := get(apitest.AccessOwner, "/api/v2/results/"+rig.last+form); answer.Code != http.StatusNotFound || strings.Contains(answer.Body.String(), rig.last) {
			t.Errorf("with the result hidden from the role of requests its id%s answers %d %s, want 404", form, answer.Code, answer.Body)
		}
	}
}
