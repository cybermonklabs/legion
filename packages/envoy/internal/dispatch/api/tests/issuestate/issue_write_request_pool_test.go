//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAChildsWholeHistoryDecidesItsManagersTodoOnTheRequestPool has the managing architect set a child to todo, with the route
// as it stands and on the request pool, where no request finds what happened to the child before. A child that ran or that a
// person paused stays where it is, and one that the architect parked itself goes back to work, on both.
func TestAChildsWholeHistoryDecidesItsManagersTodoOnTheRequestPool(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.ChildStatusRigOn(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	patch := func(as apitest.LegionCredential, child, status string) (answer string, code int) {
		t.Helper()
		response := as.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": status})
		return strings.ReplaceAll(response.Body.String(), child, "<the child>"), response.Code
	}
	histories := []struct {
		name string
		make func() string
		want int
	}{
		{"a child that ran", func() string {
			child := rig.Issue(t, nil, root, "in_progress")
			testserver.SetChildStatusAsPerson(t, rig, child, "triage")
			return child
		}, http.StatusForbidden},
		{"a child that a person paused", func() string {
			child := rig.Issue(t, nil, root, "in_progress")
			testserver.SetChildStatusAsPerson(t, rig, child, "backlog")
			return child
		}, http.StatusForbidden},
		{"a child that a person paused before the architect parked it", func() string {
			child := rig.Issue(t, nil, root, "in_progress")
			testserver.SetChildStatusAsPerson(t, rig, child, "backlog")
			testserver.SetChildStatusAsPerson(t, rig, child, "in_progress")
			if answer, code := patch(architect, child, "backlog"); code != http.StatusOK {
				t.Fatalf("the architect parks %s: %d %s", child, code, answer)
			}
			return child
		}, http.StatusForbidden},
		{"a child that the architect parked", func() string {
			child := rig.Issue(t, nil, root, "in_progress")
			if answer, code := patch(architect, child, "backlog"); code != http.StatusOK {
				t.Fatalf("the architect parks %s: %d %s", child, code, answer)
			}
			return child
		}, http.StatusOK},
	}
	const states = 3
	type pair struct{ system, request string }
	children := make([][states]pair, len(histories))
	for index, history := range histories {
		for state := range states {
			children[index][state] = pair{history.make(), history.make()}
		}
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	var newest int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	storetest.HideFromRequests(t, rig.Database, "events", fmt.Sprintf("id <= %d", newest))

	system := rig.Handler
	onRequests := testserver.MovedToRequests(t, rig.Served, system, &roles, "PATCH /api/v2/issues/{key}")
	at := 0
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, "dave@example.com", "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for index, history := range histories {
			what := "while " + state.Name + ", todo for " + history.name
			child := children[index][at]
			want, code := patch(architect, child.system, "todo")
			if code != history.want {
				t.Errorf("%s answers %d %s on the system pool, want %d", what, code, want, history.want)
			}
			state.RequireRole(t, what, func() {
				rig.Handler = onRequests
				defer func() { rig.Handler = system }()
				got, code := patch(architect, child.request, "todo")
				if code != history.want || code != http.StatusOK && got != want {
					t.Errorf("%s answers %d %s on the request pool, want %d %s", what, code, got, history.want, want)
				}
			})
		}
		at++
	})
}
