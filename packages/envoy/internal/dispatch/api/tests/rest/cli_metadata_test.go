//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func TestRouteCLIMetadataValidationAndEmission(t *testing.T) {
	t.Parallel()

	t.Run("composed-table", func(t *testing.T) {
		routes := api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})))
		for _, fault := range api.ValidateCLIMetadataForTest(routes) {
			t.Error(fault)
		}
	})

	t.Run("emitted", func(t *testing.T) {
		routes := mountedCLIFixtureRows()
		assertCLIFault(t, routes, "")
		operations := cliMemberOperations(t, core.ApiV2ForTest, requestkit.ServedAtForTest(core.ApiV2ForTest, routes))
		if len(operations) != 8 {
			t.Fatalf("the document describes %d operations, want 8", len(operations))
		}
		for name, want := range map[string]string{
			"PATCH /api/v2/comments/{id}": `{
				"x-cli": {"bindings": [{
					"path": "comment update",
					"fixed": [{"in": "query", "name": "limit", "value": 3}],
					"bind": [{"in": "path", "name": "id", "flag": "--comment"}, {"in": "query", "name": "session", "flag": "--session"}, {"in": "body", "name": "body", "item": true}],
					"examples": ["comment update new --comment c1", "comment update revised --comment c2", "comment update today --comment c3"],
					"text": ["id", "body"],
					"complete": [{"flag": "--comment", "operation": "GET /api/v2/issues/{key}/comments"}]
				}]},
				"x-data-checks": [{"check": "author only", "input": {"in": "path", "name": "id"}, "code": "NOT_AUTHOR"}]
			}`,
			"POST /api/v2/issues/{key}/artifacts": `{"x-cli": {"bindings": [{"path": "artifact upload", "bind": [{"in": "body", "name": "file", "flag": "--file"}], "examples": ["artifact upload --file spec.md", "artifact upload --file log.txt"]}]}}`,
			"GET /api/v2/openapi":                 `{"x-cli": {"no_command": "program-only:document"}}`,
			"GET /api/v2/settings/delivery":       `{"x-cli": {"no_command": "program-only:delivery"}}`,
			"GET /api/v2/delivery-rank":           `{"x-cli": {"bindings": [{"path": "delivery list", "bind": [{"in": "query", "name": "q", "flag": "--search"}, {"in": "query", "name": "session", "flag": "--session"}], "examples": ["delivery list --search deploy", "delivery list --session s1"]}]}}`,
			"DELETE /api/v2/comments/{id}":        `{"x-data-checks": [{"check": "author only", "input": {"in": "path", "name": "id"}, "code": "NOT_AUTHOR"}]}`,
			"GET /api/v2/issues/{key}/comments":   `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "key", "flag": "--issue"}], "variant": {"target_flag": "--issue", "flags": ["--issue", "--artifact-filter"], "output": "issue comments"}, "examples": ["comment list --issue ACME-1", "comment list --issue ACME-2"]}]}}`,
			"GET /api/v2/artifacts/{id}/comments": `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "id", "flag": "--artifact"}], "variant": {"target_flag": "--artifact", "flags": ["--artifact"], "output": "artifact comments"}, "examples": ["comment list --artifact a1", "comment list --artifact a2"]}]}}`,
		} {
			assertCLIJSON(t, name, operations[name], []byte(want))
		}
		legacy := cliMemberOperations(t, core.ApiV1ForTest, requestkit.ServedAtForTest(core.ApiV1ForTest, routes))
		for _, name := range []string{"PATCH /api/v1/comments/{id}", "GET /api/v1/settings/delivery", "GET /api/v1/delivery-rank"} {
			assertCLIJSON(t, name, legacy[name], []byte("{}"))
		}
		if !t.Failed() {
			cliMembersFixture(t, operations)
		}
	})

	t.Run("both", func(t *testing.T) {
		row := cliInputRow()
		row.NoCommand = "program-only:test"
		assertCLIFault(t, requestkit.MountRowForTest(row), "CLI and NoCommand")
	})

	t.Run("undeclared-input", func(t *testing.T) {
		for _, test := range []struct {
			name   string
			change func(*core.RouteRowForTest)
			fault  string
		}{
			{"path", func(r *core.RouteRowForTest) {
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartPath, Name: "key"}, Item: true}}
			}, `path input "key"`},
			{"query", func(r *core.RouteRowForTest) {
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "q"}, Flag: "--search"}}
			}, `query input "q"`},
			{"delivery-query", func(r *core.RouteRowForTest) {
				r.Undecoded, r.Query = true, cliRankQuery{}
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "search"}, Flag: "--search"}}
			}, `query input "search"`},
			{"body", func(r *core.RouteRowForTest) {
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "title"}, Item: true}}
			}, `body input "title"`},
			{"fixed-body", func(r *core.RouteRowForTest) {
				r.CLI[0].Fixed = []routing.CLIFixed{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "title"}, Value: "new"}}
			}, `body input "title"`},
			{"no-body", func(r *core.RouteRowForTest) {
				r.Body = routing.RequestBody{}
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "body"}, Item: true}}
			}, `body input "body"`},
			{"opaque-body", func(r *core.RouteRowForTest) {
				r.Body = routing.RequestBody{Kind: routing.BodyBytes, Opaque: "The request contains file bytes."}
				r.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "body"}, Item: true}}
			}, `body input "body"`},
			{"other-state-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartBody, "state", "open", "reason") }, `body input "reason"`},
			{"selected-state-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartBody, "state", "closed", "reason") }, ""},
			{"unknown-state", func(r *core.RouteRowForTest) {
				selectCLIArm(r, routing.PartBody, "state", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `state "missing"`},
			{"other-kind-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartPath, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-kind-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartPath, "kind", "closed", "reason") }, ""},
			{"unknown-path-kind", func(r *core.RouteRowForTest) {
				selectCLIArm(r, routing.PartPath, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"other-body-kind-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartBody, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-body-kind-arm", func(r *core.RouteRowForTest) { selectCLIArm(r, routing.PartBody, "kind", "closed", "reason") }, ""},
			{"unknown-body-kind", func(r *core.RouteRowForTest) {
				selectCLIArm(r, routing.PartBody, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"data-check", func(r *core.RouteRowForTest) {
				r.DataChecks = []routing.DataCheck{{Check: "author only", Input: routing.CLIInput{In: routing.PartPath, Name: "key"}, Code: apicode.NotAuthor.Name()}}
			}, `path input "key"`},
			{"empty-check", func(r *core.RouteRowForTest) {
				r.DataChecks = []routing.DataCheck{{Check: "", Input: routing.CLIInput{In: routing.PartPath, Name: "id"}, Code: apicode.NotAuthor.Name()}}
			}, "empty check"},
			{"empty-code", func(r *core.RouteRowForTest) {
				r.DataChecks = []routing.DataCheck{{Check: "author only", Input: routing.CLIInput{In: routing.PartPath, Name: "id"}, Code: ""}}
			}, "empty code"},
		} {
			t.Run(test.name, func(t *testing.T) {
				row := cliInputRow()
				test.change(&row)
				assertCLIFault(t, requestkit.MountRowForTest(row), test.fault)
			})
		}
	})

	t.Run("long-path", func(t *testing.T) {
		for _, path := range []string{"a b c d", "", "issue  view", "issue\tview"} {
			row := cliInputRow()
			row.CLI[0].Path = path
			assertCLIFault(t, requestkit.MountRowForTest(row), "command path")
		}
	})

	t.Run("shared-path", func(t *testing.T) {
		for _, test := range []struct {
			name        string
			sameRow     bool
			left, right *routing.CLIVariant
		}{
			{"two-rows", false, nil, nil},
			{"one-row", true, nil, nil},
			{"same-flag", false, &routing.CLIVariant{TargetFlag: "--issue"}, &routing.CLIVariant{TargetFlag: "--issue"}},
			{"empty-flag", false, &routing.CLIVariant{TargetFlag: "--issue"}, &routing.CLIVariant{}},
		} {
			t.Run(test.name, func(t *testing.T) {
				left, right := cliInputRow(), cliInputRow()
				left.CLI[0].Path, right.CLI[0].Path = "issue view", "issue view"
				left.CLI[0].Variant, right.CLI[0].Variant = test.left, test.right
				if test.sameRow {
					left.CLI = append(left.CLI, right.CLI...)
					assertCLIFault(t, requestkit.MountRowForTest(left), "issue view")
					return
				}
				right.Pattern = "/other/{id}"
				assertCLIFault(t, append(requestkit.MountRowForTest(left), requestkit.MountRowForTest(right)...), "issue view")
			})
		}
	})

	t.Run("examples", func(t *testing.T) {
		for _, examples := range [][]string{nil, {"comment update first"}, {"comment update first", ""}} {
			row := cliInputRow()
			row.CLI[0].Examples = examples
			assertCLIFault(t, requestkit.MountRowForTest(row), "examples")
		}
	})

	t.Run("bind-target", func(t *testing.T) {
		for _, bind := range []routing.CLIBind{
			{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "body"}, Item: true, Flag: "--body"},
			{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "body"}},
		} {
			row := cliInputRow()
			row.CLI[0].Bind = []routing.CLIBind{bind}
			assertCLIFault(t, requestkit.MountRowForTest(row), "item or flag")
		}
	})
}

func cliInputRow() core.RouteRowForTest {
	return core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Shape: core.RouteShapeForTest{Status: http.StatusNoContent},
		Query: struct {
			Limit int `query:"limit"`
		}{},
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: struct {
			Body string `json:"body"`
		}{}},
		CLI: []routing.CLIBinding{{Path: "comment update", Examples: []string{"comment update first", "comment update second"}}},
	}
}

func selectCLIArm(row *core.RouteRowForTest, in routing.RequestPart, name, value, member string) {
	kind := routing.BodyStateUnion
	if name == "kind" {
		kind = routing.BodyKindUnion
	}
	if in == routing.PartPath {
		row.Pattern += "/{kind}"
	}
	row.Body = routing.RequestBody{Kind: kind, Arms: map[string]reflect.Type{
		"open": reflect.TypeFor[struct{}](),
		"closed": reflect.TypeFor[struct {
			Reason string `json:"reason"`
		}](),
	}}
	row.CLI[0].Fixed = []routing.CLIFixed{{CLIInput: routing.CLIInput{In: in, Name: name}, Value: value}}
	row.CLI[0].Bind = []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: member}, Flag: "--reason"}}
}

func mountedCLIFixtureRows() []core.ApiRouteForTest {
	shape := core.RouteShapeForTest{Status: http.StatusNoContent}
	check := []routing.DataCheck{{Check: "author only", Input: routing.CLIInput{In: routing.PartPath, Name: "id"}, Code: apicode.NotAuthor.Name()}}
	update := cliInputRow()
	update.CLI[0].Fixed = []routing.CLIFixed{{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "limit"}, Value: 3}}
	update.CLI[0].Bind = []routing.CLIBind{
		{CLIInput: routing.CLIInput{In: routing.PartPath, Name: "id"}, Flag: "--comment"},
		{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "session"}, Flag: "--session"},
		{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "body"}, Item: true},
	}
	update.CLI[0].Examples = []string{"comment update new --comment c1", "comment update revised --comment c2", "comment update today --comment c3"}
	update.CLI[0].Text = []string{"id", "body"}
	update.CLI[0].Complete = []routing.CLICompletion{{Flag: "--comment", Operation: "GET /api/v2/issues/{key}/comments"}}
	update.DataChecks = check

	var routes []core.ApiRouteForTest
	for _, row := range []core.RouteRowForTest{
		update,
		{Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Versions: routing.OnlyV2, Shape: shape,
			Body: routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUploadForTest{}}, CLI: []routing.CLIBinding{{
				Path: "artifact upload", Bind: []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartBody, Name: "file"}, Flag: "--file"}},
				Examples: []string{"artifact upload --file spec.md", "artifact upload --file log.txt"},
			}}},
		{Method: http.MethodGet, Pattern: "/openapi", Versions: routing.OnlyV2, Shape: shape, NoCommand: "program-only:document"},
		{Method: http.MethodGet, Pattern: "/settings/delivery", Undecoded: true, Shape: shape, NoCommand: "program-only:delivery"},
		{Method: http.MethodGet, Pattern: "/delivery-rank", Undecoded: true, Query: cliRankQuery{}, Shape: shape,
			CLI: []routing.CLIBinding{{Path: "delivery list", Bind: []routing.CLIBind{
				{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "q"}, Flag: "--search"},
				{CLIInput: routing.CLIInput{In: routing.PartQuery, Name: "session"}, Flag: "--session"},
			}, Examples: []string{"delivery list --search deploy", "delivery list --session s1"}}}},
		{Method: http.MethodDelete, Pattern: "/comments/{id}", Versions: routing.OnlyV2, Shape: shape, DataChecks: check},
		{Method: http.MethodGet, Pattern: "/issues/{key}/comments", Versions: routing.OnlyV2, Shape: shape, CLI: []routing.CLIBinding{{
			Path: "comment list", Bind: []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartPath, Name: "key"}, Flag: "--issue"}},
			Variant:  &routing.CLIVariant{TargetFlag: "--issue", Flags: []string{"--issue", "--artifact-filter"}, Output: "issue comments"},
			Examples: []string{"comment list --issue ACME-1", "comment list --issue ACME-2"},
		}}},
		{Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Versions: routing.OnlyV2, Shape: shape, CLI: []routing.CLIBinding{{
			Path: "comment list", Bind: []routing.CLIBind{{CLIInput: routing.CLIInput{In: routing.PartPath, Name: "id"}, Flag: "--artifact"}},
			Variant:  &routing.CLIVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact comments"},
			Examples: []string{"comment list --artifact a1", "comment list --artifact a2"},
		}}},
	} {
		routes = append(routes, requestkit.MountRowForTest(row)...)
	}
	return routes
}

type cliRankQuery struct {
	Q       string   `query:"q"`
	Session []string `query:"session"`
}

func assertCLIFault(t *testing.T, routes []core.ApiRouteForTest, want string) {
	t.Helper()
	faults := api.ValidateCLIMetadataForTest(routes)
	if want == "" {
		if len(faults) != 0 {
			t.Fatalf("valid command metadata refused: %v", faults)
		}
		return
	}
	if len(faults) != 1 || !strings.Contains(faults[0], want) {
		t.Fatalf("faults = %v, want one fault containing %q", faults, want)
	}
	for _, route := range routes {
		if name := route.Method + " " + route.Pattern; route.Version == core.ApiV2ForTest && !strings.Contains(faults[0], name) {
			t.Errorf("fault %q does not name %s", faults[0], name)
		}
	}
}

func cliMemberOperations(t *testing.T, version core.ApiVersionForTest, routes []core.ApiRouteForTest) map[string]map[string]json.RawMessage {
	t.Helper()
	emitter, spec, err := api.OpenAPIDocumentForForTest(version, routes)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.OpenAPIEmitterFailuresForTest(emitter)) > 0 {
		t.Fatalf("emit /api/v%d: %v", version, api.OpenAPIEmitterFailuresForTest(emitter))
	}
	raw, err := api.EncodeOpenAPIForTest(spec)
	if err != nil {
		t.Fatal(err)
	}
	return readCLIMemberOperations(t, version, raw, len(routes))
}

func readCLIMemberOperations(t *testing.T, version core.ApiVersionForTest, raw []byte, routeCount int) map[string]map[string]json.RawMessage {
	t.Helper()
	var document struct {
		Paths map[string]map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	operations := make(map[string]map[string]json.RawMessage, routeCount)
	for pattern, item := range document.Paths {
		for method, operation := range item {
			members := map[string]json.RawMessage{}
			for _, key := range []string{"x-cli", "x-data-checks"} {
				if member, ok := operation[key]; ok {
					members[key] = member
				}
			}
			operations[strings.ToUpper(method)+" "+pattern] = members
		}
	}
	return operations
}

func assertCLIJSON(t *testing.T, name string, got map[string]json.RawMessage, want []byte) {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(encoded, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("%s: command metadata = %s, want %s", name, encoded, want)
	}
}

func cliMembersFixture(t *testing.T, operations map[string]map[string]json.RawMessage) {
	t.Helper()
	path := filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "dispatch-openapi-v2-cli-members.json")
	raw, err := json.MarshalIndent(operations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if *apitest.UpdateFixtures {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Errorf("the emitter's command metadata differs from %s; rerun with -update after checking the change", path)
	}
}
