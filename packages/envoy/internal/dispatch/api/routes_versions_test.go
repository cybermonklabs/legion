package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func madeUpRow() routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/widgets", Auth: authAny, Description: "A made-up row.",
		Handler:  func(http.ResponseWriter, *http.Request) {},
		Resource: "widgets", Kind: kindCollection, List: listBounds{Default: 50, Max: 200},
		Shape: routeShape{Status: http.StatusOK, Response: []string{}},
	}
}

// If this test fails because it is brittle, delete it.
func TestARowWithNoVersionsIsServedInBothVersions(t *testing.T) {
	t.Parallel()
	mounts := func(row routeRow) []string {
		var got []string
		for _, route := range mountRow(row) {
			if route.Resource != row.Resource || route.List != row.List || !route.columns {
				t.Errorf("%s %s carries %+v, not the row's columns", route.Method, route.Pattern, route.routeRow)
			}
			got = append(got, fmt.Sprintf("%s %s %s", versionPrefix(route.Version), route.Method, route.Pattern))
		}
		return got
	}

	both := madeUpRow()
	if got, want := mounts(both), []string{"/api/v1 GET /api/v1/widgets", "/api/v2 GET /api/v2/widgets"}; !slices.Equal(got, want) {
		t.Errorf("a row with no Versions is mounted as %q, want %q", got, want)
	}
	v2 := madeUpRow()
	v2.Versions = onlyV2
	if got, want := mounts(v2), []string{"/api/v2 GET /api/v2/widgets"}; !slices.Equal(got, want) {
		t.Errorf("a row that names onlyV2 is mounted as %q, want %q", got, want)
	}
}

func TestARowMissingAColumnRefusesToMount(t *testing.T) {
	t.Parallel()
	served := &server{}
	write := madeUpRow()
	write.Method, write.Pattern = http.MethodPost, "/widgets/{id}/paints"
	write.Body = requestBody{Kind: bodyJSON, Type: struct {
		Colour string `json:"colour"`
	}{}}
	write.Shape = routeShape{Status: http.StatusCreated, Response: struct{}{}}
	write.Scope, write.ProjectOf = scopeDeployment, projectPathNone
	write.IDs = &idRoute{Reason: "a made-up widget's id"}
	routes := mountRow(write)
	if faults := slices.Concat(served.undecidableWrites(routes), shapelessRoutes(routes), undecidedIDRoutes(routes)); len(faults) > 0 {
		t.Fatalf("a row whose columns say everything was refused: %q", faults)
	}

	for _, missing := range []struct {
		column string
		strip  func(*routeRow)
		guard  func([]apiRoute) []string
	}{
		{"Scope", func(row *routeRow) { row.Scope = "" }, served.undecidableWrites},
		{"ProjectOf", func(row *routeRow) { row.Scope = scopeProject }, served.undecidableWrites},
		{"Shape", func(row *routeRow) { row.Shape = routeShape{} }, shapelessRoutes},
		{"Query", func(row *routeRow) { row.Shape.Params = struct{}{} }, shapelessRoutes},
		{"IDs", func(row *routeRow) { row.IDs = nil }, undecidedIDRoutes},
	} {
		row := write
		missing.strip(&row)
		if faults := missing.guard(mountRow(row)); len(faults) != 2 {
			t.Errorf("a row missing its %s column was answered %q, want both its mounts refused", missing.column, faults)
		}
	}
<<<<<<< ours
	return conflicts
}

// TestOneConditionOneCode: over every /api/v2 route's declared refusals, one condition is never
// declared with two codes, so a client reads one code for one fault whichever route it calls; a
// scratch row that declares a second code for a condition another row declares fails it.
func TestOneConditionOneCode(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: everyRouteDeps()}).routes()
	declared := 0
	for _, route := range servedAt(apiV2, routes) {
		declared += len(route.Refusals)
	}
	t.Logf("the /api/v2 routes declare %d refusals", declared)
	if conflicts := conditionCodeConflicts(routes); len(conflicts) > 0 {
		t.Fatalf("a condition is declared with two codes:\n%s", strings.Join(conflicts, "\n"))
	}

	first, second := madeUpRow(), madeUpRow()
	first.Versions, first.Refusals = onlyV2, []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
	second.Versions, second.Pattern = onlyV2, "/widgets/{id}"
	second.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.NotFound}}
	scratch := slices.Concat(routes, mountRow(first), mountRow(second))
	conflicts := conditionCodeConflicts(scratch)
	if len(conflicts) != 1 || !strings.HasPrefix(conflicts[0], "GET /api/v2/widgets/{id} answers") {
		t.Fatalf("a row declaring a second code for a declared condition was answered %q, want it named", conflicts)
	}
||||||| base
	return conflicts
}

// TestOneConditionOneCode: over every /api/v2 route's declared refusals, one condition is never
// declared with two codes, so a client reads one code for one fault whichever route it calls; a
// scratch row that declares a second code for a condition another row declares fails it.
func TestOneConditionOneCode(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	declared := 0
	for _, route := range servedAt(apiV2, routes) {
		declared += len(route.Refusals)
	}
	t.Logf("the /api/v2 routes declare %d refusals", declared)
	if conflicts := conditionCodeConflicts(routes); len(conflicts) > 0 {
		t.Fatalf("a condition is declared with two codes:\n%s", strings.Join(conflicts, "\n"))
	}

	first, second := madeUpRow(), madeUpRow()
	first.Versions, first.Refusals = onlyV2, []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
	second.Versions, second.Pattern = onlyV2, "/widgets/{id}"
	second.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.NotFound}}
	scratch := slices.Concat(routes, mountRow(first), mountRow(second))
	conflicts := conditionCodeConflicts(scratch)
	if len(conflicts) != 1 || !strings.HasPrefix(conflicts[0], "GET /api/v2/widgets/{id} answers") {
		t.Fatalf("a row declaring a second code for a declared condition was answered %q, want it named", conflicts)
	}
=======
>>>>>>> theirs
}
