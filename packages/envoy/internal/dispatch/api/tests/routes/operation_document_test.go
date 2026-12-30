//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func movedFrom(route core.ApiRoute) humaserve.StampedOperation {
	body := route.Body
	body.WritesContent = route.WritesContent
	return humaserve.StampedOperation{ApproveStates: route.ApproveStates, Facts: routing.Operation[struct{}, struct{}]{
		Huma:   huma.Operation{Method: route.Method, Path: strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version)), Description: route.Description},
		Policy: route.Policy(), Query: route.Query, Body: body, Answers: api.AnswerSetOfForTest(route.Shape),
	}.Facts()}
}

func humaPartOf(t *testing.T, version int, operations []humaserve.StampedOperation) humadoc.Part {
	t.Helper()
	sets, err := api.SchemaSets(version, operations)
	if err != nil {
		t.Fatal(err)
	}
	inputs := humadoc.Inputs{Names: api.SchemaNames(), Sets: sets}
	for _, operation := range operations {
		extensions, answers, keyed := api.OperationDocument(operation, version)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: operation.Facts, Extensions: extensions, Responses: answers, Keyed: keyed})
	}
	part, err := humadoc.Build(version, inputs)
	if err != nil {
		t.Fatal(err)
	}
	return part
}

// TestAMovedOperationKeepsItsIDNamesAndExtensions states each /api/v2 row of the table as the module
// operation it would be, with the stamps the table gave it, and holds it to the operation that the
// table's emitter writes for the row: its ID, description, extensions, parameters, request body and
// answers, each schema under the same name.
func TestAMovedOperationKeepsItsIDNamesAndExtensions(t *testing.T) {
	t.Parallel()
	hooks := api.OpenAPIHookRoutesForTest(core.ApiV2)
	var operations []humaserve.StampedOperation
	names := map[string]bool{}
	for _, route := range api.OpenAPIRoutesForTest(core.ApiV2) {
		name := route.Method + " " + route.Pattern
		if !route.Columns || hooks[name] {
			continue
		}
		operations = append(operations, movedFrom(route))
		names[name] = true
	}
	if len(operations) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	part := humaPartOf(t, 2, operations)
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var emitted struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(files[1].Bytes, &emitted); err != nil {
		t.Fatal(err)
	}
	for name := range names {
		method, path, _ := strings.Cut(name, " ")
		row := emitted.Paths[path][strings.ToLower(method)]
		var moved map[string]any
		if err := json.Unmarshal(part.Paths[path][strings.ToLower(method)], &moved); err != nil {
			t.Errorf("%s: the Huma part states %q: %v", name, part.Paths[path][strings.ToLower(method)], err)
			continue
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
// table's emitter writes.
func TestAMovedEntryOfV1KeepsItsBytes(t *testing.T) {
	t.Parallel()
	hooks := api.OpenAPIHookRoutesForTest(core.ApiV1)
	var operations []humaserve.StampedOperation
	names := map[string]bool{}
	for _, route := range api.OpenAPIRoutesForTest(core.ApiV1) {
		name := route.Method + " " + route.Pattern
		switch {
		case hooks[name]:
			operations = append(operations, movedFromHook(route))
		case route.Columns:
			operations = append(operations, movedFrom(route))
		default:
			continue
		}
		names[name] = true
	}
	if len(operations) == len(hooks) || len(hooks) == 0 {
		t.Fatalf("the table holds %d test hooks and %d rows of both versions", len(hooks), len(operations)-len(hooks))
	}
	part := humaPartOf(t, 1, operations)
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var emitted struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(files[0].Bytes, &emitted); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		method, path, _ := strings.Cut(name, " ")
		moved := part.Paths[path][strings.ToLower(method)]
		var row bytes.Buffer
		if err := json.Compact(&row, emitted.Paths[path][strings.ToLower(method)]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if differences := routing.OperationDiff(row.Bytes(), moved); len(differences) > 0 {
			t.Errorf("%s changes a value when it moves: %q", name, differences)
		} else if !bytes.Equal(row.Bytes(), moved) {
			t.Errorf("%s is written as\n%s\nwant the bytes\n%s", name, moved, row.Bytes())
		}
	}
}

func movedFromHook(route core.ApiRoute) humaserve.StampedOperation {
	shape := route.ShapeForAPI()
	route.Query, route.Body = shape.Params, routing.RequestBody{Optional: shape.OptionalRequest}
	switch {
	case shape.OpaqueRequest != "":
		route.Body.Kind, route.Body.Opaque = routing.BodyBytes, shape.OpaqueRequest
	case shape.Multipart:
		route.Body.Kind, route.Body.Type = routing.BodyUpload, shape.Request
	case shape.Request != nil:
		route.Body.Kind, route.Body.Type = routing.BodyJSON, shape.Request
	}
	moved := movedFrom(route)
	moved.Facts.Policy.TestHook = true
	return moved
}
