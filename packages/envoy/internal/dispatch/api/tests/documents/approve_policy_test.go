//go:build testhooks

package documents_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func policyRow(name string, version core.ApiVersionForTest, next core.SuccessorForTest, body core.RequestBodyForTest) core.ApiRouteForTest {
	method, pattern, _ := strings.Cut(name, " ")
	return *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: pattern, Body: body}, Version: version, Successor: next, Columns: version == core.ApiV2ForTest})
}

func policyTable() []core.ApiRouteForTest {
	states := core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{
		"approved": reflect.TypeFor[struct{}](), "denied": reflect.TypeFor[struct{}](), "dismissed": reflect.TypeFor[struct{}](),
	}}
	undecoded := policyRow("PUT /api/v2/old/{id}/state", core.ApiV2ForTest, core.SuccessorForTest{}, states)
	undecoded.OfINFRA979 = true
	return []core.ApiRouteForTest{
		policyRow("POST /api/v1/things/{id}/review", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPost, "/things/{id}/reviews"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/approve", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/deny", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/dismiss", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), core.RequestBodyForTest{}),
		policyRow("DELETE /api/v1/plain", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodDelete, "/plain"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/old/{id}/approve", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPut, "/old/{id}/state"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/gone", core.ApiV1ForTest, core.DeletedForForTest(http.MethodPost, "/things/{id}/reviews"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/elsewhere", core.ApiV1ForTest, core.SuccessorIsForTest(http.MethodPost, "/missing"), core.RequestBodyForTest{}),
		policyRow("POST /api/v1/unrelated", core.ApiV1ForTest, core.SuccessorForTest{}, core.RequestBodyForTest{}),
		policyRow("POST /api/v2/things/{id}/reviews", core.ApiV2ForTest, core.SuccessorForTest{}, core.RequestBodyForTest{Kind: core.BodyJSONForTest}),
		policyRow("PUT /api/v2/things/{id}/state", core.ApiV2ForTest, core.SuccessorForTest{}, states),
		policyRow("DELETE /api/v2/plain", core.ApiV2ForTest, core.SuccessorForTest{}, core.RequestBodyForTest{}),
		undecoded,
	}
}

func TestTheApprovePolicyStampsTheRowsTheListNames(t *testing.T) {
	t.Parallel()
	table := policyTable()
	list := []asks.ApproveRouteForTest{
		*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review"}),
		*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "approved"}),
		*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/deny", State: "denied", ApprovalsOnly: true}),
		*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}),
	}
	if faults := asks.ApplyApprovePolicyForTest(table, list); len(faults) != 0 {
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
		list   []asks.ApproveRouteForTest
		faults []string
	}{
		{"a route the table does not mount", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"})}, []string{"POST /api/v1/nowhere"}},
		{"a route that is no /api/v1 route", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v2/things/{id}/reviews"})}, []string{"POST /api/v2/things/{id}/reviews"}},
		{"a route listed twice", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}), *asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})}, []string{"DELETE /api/v1/plain"}},
		{"a route with no successor", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"})}, []string{"POST /api/v1/unrelated"}},
		{"a route whose successor is deleted", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/gone"})}, []string{"POST /api/v1/gone"}},
		{"a route whose successor the table does not mount", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/elsewhere"})}, []string{"POST /api/v1/elsewhere"}},
		{"a state for a successor that takes none", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review", State: "approved"})}, []string{"POST /api/v1/things/{id}/review"}},
		{"a state for a successor the decoder does not read", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/old/{id}/approve", State: "approved"})}, []string{"POST /api/v1/old/{id}/approve"}},
		{"a state the successor does not declare", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "settled"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{"no state for a successor that takes several", []asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{
			"every fault, sorted",
			[]asks.ApproveRouteForTest{*asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"}), *asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"}), *asks.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})},
			[]string{"POST /api/v1/nowhere", "POST /api/v1/unrelated"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			table := policyTable()
			faults := asks.ApplyApprovePolicyForTest(table, test.list)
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
