//go:build testhooks

package documents_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type contentWriteOperation struct {
	RequestBody struct {
		Content map[string]struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

type contentWriteDocument struct {
	Paths      map[string]map[string]contentWriteOperation `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

func (document contentWriteDocument) requestProperties(t *testing.T, schema json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var object struct {
		Ref        string                     `json:"$ref"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &object); err != nil {
		t.Fatalf("read a request schema %s: %v", schema, err)
	}
	if name, named := strings.CutPrefix(object.Ref, "#/components/schemas/"); named {
		component, held := document.Components.Schemas[name]
		if !held {
			t.Fatalf("a request schema names the component %s, which the document does not hold", name)
		}
		return document.requestProperties(t, component)
	}
	return object.Properties
}

// Every route the table declares WritesContent takes delete_count, the count of deletes its
// caller made the content at, in each body it takes, as the committed documents a generated
// client is written from describe it: the component schema of a JSON body and the form of a
// multipart one. A rebuild states no least count: Huma holds a body to its schema, and a rebuild at a
// count below 0 is answered as one at any count below the document's. No other route's body names it, so a route that stores no caller's content in a
// document, an agent's upload among them, offers no count it would never read. A content write
// added later without the field fails here, and one added without the declaration fails
// TestOnlyDeclaredRoutesWriteContent.
func TestEveryContentWriteRouteTakesTheDeleteCount(t *testing.T) {
	t.Parallel()
	documents := map[string]contentWriteDocument{}
	documentOf := func(route core.ApiRouteForTest) contentWriteDocument {
		path := testserver.OpenAPIPathOf(route)
		document, read := documents[path]
		if !read {
			if err := json.Unmarshal(testserver.CommittedOpenAPIAt(t, path), &document); err != nil {
				t.Fatalf("read the committed %s: %v", path, err)
			}
			documents[path] = document
		}
		return document
	}
	declared, bodies := 0, 0
	visits := apptest.VisitsOf(t, true, apptest.EveryRoute)
	for _, route := range apptest.Table(true) {
		name := route.Method + " " + route.Pattern
		document := documentOf(route)
		operation, held := document.Paths[route.Pattern][strings.ToLower(route.Method)]
		visits.Add(route)
		if !slices.ContainsFunc(core.RoutesAndEntries([]core.ApiRouteForTest{route}), func(answering core.ApiRouteForTest) bool { return answering.WritesContent }) {
			for media, body := range operation.RequestBody.Content {
				bodies++
				if _, named := document.requestProperties(t, body.Schema)["delete_count"]; named {
					t.Errorf("%s is not declared WritesContent and its %s body names delete_count", name, media)
				}
			}
			continue
		}
		declared++
		if !held || len(operation.RequestBody.Content) == 0 {
			t.Errorf("%s writes content and its committed operation takes no request body", name)
			continue
		}
		for media, body := range operation.RequestBody.Content {
			field, named := document.requestProperties(t, body.Schema)["delete_count"]
			if !named {
				t.Errorf("%s writes content and its %s body names no delete_count", name, media)
				continue
			}
			var schema struct {
				Type    any    `json:"type"`
				Minimum *int64 `json:"minimum"`
			}
			if err := json.Unmarshal(field, &schema); err != nil {
				t.Fatalf("read %s's %s delete_count %s: %v", name, media, field, err)
			}
			rebuilds := slices.Contains([]string{"/api/v1/artifacts/{id}/rebuild", "/api/v2/artifacts/{id}/rebuilds"}, route.Pattern)
			if !strings.Contains(string(field), `"integer"`) || rebuilds != (schema.Minimum == nil) || !rebuilds && *schema.Minimum != 0 {
				t.Errorf("%s's %s delete_count is %s, want an integer of 0 or more, and for a rebuild an integer", name, media, field)
			}
		}
	}
	if declared == 0 || bodies == 0 {
		t.Fatalf("UNKNOWN: %d routes declared WritesContent and %d bodies of the others were read, so the field was not held to both", declared, bodies)
	}
	t.Logf("%d routes declared WritesContent, each read in the committed documents, and %d request bodies of the other routes", declared, bodies)
}
