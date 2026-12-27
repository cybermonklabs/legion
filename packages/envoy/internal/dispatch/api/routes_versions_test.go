package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestTheDaemonAndDeliveryWritesTakeNoRequestKey(t *testing.T) {
	t.Parallel()
	var writes []string
	for _, route := range (&server{}).routes() {
		if !route.OfINFRA979 || route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if keyedMethod(route) {
			t.Errorf("%s is a daemon or delivery write, and the keyed layer keys it", name)
		}
		if route.Version == apiV2 {
			writes = append(writes, name)
		}
	}
	slices.Sort(writes)
	if want := []string{
		"DELETE /api/v2/projects/{key}/legion/daemon", "PUT /api/v2/projects/{key}/legion/daemon", "PUT /api/v2/settings/delivery",
	}; !slices.Equal(writes, want) {
		t.Errorf("the daemon and delivery writes at /api/v2 are %v, want %v", writes, want)
	}
}

func TestAPostThatWritesNothingStatesNoRequestKeyAndTakesNoKey(t *testing.T) {
	t.Parallel()
	readOnly := map[string]bool{
		"POST /api/v2/projects/{key}/delivery-rank": false, "POST /api/v2/delivery-rank": false, "POST /api/v2/me/capability-checks": false,
	}
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		if _, named := readOnly[name]; !named {
			continue
		}
		readOnly[name] = true
		if !route.storesNothing || !route.NoRequestKey || keyedMethod(route) {
			t.Errorf("%s writes nothing (stores nothing: %t), states NoRequestKey %t, and the keyed layer keys it %t: want a POST that writes nothing to state NoRequestKey and take no key",
				name, route.storesNothing, route.NoRequestKey, keyedMethod(route))
		}
	}
	for name, mounted := range readOnly {
		if !mounted {
			t.Errorf("the route table mounts no %s", name)
		}
	}
}

func madeUpRow() routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/widgets", Caller: callerRule{Kind: callerSignedIn}, Description: "A made-up row.",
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
}
