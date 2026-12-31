//go:build testhooks

package documents_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func policyRow(name string, version core.ApiVersionForTest, next core.SuccessorForTest, body routing.RequestBody) core.ApiRouteForTest {
	method, pattern, _ := strings.Cut(name, " ")
	return *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: pattern, Body: body}, Version: version, Successor: next, Columns: version == core.ApiV2ForTest})
}

func policyTable() []core.ApiRouteForTest {
	states := routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
		"approved": reflect.TypeFor[struct{}](), "denied": reflect.TypeFor[struct{}](), "dismissed": reflect.TypeFor[struct{}](),
	}}
	undecoded := policyRow("PUT /api/v2/old/{id}/state", core.ApiV2ForTest, core.SuccessorForTest{}, states)
	undecoded.Undecoded = true
	return []core.ApiRouteForTest{
		policyRow("POST /api/v1/things/{id}/review", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPost, "/things/{id}/reviews"), routing.RequestBody{}),
		policyRow("POST /api/v1/things/{id}/approve", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), routing.RequestBody{}),
		policyRow("POST /api/v1/things/{id}/deny", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), routing.RequestBody{}),
		policyRow("POST /api/v1/things/{id}/dismiss", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), routing.RequestBody{}),
		policyRow("DELETE /api/v1/plain", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodDelete, "/plain"), routing.RequestBody{}),
		policyRow("POST /api/v1/old/{id}/approve", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/old/{id}/state"), routing.RequestBody{}),
		policyRow("POST /api/v1/gone", core.ApiV1ForTest, core.DeletedForForTest(http.MethodPost, "/things/{id}/reviews"), routing.RequestBody{}),
		policyRow("POST /api/v1/elsewhere", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPost, "/missing"), routing.RequestBody{}),
		policyRow("POST /api/v1/unrelated", core.ApiV1ForTest, core.SuccessorForTest{}, routing.RequestBody{}),
		policyRow("POST /api/v2/things/{id}/reviews", core.ApiV2ForTest, core.SuccessorForTest{}, routing.RequestBody{Kind: routing.BodyJSON}),
		policyRow("PUT /api/v2/things/{id}/state", core.ApiV2ForTest, core.SuccessorForTest{}, states),
		policyRow("DELETE /api/v2/plain", core.ApiV2ForTest, core.SuccessorForTest{}, routing.RequestBody{}),
		undecoded,
	}
}

func TestTheApprovePolicyStampsTheRowsTheListNames(t *testing.T) {
	t.Parallel()
	table := policyTable()
	list := []core.ApproveRouteForTest{
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review"}),
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "approved"}),
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/deny", State: "denied", ApprovalsOnly: true}),
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}),
	}
	if faults := core.ApplyApprovePolicyForTest(table, list); len(faults) != 0 {
		t.Fatalf("the faults of a list that maps onto the table = %q; want none", faults)
	}
	type stamp struct {
		only   bool
		states []string
		asks   bool
	}
	want := map[string]stamp{
		"POST /api/v1/things/{id}/review":  {only: true},
		"POST /api/v1/things/{id}/approve": {only: true},
		"POST /api/v1/things/{id}/deny":    {only: true, asks: true},
		"DELETE /api/v1/plain":             {only: true},
		"POST /api/v2/things/{id}/reviews": {only: true},
		"PUT /api/v2/things/{id}/state":    {only: true, states: []string{"approved", "denied"}, asks: true},
		"DELETE /api/v2/plain":             {only: true},
	}
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		got, expected := stamp{route.ApproveOnly, route.ApproveStates, route.ApproveApprovalAsks}, want[name]
		if got.only != expected.only || got.asks != expected.asks || !slices.Equal(got.states, expected.states) {
			t.Errorf("%s is stamped %+v; want %+v", name, got, expected)
		}
	}
}

func TestTheApprovePolicyRefusesAListThatDoesNotMapOntoTheTable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		list   []core.ApproveRouteForTest
		faults []string
	}{
		{"a route the table does not mount", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"})}, []string{"POST /api/v1/nowhere"}},
		{"a route that is no /api/v1 route", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v2/things/{id}/reviews"})}, []string{"POST /api/v2/things/{id}/reviews"}},
		{"a route listed twice", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}), *core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})}, []string{"DELETE /api/v1/plain"}},
		{"a route with no successor", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"})}, []string{"POST /api/v1/unrelated"}},
		{"a route whose successor is deleted", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/gone"})}, []string{"POST /api/v1/gone"}},
		{"a route whose successor the table does not mount", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/elsewhere"})}, []string{"POST /api/v1/elsewhere"}},
		{"a state for a successor that takes none", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review", State: "approved"})}, []string{"POST /api/v1/things/{id}/review"}},
		{"a state for a successor the decoder does not read", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/old/{id}/approve", State: "approved"})}, []string{"POST /api/v1/old/{id}/approve"}},
		{"a state the successor does not declare", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "settled"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{"no state for a successor that takes several", []core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{
			"every fault, sorted",
			[]core.ApproveRouteForTest{*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"}), *core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"}), *core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})},
			[]string{"POST /api/v1/nowhere", "POST /api/v1/unrelated"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			table := policyTable()
			faults := core.ApplyApprovePolicyForTest(table, test.list)
			if len(faults) != len(test.faults) {
				t.Fatalf("the faults = %q; want one for each of %q", faults, test.faults)
			}
			for index, fault := range faults {
				if !strings.HasPrefix(fault, test.faults[index]) {
					t.Errorf("fault %d = %q; want one naming %s", index, fault, test.faults[index])
				}
			}
			for _, route := range table {
				if route.ApproveOnly || route.ApproveStates != nil || route.ApproveApprovalAsks {
					t.Errorf("%s %s is stamped although the list was refused", route.Method, route.Pattern)
				}
			}
		})
	}
}
