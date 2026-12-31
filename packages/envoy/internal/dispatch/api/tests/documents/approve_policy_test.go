//go:build testhooks

package documents_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func grantingRow(name string, body core.RequestBodyForTest, states ...string) core.ApiRouteForTest {
	row := policyRow(name, core.ApiV2ForTest, core.SuccessorForTest{}, body)
	row.ApproveOnly, row.ApproveStates = true, states
	return row
}

func TestTheApprovePolicyKeepsTheGrantARowStates(t *testing.T) {
	t.Parallel()
	table := policyTable()
	states := table[len(table)-3].Body
	const own, both, plain = "PUT /api/v2/own/{id}/state", "PUT /api/v2/things/{id}/state", "POST /api/v2/own"
	for index := range table {
		if table[index].Method+" "+table[index].Pattern == both {
			table[index].ApproveOnly, table[index].ApproveStates = true, []string{"denied", "approved"}
		}
	}
	table = append(table, grantingRow(own, states, "approved"), grantingRow(plain, core.RequestBodyForTest{Kind: core.BodyJSONForTest}))
	list := []core.ApproveRouteForTest{
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/approve", State: "approved"}),
		*core.NewApproveRouteForTest(core.ApproveRouteFieldsForTest{V1: "POST /api/v1/things/{id}/dismiss", State: "dismissed"}),
	}
	if faults := core.ApplyApprovePolicyForTest(table, list); len(faults) != 0 {
		t.Fatalf("the faults of a table whose rows state their own grants = %q; want none", faults)
	}
	want := map[string][]string{own: {"approved"}, both: {"approved", "denied", "dismissed"}, plain: nil}
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if states, granted := want[name]; granted && (!route.ApproveOnly || !slices.Equal(route.ApproveStates, states)) {
			t.Errorf("%s grants %t the states %q; want %q", name, route.ApproveOnly, route.ApproveStates, states)
		}
	}
}

func TestTheApprovePolicyRefusesAGrantThatItsRowCannotHold(t *testing.T) {
	t.Parallel()
	states := core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"kept": reflect.TypeFor[struct{}]()}}
	const pattern = "PUT /api/v2/own/{id}/state"
	undecoded := grantingRow(pattern, states, "kept")
	undecoded.OfINFRA979 = true
	narrowed := grantingRow(pattern, states, "kept")
	narrowed.ApproveOnly = false
	for name, row := range map[string]core.ApiRouteForTest{
		"no state for a body of several":    grantingRow(pattern, states),
		"a state for a body that has none":  grantingRow(pattern, core.RequestBodyForTest{Kind: core.BodyJSONForTest}, "kept"),
		"a state the body does not declare": grantingRow(pattern, states, "kept", "settled"),
		"a state the decoder does not read": undecoded,
		"a state and no grant":              narrowed,
	} {
		if faults := core.ApplyApprovePolicyForTest([]core.ApiRouteForTest{row}, nil); len(faults) != 1 || !strings.HasPrefix(faults[0], pattern) {
			t.Errorf("%s: the faults = %q; want one naming %s", name, faults, pattern)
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
