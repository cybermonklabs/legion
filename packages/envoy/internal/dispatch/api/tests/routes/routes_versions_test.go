//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestTheDaemonAndDeliveryWritesTakeNoRequestKey(t *testing.T) {
	t.Parallel()
	var writes []string
	for _, route := range apptest.Table(false) {
		if !route.Undecoded || route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if usecases.KeyedMethodForTest(route) {
			t.Errorf("%s is a daemon or delivery write, and the keyed layer keys it", name)
		}
		if route.Version == core.ApiV2ForTest {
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
		"POST /api/v2/projects/{key}/delivery-rank": false, "POST /api/v2/delivery-rank": false,
	}
	for _, route := range apptest.Table(false) {
		name := route.Method + " " + route.Pattern
		if _, named := readOnly[name]; !named {
			continue
		}
		readOnly[name] = true
		if !core.ApiRouteStoresNothingForTest(&route) || !route.NoRequestKey || usecases.KeyedMethodForTest(route) {
			t.Errorf("%s writes nothing (stores nothing: %t), states NoRequestKey %t, and the keyed layer keys it %t: want a POST that writes nothing to state NoRequestKey and take no key",
				name, core.ApiRouteStoresNothingForTest(&route), route.NoRequestKey, usecases.KeyedMethodForTest(route))
		}
	}
	for name, mounted := range readOnly {
		if !mounted {
			t.Errorf("the route table mounts no %s", name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARowWithNoVersionsIsServedInBothVersions(t *testing.T) {
	t.Parallel()
	mounts := func(row core.RouteRowForTest) []string {
		var got []string
		for _, route := range requestkit.MountRowForTest(row) {
			if route.Resource != row.Resource || route.List != row.List || !core.ApiRouteColumnsForTest(&route) {
				t.Errorf("%s %s carries %+v, not the row's columns", route.Method, route.Pattern, core.ApiRouteRouteRowForTest(&route))
			}
			got = append(got, fmt.Sprintf("%s %s %s", core.VersionPrefixForTest(route.Version), route.Method, route.Pattern))
		}
		return got
	}

	both := testserver.MadeUpRow()
	if got, want := mounts(both), []string{"/api/v1 GET /api/v1/widgets", "/api/v2 GET /api/v2/widgets"}; !slices.Equal(got, want) {
		t.Errorf("a row with no Versions is mounted as %q, want %q", got, want)
	}
	v2 := testserver.MadeUpRow()
	v2.Versions = routing.OnlyV2
	if got, want := mounts(v2), []string{"/api/v2 GET /api/v2/widgets"}; !slices.Equal(got, want) {
		t.Errorf("a row that names onlyV2 is mounted as %q, want %q", got, want)
	}
	v1 := testserver.MadeUpRow()
	v1.Versions = routing.OnlyV1
	if got, want := mounts(v1), []string{"/api/v1 GET /api/v1/widgets"}; !slices.Equal(got, want) {
		t.Errorf("a row that names OnlyV1 is mounted as %q, want %q", got, want)
	}
}

func TestARowMissingAColumnRefusesToMount(t *testing.T) {
	t.Parallel()
	served := &api.ServerForTest{Server: &core.Server{}}
	write := testserver.MadeUpRow()
	write.Method, write.Pattern = http.MethodPost, "/widgets/{id}/paints"
	write.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: struct {
		Colour string `json:"colour"`
	}{}}
	write.Shape = core.RouteShapeForTest{Status: http.StatusCreated, Response: struct{}{}}
	write.Scope, write.ProjectOf = routing.ScopeDeployment, routing.ProjectPathNone
	write.IDs = &routing.IDRoute{Reason: "a made-up widget's id"}
	routes := requestkit.MountRowForTest(write)
	if faults := slices.Concat(api.ServerUndecidableWritesForTest(served, routes), requestkit.ShapelessRoutesForTest(routes), api.UndecidedIDRoutesForTest(routes)); len(faults) > 0 {
		t.Fatalf("a row whose columns say everything was refused: %q", faults)
	}

	for _, missing := range []struct {
		column string
		strip  func(*core.RouteRowForTest)
		guard  func([]core.ApiRouteForTest) []string
	}{
		{"Scope", func(row *core.RouteRowForTest) { row.Scope = "" }, api.ServerUndecidableWritesFuncForTest(served)},
		{"ProjectOf", func(row *core.RouteRowForTest) { row.Scope = routing.ScopeProject }, api.ServerUndecidableWritesFuncForTest(served)},
		{"Shape", func(row *core.RouteRowForTest) { row.Shape = core.RouteShapeForTest{} }, requestkit.ShapelessRoutesForTest},
		{"Query", func(row *core.RouteRowForTest) { row.Shape.Params = struct{}{} }, requestkit.ShapelessRoutesForTest},
		{"IDs", func(row *core.RouteRowForTest) { row.IDs = nil }, api.UndecidedIDRoutesForTest},
	} {
		row := write
		missing.strip(&row)
		if faults := missing.guard(requestkit.MountRowForTest(row)); len(faults) != 2 {
			t.Errorf("a row missing its %s column was answered %q, want both its mounts refused", missing.column, faults)
		}
	}
}
