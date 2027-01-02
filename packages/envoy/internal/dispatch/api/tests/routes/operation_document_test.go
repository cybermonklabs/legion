//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/docbuild"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func movedFrom(route core.ApiRoute) humaserve.StampedOperation {
	facts := routing.Operation[struct{}, struct{}]{
		Huma:   huma.Operation{Method: route.Method, Description: route.Description},
		Policy: route.Policy(),
	}.Facts()
	facts.Huma.Path = strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))
	facts.Ref.Path = facts.Huma.Path
	facts.Query, facts.Body, facts.Answers = route.Query, route.Body, api.AnswerSetOfForTest(route.Shape)
	facts.Huma.DefaultStatus, facts.Body.WritesContent = facts.Answers.Status, route.WritesContent
	return humaserve.StampedOperation{Version: route.Version, ApproveStates: route.ApproveStates, Facts: facts}
}

func humaPartOf(t *testing.T, version int, operations []humaserve.StampedOperation) humadoc.Part {
	t.Helper()
	part, err := docbuild.Part(api.OpenAPIFile{Version: version}, apptest.Composed(version == 0), operations)
	if err != nil {
		t.Fatal(err)
	}
	return part
}

// TestAMovedOperationKeepsItsIDNamesAndExtensions states each /api/v2 row of the table as the module
// operation it would be, with the stamps the table gave it, and holds it to the operation that the
// table's emitter writes for the row: its ID, description, extensions, parameters, request body and
// answers, each schema under the same name. Where Huma reads the operation, its parameters and the bounds
// of its list come from the operation's input, which a row does not have, and it adds the codes of its own refusals.
func TestAMovedOperationKeepsItsIDNamesAndExtensions(t *testing.T) {
	t.Parallel()
	var operations []humaserve.StampedOperation
	readByHuma := map[string]bool{}
	for _, route := range api.OpenAPIRoutesForTest(core.ApiV2, apptest.Composed(false)) {
		if !route.Columns {
			continue
		}
		operations = append(operations, movedFrom(route))
		readByHuma[route.Method+" "+route.Pattern] = !route.Policy().Undecoded
	}
	if len(operations) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	part := humaPartOf(t, 2, operations)
	files, err := api.RenderOpenAPI(apptest.Composed(false))
	if err != nil {
		t.Fatal(err)
	}
	var emitted struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(files[1].Bytes, &emitted); err != nil {
		t.Fatal(err)
	}
	for name, byHuma := range readByHuma {
		method, path, _ := strings.Cut(name, " ")
		row := emitted.Paths[path][strings.ToLower(method)]
		var moved map[string]any
		if err := json.Unmarshal(part.Paths[path][strings.ToLower(method)], &moved); err != nil {
			t.Errorf("%s: the Huma part states %q: %v", name, part.Paths[path][strings.ToLower(method)], err)
			continue
		}
		if byHuma {
			for _, fromInput := range []string{"parameters", "x-list"} {
				delete(row, fromInput)
				delete(moved, fromInput)
			}
			codes := row["x-refusal-codes"].(map[string]any)
			for _, code := range []string{"QUERY_KEY_UNKNOWN", "INVALID_INPUT", "CAP_EXCEEDED"} {
				codes[code] = float64(http.StatusBadRequest)
			}
		}
		for key := range row {
			if !reflect.DeepEqual(moved[key], row[key]) {
				got, _ := json.Marshal(moved[key])
				want, _ := json.Marshal(row[key])
				t.Errorf("%s states %s as %.600s, want %.600s", name, key, got, want)
			}
		}
		for key := range moved {
			if _, held := row[key]; !held {
				t.Errorf("%s states %s, which its row does not", name, key)
			}
		}
	}
}

// TestAMovedEntryOfV1KeepsItsBytes states each /api/v1 route that a module can take, a row of both
// versions or a test hook, as the operation it would be, and holds its entry to the bytes that the
// table's emitter writes in the document that states the route, which for a hook is the hooks' own.
func TestAMovedEntryOfV1KeepsItsBytes(t *testing.T) {
	t.Parallel()
	composed, moved := apptest.Composed(true), map[string][]humaserve.StampedOperation{}
	for _, route := range api.OpenAPIRoutesForTest(core.ApiV1, composed) {
		if route.Columns {
			moved[api.OpenAPIDocumentPath] = append(moved[api.OpenAPIDocumentPath], movedFrom(route))
		}
	}
	for _, route := range api.OpenAPIHookRoutesForTest(composed) {
		if route.Version == core.ApiV1 {
			moved[api.OpenAPITestHooksDocumentPath] = append(moved[api.OpenAPITestHooksDocumentPath], movedFromHook(route))
		}
	}
	if len(moved) != 2 {
		t.Fatalf("the table holds %d test hooks and %d rows of both versions",
			len(moved[api.OpenAPITestHooksDocumentPath]), len(moved[api.OpenAPIDocumentPath]))
	}
	files, err := api.RenderOpenAPI(composed)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		operations := moved[file.Path]
		if len(operations) == 0 {
			continue
		}
		part := humaPartOf(t, file.Version, operations)
		var emitted struct {
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(file.Bytes, &emitted); err != nil {
			t.Fatal(err)
		}
		for _, operation := range operations {
			route := operation.Route()
			name, method := route.Method+" "+route.Pattern, strings.ToLower(route.Method)
			entry := part.Paths[route.Pattern][method]
			var row bytes.Buffer
			if err := json.Compact(&row, emitted.Paths[route.Pattern][method]); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if differences := routing.OperationDiff(row.Bytes(), entry); len(differences) > 0 {
				t.Errorf("%s changes a value when it moves: %q", name, differences)
			} else if !bytes.Equal(row.Bytes(), entry) {
				at := 0
				for at < min(len(entry), row.Len()) && entry[at] == row.Bytes()[at] {
					at++
				}
				t.Errorf("%s differs at byte %d: it is written as %.120q, want %.120q", name, at, entry[at:], row.Bytes()[at:])
			}
		}
	}
}

func movedFromHook(route core.ApiRoute) humaserve.StampedOperation {
	shape := route.ShapeForAPI()
	route.Query, route.Body = shape.Params, routing.RequestBody{Optional: shape.OptionalRequest}
	switch {
	case shape.Multipart:
		route.Body.Kind, route.Body.Type = routing.BodyUpload, shape.Request
	case shape.Request != nil:
		route.Body.Kind, route.Body.Type = routing.BodyJSON, shape.Request
	}
	moved := movedFrom(route)
	moved.Facts.Policy.TestHook = true
	return moved
}
