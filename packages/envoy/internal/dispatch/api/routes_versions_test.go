package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

// madeUpRow is a routeRow no group declares, well formed: a read of widgets.
func madeUpRow() routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/widgets", Auth: authAny, Description: "A made-up row.",
		Handler:  func(http.ResponseWriter, *http.Request) {},
		Resource: "widgets", Kind: kindCollection, List: listBounds{Default: 50, Max: 200},
		Shape: routeShape{Status: http.StatusOK, Response: []string{}},
	}
}

// A row a later change adds says nothing about versions and is served in both, at /api/v1 and at
// /api/v2 (R2: "a row added after this change is served in both versions by one declaration"),
// each path decoded and gated alike (TestABothVersionRowIsDecodedAndGatedAtBothPaths); one that
// names onlyV2, as a row that answers for /api/v1 routes which keep their own answer does, is served at
// /api/v2 alone. Each mount carries the row's columns.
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

// A mount whose
// column is missing refuses to mount where a v1 row's missing side-map entry does (register): a
// write with no write class, a route with no shape, an id wildcard with no id facts.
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
}
