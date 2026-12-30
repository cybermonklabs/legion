//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type judgedBodyRoute struct {
	name   string
	route  core.ApiRouteForTest
	judged core.JudgedRouteForTest
}

func TestEachJudgeReadsTheBodyItsRouteDecodes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	var routes []judgedBodyRoute
	for _, route := range testserver.ServedRoutes(rig.Served) {
		name := route.Method + " " + route.Pattern
		if declared, held := core.JudgedRoutesForTest[name]; held {
			routes = append(routes, judgedBodyRoute{name: name, route: route, judged: declared})
		}
	}
	if len(routes) == 0 {
		t.Fatal("no mounted route has a capability judge")
	}
	requireJudgedBodyAsserts(t, rig, routes)
}

func requireJudgedBodyAsserts(t *testing.T, rig *testserver.PrivateProjectRig, routes []judgedBodyRoute) {
	t.Helper()
	visits := apptest.VisitsOf(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, func(route core.ApiRouteForTest) bool {
		_, judged := core.JudgedRoutesForTest[apptest.RouteName(route)]
		return judged
	})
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
		visits.Add(each.route)
	}
}

func decodableBodies(body core.RequestBodyForTest) []any {
	var bodies []any
	if body.Type != nil {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(body.Type)).Interface())
	}
	for _, arm := range body.Arms {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(arm)).Interface())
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
