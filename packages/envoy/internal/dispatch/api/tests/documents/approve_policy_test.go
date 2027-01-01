//go:build testhooks

package documents_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func TestTheApprovePolicyRefusesAGrantItsRouteCannotHold(t *testing.T) {
	t.Parallel()
	review := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/things/{id}/reviews", Versions: routing.OnlyV2, ApproveOnly: true,
		Body: routing.RequestBody{Kind: routing.BodyJSON},
	}
	state := core.RouteRowForTest{
		Method: http.MethodPut, Pattern: "/things/{id}/state", Versions: routing.OnlyV2, ApproveOnly: true, ApproveStates: []string{"approved", "denied"},
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
			"approved": reflect.TypeFor[struct{}](), "denied": reflect.TypeFor[struct{}](), "dismissed": reflect.TypeFor[struct{}](),
		}},
	}
	const reviewRoute, stateRoute = "POST /api/v2/things/{id}/reviews", "PUT /api/v2/things/{id}/state"
	with := func(row core.RouteRowForTest, change func(*core.RouteRowForTest)) core.RouteRowForTest {
		change(&row)
		return row
	}
	stateless := with(state, func(row *core.RouteRowForTest) { row.ApproveStates = nil })
	for _, test := range []struct {
		name   string
		rows   []core.RouteRowForTest
		faults []string
	}{
		{"grants their routes hold", []core.RouteRowForTest{review, state, with(state, func(row *core.RouteRowForTest) { row.ApproveApprovalAsks = true })}, nil},
		{"routes with no grant", []core.RouteRowForTest{
			with(review, func(row *core.RouteRowForTest) { row.ApproveOnly = false }), with(stateless, func(row *core.RouteRowForTest) { row.ApproveOnly = false }),
		}, nil},
		{"no state for a route that takes several", []core.RouteRowForTest{stateless}, []string{stateRoute}},
		{"a state for a route that takes none", []core.RouteRowForTest{with(review, func(row *core.RouteRowForTest) { row.ApproveStates = []string{"approved"} })}, []string{reviewRoute}},
		{"a state for a route the decoder does not read", []core.RouteRowForTest{with(state, func(row *core.RouteRowForTest) { row.Undecoded = true })}, []string{stateRoute}},
		{"a state the route does not declare", []core.RouteRowForTest{with(state, func(row *core.RouteRowForTest) { row.ApproveStates = []string{"approved", "settled"} })}, []string{stateRoute}},
		{"states with no grant", []core.RouteRowForTest{with(state, func(row *core.RouteRowForTest) { row.ApproveOnly = false })}, []string{stateRoute}},
		{"the approval asks alone with no grant", []core.RouteRowForTest{with(stateless, func(row *core.RouteRowForTest) { row.ApproveOnly, row.ApproveApprovalAsks = false, true })}, []string{stateRoute}},
		{"every fault, sorted", []core.RouteRowForTest{stateless, with(review, func(row *core.RouteRowForTest) { row.ApproveStates = []string{"approved"} })}, []string{reviewRoute, stateRoute}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var table []core.ApiRouteForTest
			for _, row := range test.rows {
				table = append(table, requestkit.MountRowForTest(row)...)
			}
			faults := asks.ApprovePolicyFaults(table)
			if len(faults) != len(test.faults) {
				t.Fatalf("the faults = %q; want one for each of %q", faults, test.faults)
			}
			for index, fault := range faults {
				if !strings.HasPrefix(fault, test.faults[index]+" ") {
					t.Errorf("fault %d = %q; want one naming %s", index, fault, test.faults[index])
				}
			}
		})
	}
}
