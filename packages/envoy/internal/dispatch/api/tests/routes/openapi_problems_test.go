//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

// The /api/v2 document offers problem content only where a route's form is the problem
// (Policy.RefusalForm). A route in that form answers each status of 400 or more and its default as
// application/problem+json alone, each schema there requiring the problem's members and holding no
// other than it declares; each 2xx status but 204 of such a route's keyed operation lists Problem
// as well, since ANSWER_NOT_KEPT answers at the first answer's status; and the 410 of such a route
// that declares ARTIFACT_DELETED holds that refusal's members. Every other route
// answers ErrorBody under application/json and no problem anywhere. Both the table's document and
// a document rendered with every bound row in the problem form are checked against those forms.
func TestARouteOffersProblemContentOnlyInTheProblemForm(t *testing.T) {
	t.Parallel()
	t.Run("the document the table renders", func(t *testing.T) {
		t.Parallel()
		tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
		document, _ := tree.(map[string]any)
		if bound, other, _ := holdV2Problems(t, document, api.OpenAPIRoutesForTest(core.ApiV2ForTest)); bound+other == 0 {
			t.Fatal("the document the table renders held no /api/v2 operation, so this read nothing")
		}
		for _, name := range []string{"Problem", "ProblemStep"} {
			if apitest.OpenAPIAt(document, "components", "schemas", name) == nil {
				t.Errorf("the document declares no component %s", name)
			}
		}
	})
	t.Run("every bound row in the problem form", func(t *testing.T) {
		t.Parallel()
		routes := api.OpenAPIRoutesForTest(core.ApiV2ForTest)
		for index := range routes {
			if core.ApiRouteDecodedForTest(routes[index]) {
				routes[index].RefusalForm = core.RefusalProblem
			}
		}
		rendered, err := api.RenderV2OpenAPIDocumentForTest(routes, false)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(rendered, &document); err != nil {
			t.Fatal(err)
		}
		bound, other, deleted := holdV2Problems(t, document, routes)
		if bound == 0 || other == 0 || deleted == 0 {
			t.Fatalf("the document held %d operations in the problem form, %d others and %d that declare ARTIFACT_DELETED, want some of each",
				bound, other, deleted)
		}
	})
}

func holdV2Problems(t *testing.T, document map[string]any, routes []core.ApiRouteForTest) (bound, other, deleted int) {
	t.Helper()
	schemas := apitest.OpenAPIAt(document, "components", "schemas")
	var components func(schema any) []map[string]any
	components = func(schema any) []map[string]any {
		node, _ := schema.(map[string]any)
		if reference, named := node["$ref"].(string); named {
			component, _ := schemas[strings.TrimPrefix(reference, api.SchemaPrefix)].(map[string]any)
			return []map[string]any{component}
		}
		var named []map[string]any
		for _, combinator := range []string{"anyOf", "oneOf"} {
			arms, _ := node[combinator].([]any)
			for _, arm := range arms {
				named = append(named, components(arm)...)
			}
		}
		return named
	}
	referenceOf := func(content map[string]any, mediaType string) string {
		reference, _ := apitest.OpenAPIAt(content, mediaType, "schema")["$ref"].(string)
		return strings.TrimPrefix(reference, api.SchemaPrefix)
	}
	problemMembers := []string{"type", "title", "status", "detail", "code", "error"}
	holdProblems := func(name, status string, named []map[string]any) {
		for _, component := range named {
			required, _ := component["required"].([]any)
			for _, member := range problemMembers {
				if !slices.Contains(required, any(member)) {
					t.Errorf("%s's %s answers a schema that does not require %s: %v", name, status, member, component)
				}
			}
			if component["additionalProperties"] != false {
				t.Errorf("%s's %s answers a schema that is not closed: %v", name, status, component)
			}
		}
	}
	for _, route := range routes {
		if route.Version != core.ApiV2ForTest {
			continue
		}
		name := route.Method + " " + route.Pattern
		responses := apitest.OpenAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method), "responses")
		if responses == nil {
			t.Errorf("%s has no responses in the document", name)
			continue
		}
		if core.ApiRouteRefusalFormForTest(route) != apirefusal.V2Problem {
			other++
			plain := "ErrorBody"
			if core.KeyedMethodForTest(route) {
				plain = "ErrorBodyWithInvocationSteps"
			}
			if def := apitest.OpenAPIAt(responses, "default", "content"); referenceOf(def, "application/json") != plain || len(def) != 1 {
				t.Errorf("%s is not in the problem form, and its default answer lists %v, want %s under application/json alone", name, def, plain)
			}
			for _, status := range slices.Sorted(maps.Keys(responses)) {
				if content := apitest.OpenAPIAt(responses, status, "content"); content[apirefusal.ProblemContentType] != nil {
					t.Errorf("%s is not in the problem form, and its %s lists %v", name, status, slices.Sorted(maps.Keys(content)))
				}
			}
			continue
		}
		bound++
		problem := "Problem"
		if core.KeyedMethodForTest(route) {
			problem = "ProblemWithInvocationSteps"
		}
		if def := apitest.OpenAPIAt(responses, "default", "content"); referenceOf(def, apirefusal.ProblemContentType) != problem || len(def) != 1 {
			t.Errorf("%s is in the problem form, and its default answer lists %v, want %s under %s alone", name, def, problem, apirefusal.ProblemContentType)
		}
		for _, status := range slices.Sorted(maps.Keys(responses)) {
			code, err := strconv.Atoi(status)
			numeric := err == nil
			content := apitest.OpenAPIAt(responses, status, "content")
			switch {
			case status == "default" || numeric && code >= http.StatusBadRequest:
				if types := slices.Sorted(maps.Keys(content)); !slices.Equal(types, []string{apirefusal.ProblemContentType}) {
					t.Errorf("%s answers %s as %v, want %s alone", name, status, types, apirefusal.ProblemContentType)
					continue
				}
				named := components(apitest.OpenAPIAt(content, apirefusal.ProblemContentType, "schema"))
				if len(named) == 0 {
					t.Errorf("%s's %s names no component schema", name, status)
				}
				holdProblems(name, status, named)
			case numeric && code/100 == 2 && code != http.StatusNoContent && core.KeyedMethodForTest(route):
				schema := apitest.OpenAPIAt(content, apirefusal.ProblemContentType, "schema")
				if referenceOf(content, apirefusal.ProblemContentType) != "Problem" && !slices.Contains(openAPIAnyOfRefs(schema), api.SchemaPrefix+"Problem") {
					t.Errorf("%s is keyed, and its %s lists %v, want Problem under %s for ANSWER_NOT_KEPT, alone or beside the problem of the write's own refusal",
						name, status, slices.Sorted(maps.Keys(content)), apirefusal.ProblemContentType)
				}
				holdProblems(name, status, components(schema))
			}
		}
		if !slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.ArtifactDeleted }) {
			continue
		}
		deleted++
		schema := apitest.OpenAPIAt(responses, "410", "content", apirefusal.ProblemContentType, "schema")
		rich := slices.ContainsFunc(components(schema), func(component map[string]any) bool {
			properties, _ := component["properties"].(map[string]any)
			return properties["deleted_at"] != nil && properties["deleted_by"] != nil
		})
		if !rich || !slices.Contains(openAPIAnyOfRefs(schema), api.SchemaPrefix+problem) {
			t.Errorf("%s declares ARTIFACT_DELETED, and its 410 lists %v, want the schema with deleted_at and deleted_by beside %s", name, schema, problem)
		}
	}
	return bound, other, deleted
}
