//go:build testhooks

package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const heldGroups = 4

// Every /api/v2 row in the problem form is held to its policy (apiRoute.refusalPolicy) by the
// requests that reach it: each step's own request and the refusals the tour draws of each step (a
// query key the route does not declare, each path value naming no stored object, no credential,
// and tourRefusals). Each request carries a receiver of the violations its writes make (sendHeld),
// so a handler that writes a code its row does not declare, or a layer that writes one the
// document does not name for its row, fails the request's subtest, naming the route, the scope of
// the write and the code. A row in the problem form that no request reaches fails too. The requests
// run in heldGroups subtests beside each other, each on a route tour of its own, which keeps the
// case within the 60-second cap of a Bazel test case. A row in the plain form is held to no policy.
func TestEveryV2RowsHandlerIsHeldToItsRefusals(t *testing.T) {
	t.Parallel()
	rows := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
		if route.refusalPolicy() != nil {
			rows[route.Method+" "+route.Pattern] = route
		}
	}
	first := map[string]tourStep{}
	var steps []tourStep
	for _, step := range tourSteps() {
		if _, held := rows[step.route()]; !held {
			continue
		}
		steps = append(steps, step)
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
	}
	var unreached []string
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		if _, stepped := first[name]; !stepped {
			unreached = append(unreached, name)
		}
	}
	if len(unreached) > 0 {
		t.Errorf("no request of this test reaches %d /api/v2 rows in the problem form:\n\t%s\nGive each its step of the route tour.",
			len(unreached), strings.Join(unreached, "\n\t"))
	}
	var refused []string
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		if _, held := first[name]; held {
			refused = append(refused, name)
		}
	}
	t.Logf("%d rows in the problem form, %d steps and %d routes of tourRefusals reach them", len(rows), len(steps), len(refused))

	for group := range heldGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, heldGroups), func(t *testing.T) {
			t.Parallel()
			if len(steps) == 0 {
				return
			}
			tour := newRouteTour(t)
			for index := group; index < len(steps); index += heldGroups {
				step := steps[index]
				t.Run(step.name(), func(t *testing.T) { holdStep(t, tour, rows[step.route()], step) })
			}
			for index := group; index < len(refused); index += heldGroups {
				name := refused[index]
				for _, refusal := range tourRefusals[name] {
					t.Run(name+": "+refusal.Name, func(t *testing.T) {
						tour, setup := first[name].setup(t, tour)
						refuseHeld(t, tour, rows[name], refusal.Change(t, tour, setup), refusal.Code)
					})
				}
			}
		})
	}
}

func holdStep(t *testing.T, tour *routeTour, route apiRoute, step tourStep) {
	tour, setup := step.setup(t, tour)
	t.Run("its own request", func(t *testing.T) {
		if response := sendHeld(t, tour, route, setup); response.Code != step.Status {
			t.Errorf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
		}
	})
	t.Run("an undeclared query key", func(t *testing.T) {
		request := setup
		request.Query = withQueryValue(request.Query, "zz_undeclared", "1")
		sendHeld(t, tour, route, request)
	})
	for _, missing := range step.Missing {
		t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
			refuseHeld(t, tour, route, missing.naming(t, tour, route, setup), missing.Code)
		})
	}
	if route.Caller.Kind != callerNone {
		t.Run("no credential", func(t *testing.T) {
			request := setup
			request.As = tourCaller{}
			refuseHeld(t, tour, route, request, cmp.Or(step.NoCredential, apicode.NoIdentity))
		})
	}
}

func refuseHeld(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, want apicode.Code) {
	t.Helper()
	response := sendHeld(t, tour, route, request)
	if code, _ := refusalOf(t, response); code != want.Name() || response.Code != want.Status() {
		t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
}

func sendHeld(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) *httptest.ResponseRecorder {
	t.Helper()
	var heard struct {
		sync.Mutex
		violations []apirefusal.Violation
	}
	sending := tour.request(t, route, request, "")
	sending = sending.WithContext(apirefusal.WithViolationReport(sending.Context(), func(violation apirefusal.Violation) {
		heard.Lock()
		defer heard.Unlock()
		heard.violations = append(heard.violations, violation)
	}))
	response := tour.serve(sending)
	heard.Lock()
	defer heard.Unlock()
	for _, violation := range heard.violations {
		t.Errorf("%s: the %s wrote %s: %s", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	return response
}
