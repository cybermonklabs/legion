package corecmd

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestRouteCheckComparesServedRoutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func([]tools.Declaration)
		want []string
	}{
		{name: "served routes only"},
		{name: "wrong method", edit: func(ds []tools.Declaration) { ds[0].Steps[0].Route.Method = "POST" }, want: []string{"POST", "/api/v2/issues/{key}", "/api/v2/openapi"}},
		{name: "wrong path", edit: func(ds []tools.Declaration) { ds[1].Steps[0].Route.Path += "-text" }, want: []string{"GET", "/api/internal/agents/{session_id}/task-text", "/api/internal/openapi"}},
		{name: "wrong query key", edit: func(ds []tools.Declaration) { ds[1].Steps[0].Route.QueryKeys = []string{"cursor"} }, want: []string{"cursor", "/api/internal/agents/{session_id}/task", "/api/internal/openapi"}},
		{name: "missing body member", edit: func(ds []tools.Declaration) { ds[0].Steps[0].Route.BodyMembers = []string{"unserved", "nested_only"} }, want: []string{"unserved", "nested_only", "/api/v2/issues/{key}", "/api/v2/openapi"}},
		{name: "wrong document", edit: func(ds []tools.Declaration) { ds[1].Steps[0].Route.Document = tools.Public }, want: []string{"GET", "/api/internal/agents/{session_id}/task", "/api/v2/openapi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declared := routeCheckTestCatalogue()
			if tc.edit != nil {
				tc.edit(declared)
			}
			x := routeCheckTestExec()
			err := runRouteCheck(context.Background(), x, func() []tools.Declaration { return declared })
			if !slices.Equal(x.DocumentReads, []tools.Document{tools.Public, tools.Internal}) || len(x.Calls) != 0 || len(x.RawCalls) != 0 || x.SessionReads != 0 {
				t.Errorf("document reads = %v, steps = %v, raw calls = %d, identity reads = %d", x.DocumentReads, x.Names(), len(x.RawCalls), x.SessionReads)
			}
			if len(tc.want) != 0 {
				assertRouteCheckFailure(t, x, err, tc.want...)
				return
			}
			if err != nil || len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Check || !strings.Contains(string(x.Printed[0].Body), `"passed":true`) {
				t.Fatalf("error = %v, output = %#v", err, x.Printed)
			}
			if !strings.Contains(x.Printed[0].Text, "GET /api/v1/old") || !strings.Contains(x.Printed[0].Text, "unlisted") ||
				!strings.Contains(string(x.Printed[0].Body), "GET /api/v1/old") {
				t.Errorf("the unlisted route disappeared from the report: %#v", x.Printed[0])
			}
		})
	}
}

func TestRouteCheckRefusesEmptyCatalogue(t *testing.T) {
	t.Parallel()
	x := routeCheckTestExec()
	err := runRouteCheck(context.Background(), x, func() []tools.Declaration { return []tools.Declaration{{Raw: true}} })
	assertRouteCheckFailure(t, x, err, "UNKNOWN")
}

func TestRouteCheckCannotPassWithMissingInternalDocument(t *testing.T) {
	t.Parallel()
	x := routeCheckTestExec()
	delete(x.Documents, tools.Internal)
	err := runRouteCheck(context.Background(), x, routeCheckTestCatalogue)
	assertRouteCheckFailure(t, x, err, "/api/internal/openapi")
}

func assertRouteCheckFailure(t *testing.T, x *cmdtest.Exec, err error, texts ...string) {
	t.Helper()
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) || refusal.Exit != clikit.Failed || len(x.Printed) != 0 {
		t.Fatalf("wanted a failed check with empty output, got %v, output %#v", err, x.Printed)
	}
	message := strings.Join(append([]string{refusal.Problem.Code, refusal.Problem.Detail}, refusal.Problem.Problems...), "\n")
	for _, text := range texts {
		if !strings.Contains(message, text) {
			t.Errorf("failure %q does not name %q", message, text)
		}
	}
}

func routeCheckTestCatalogue() []tools.Declaration {
	return []tools.Declaration{
		{Tool: "dispatch_issue_update", Steps: []tools.Step{{
			Name: "update", Role: tools.Main,
			Route: tools.Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: tools.Public, BodyMembers: []string{"state", "reason"}},
			Final: []tools.Route{{Method: "PUT", Path: "/api/v2/future", Document: tools.Public}},
		}}},
		{Tool: "dispatch_task_start", Steps: []tools.Step{{
			Name: "read", Role: tools.Main,
			Route: tools.Route{Method: "GET", Path: "/api/internal/agents/{session_id}/task", Document: tools.Internal, QueryKeys: []string{"reported"}},
		}}},
		{Tool: "dispatch_old", Steps: []tools.Step{{
			Name: "read", Role: tools.Main,
			Route: tools.Route{Method: "GET", Path: "/api/v1/old", Document: tools.Unlisted},
		}}},
	}
}

func routeCheckTestExec() *cmdtest.Exec {
	return &cmdtest.Exec{Documents: map[tools.Document][]byte{
		tools.Public: []byte(`{
		  "openapi":"3.1.0",
		  "info":{"title":"Public","version":"test"},
		  "paths": {
		    "/api/v2/issues/{key}": {"patch":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Update"}}}},"responses":{"204":{"description":"OK"}}}},
		    "/api/v2/openapi": {"get":{"responses":{"200":{"description":"OK"}}}}
		  },
		  "components":{"schemas":{"Update":{"type":"object","properties":{"state":{"type":"string"},"reason":{"type":"string"},"other":{"type":"object","properties":{"nested_only":{"type":"string"}}}}}}}
		}`),
		tools.Internal: []byte(`{
		  "openapi":"3.1.0",
		  "info":{"title":"Internal","version":"test"},
		  "paths":{
		    "/api/internal/agents/{session_id}/task":{"get":{"parameters":[{"in":"query","name":"reported","schema":{"type":"array","items":{"type":"string"}}},{"in":"header","name":"cursor","schema":{"type":"string"}}],"responses":{"200":{"description":"OK"}}}},
		    "/api/internal/openapi":{"get":{"responses":{"200":{"description":"OK"}}}}
		  }
		}`),
	}}
}
