//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type judgedBodyRoute struct {
	name   string
	route  core.ApiRouteForTest
	judged core.JudgedRouteForTest
}

func TestEachJudgeReadsTheBodyItsRouteDecodes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	routes := judgedBodyRoutes(api.ServerRoutesForTest(rig.Served))
	if len(routes) == 0 {
		t.Fatal("no mounted route has a capability judge")
	}
	requireJudgedBodyAsserts(t, rig, routes)
}

func judgedBodyRoutes(table []core.ApiRouteForTest) []judgedBodyRoute {
	var routes []judgedBodyRoute
	for _, route := range core.RoutesAndEntries(table) {
		name := route.Method + " " + route.Pattern
		if declared, held := core.JudgedRoutesForTest[name]; held {
			routes = append(routes, judgedBodyRoute{name: name, route: route, judged: declared})
		}
	}
	return routes
}

func TestEachJudgedRouteThatOnlyACaseServesIsHeldToItsBody(t *testing.T) {
	t.Parallel()
	var cases []core.ApiRouteForTest
	bodies := map[string]core.RequestBodyForTest{}
	for _, each := range judgedBodyRoutes(api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}})) {
		pattern, second := strings.CutPrefix(each.route.Pattern, "/api/v2")
		if !second {
			continue
		}
		entry := each.route.RouteRow
		entry.Pattern = pattern
		cases = append(cases, requestkit.MountRowForTest(testserver.OnlyACase(entry))...)
		bodies[each.name] = each.route.Body
	}
	if len(bodies) == 0 {
		t.Fatal("no route of /api/v2 has a capability judge")
	}
	judged := map[string]bool{}
	for _, each := range judgedBodyRoutes(cases) {
		judged[each.name] = true
		if want := bodies[each.name]; !reflect.DeepEqual(each.route.Body, want) {
			t.Errorf("%s as a case has the body %+v, want its own: %+v", each.name, each.route.Body, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bodies)) {
		if !judged[name] {
			t.Errorf("%s has a judge, and as a case alone no judge reads its body here", name)
		}
	}
}

func requireJudgedBodyAsserts(t *testing.T, rig *testserver.PrivateProjectRig, routes []judgedBodyRoute) {
	t.Helper()
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue whose routes the judges read", nil)
	document := apitest.EmptyDocument(t, rig.Handler, issue, "Judged notes").ID
	const path = "/api/v2/me/capability-checks"
	callers := map[string]func() *http.Request{
		"a person": func() *http.Request {
			return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, nil, "", ""), apitest.BrokerTestPerson)
		},
		"a session's bearer token": func() *http.Request {
			return rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, nil)
		},
	}
	for _, each := range routes {
		values := judgedStepPath(each.route.Pattern, issue, document)
		bodies := decodableBodies(each.route.Body)
		if len(bodies) == 0 {
			bodies = []any{nil}
		}
		for _, body := range bodies {
			what := "no body"
			if body != nil {
				what = "a body of " + reflect.TypeOf(body).String()
			}
			for who, request := range callers {
				decoded := &core.V2RequestForTest{}
				if body != nil {
					decoded = core.NewV2RequestForTest(core.V2RequestFieldsForTest{Body: body, BodyRead: true, Raw: []byte("{}")})
				}
				route := each.route
				step := *core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: values, Decoded: decoded})
				readJudgedBody(t, rig, request(), each.name+" with "+what+" from "+who, step, each.judged)
			}
		}
	}
}

func decodableBodies(body core.RequestBodyForTest) []any {
	var bodies []any
	if body.Type != nil {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(body.Type)).Interface())
	}
	for _, arm := range body.Arms {
		bodies = append(bodies, reflect.Zero(arm).Interface())
	}
	return bodies
}

func judgedStepPath(pattern, issue, document string) core.StepPathForTest {
	values := core.StepPathForTest{}
	segments := strings.Split(pattern, "/")
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") {
			continue
		}
		name := strings.Trim(segment, "{}")
		switch {
		case name == "session_id":
			values[name] = apitest.BrokerTestSession
		case name == "key" && segments[index-1] == "projects":
			values[name] = apitest.BrokerTestProject
		case name == "key":
			values[name] = issue
		case segments[index-1] == "artifacts":
			values[name] = document
		default:
			values[name] = capabilityMissingID
		}
	}
	return values
}

func readJudgedBody(t *testing.T, rig *testserver.PrivateProjectRig, request *http.Request, what string, step core.RuleStepForTest, declared core.JudgedRouteForTest) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the check's transaction: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	caller, err := testserver.CheckCaller(rig.Served, request)
	if err != nil {
		t.Fatalf("%s: resolve the caller: %v", what, err)
	}
	if caller, err = core.RuleCallerWithViewerForTest(caller, ctx, tx); err != nil {
		t.Fatalf("%s: read the projects the caller reads: %v", what, err)
	}
	held := core.WithHeldViewerForTest(ctx, core.RuleCallerViewerForTest(&caller))
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		var mismatch *runtime.TypeAssertionError
		if err, ok := recovered.(error); ok && errors.As(err, &mismatch) {
			t.Errorf("%s: the judge asserts a type the route's decoder does not make: %v", what, mismatch)
			return
		}
		t.Errorf("%s: the judge panicked on a zero body: %v", what, recovered)
	}()
	_, _ = core.JudgedRouteJudgeForTest(&declared)(rig.Served.Server, held, tx, caller, step)
}
