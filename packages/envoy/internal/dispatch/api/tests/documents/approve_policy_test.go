//go:build testhooks

package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func policyRow(name string, version api.ApiVersionForTest, next api.SuccessorForTest, body api.RequestBodyForTest) api.ApiRouteForTest {
	method, pattern, _ := strings.Cut(name, " ")
	return *api.NewApiRouteForTest(api.ApiRouteFieldsForTest{RouteRow: api.RouteRowForTest{Method: method, Pattern: pattern, Body: body}, Version: version, Successor: next, Columns: version == api.ApiV2ForTest})
}

func policyTable() []api.ApiRouteForTest {
	states := api.RequestBodyForTest{Kind: api.BodyStateUnionForTest, Arms: map[string]any{"approved": struct{}{}, "denied": struct{}{}, "dismissed": struct{}{}}}
	undecoded := policyRow("PUT /api/v2/old/{id}/state", api.ApiV2ForTest, api.SuccessorForTest{}, states)
	undecoded.OfINFRA979 = true
	return []api.ApiRouteForTest{
		policyRow("POST /api/v1/things/{id}/review", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPost, "/things/{id}/reviews"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/approve", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/deny", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/things/{id}/dismiss", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPut, "/things/{id}/state"), api.RequestBodyForTest{}),
		policyRow("DELETE /api/v1/plain", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodDelete, "/plain"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/old/{id}/approve", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPut, "/old/{id}/state"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/gone", api.ApiV1ForTest, api.DeletedForForTest(http.MethodPost, "/things/{id}/reviews"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/elsewhere", api.ApiV1ForTest, api.SuccessorIsForTest(http.MethodPost, "/missing"), api.RequestBodyForTest{}),
		policyRow("POST /api/v1/unrelated", api.ApiV1ForTest, api.SuccessorForTest{}, api.RequestBodyForTest{}),
		policyRow("POST /api/v2/things/{id}/reviews", api.ApiV2ForTest, api.SuccessorForTest{}, api.RequestBodyForTest{Kind: api.BodyJSONForTest}),
		policyRow("PUT /api/v2/things/{id}/state", api.ApiV2ForTest, api.SuccessorForTest{}, states),
		policyRow("DELETE /api/v2/plain", api.ApiV2ForTest, api.SuccessorForTest{}, api.RequestBodyForTest{}),
		undecoded,
	}
}

func TestTheApprovePolicyStampsTheRowsTheListNames(t *testing.T) {
	t.Parallel()
	table := policyTable()
	list := []api.ApproveRouteForTest{
		*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review"}),
		*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "approved"}),
		*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/deny", State: "denied", ApprovalsOnly: true}),
		*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}),
	}
	if faults := api.ApplyApprovePolicyForTest(table, list); len(faults) != 0 {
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
		list   []api.ApproveRouteForTest
		faults []string
	}{
		{"a route the table does not mount", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"})}, []string{"POST /api/v1/nowhere"}},
		{"a route that is no /api/v1 route", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v2/things/{id}/reviews"})}, []string{"POST /api/v2/things/{id}/reviews"}},
		{"a route listed twice", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"}), *api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})}, []string{"DELETE /api/v1/plain"}},
		{"a route with no successor", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"})}, []string{"POST /api/v1/unrelated"}},
		{"a route whose successor is deleted", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/gone"})}, []string{"POST /api/v1/gone"}},
		{"a route whose successor the table does not mount", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/elsewhere"})}, []string{"POST /api/v1/elsewhere"}},
		{"a state for a successor that takes none", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/review", State: "approved"})}, []string{"POST /api/v1/things/{id}/review"}},
		{"a state for a successor the decoder does not read", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/old/{id}/approve", State: "approved"})}, []string{"POST /api/v1/old/{id}/approve"}},
		{"a state the successor does not declare", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "settled"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{"no state for a successor that takes several", []api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve"})}, []string{"POST /api/v1/things/{id}/approve"}},
		{
			"every fault, sorted",
			[]api.ApproveRouteForTest{*api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/unrelated"}), *api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "POST /api/v1/nowhere"}), *api.NewApproveRouteForTest(api.ApproveRouteFieldsForTest{V1: "DELETE /api/v1/plain"})},
			[]string{"POST /api/v1/nowhere", "POST /api/v1/unrelated"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			table := policyTable()
			faults := api.ApplyApprovePolicyForTest(table, test.list)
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
