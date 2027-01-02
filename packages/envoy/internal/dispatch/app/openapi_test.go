//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type statedDocument struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

type statedOperation struct {
	Description string `json:"description"`
	ID          string `json:"operationId"`
	TestHook    bool   `json:"x-test-hook"`
	Parameters  []struct {
		Name string `json:"name"`
	} `json:"parameters"`
	Responses    map[string]json.RawMessage `json:"responses"`
	RefusalCodes map[string]json.RawMessage `json:"x-refusal-codes"`
}

func readDocument(t *testing.T, rendered []byte) statedDocument {
	t.Helper()
	var document statedDocument
	if err := json.Unmarshal(rendered, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

// TestTheJoinedDocumentHoldsEachOperationOnce renders the documents of the module list with the
// scratch module added: they hold each composed route once and beside them only the RUM forward, which
// package routes mounts itself (api.InternalMount), a test hook in the
// hooks' own document alone and none in that of /api/internal, and every path and schema of package
// api's rows stays as it was but for a schema that both parts name.
func TestTheJoinedDocumentHoldsEachOperationOnce(t *testing.T) {
	t.Parallel()
	rows, err := api.RenderOpenAPI(apptest.Composed(true))
	if err != nil {
		t.Fatal(err)
	}
	composition := app.BuildSets(append(app.Modules(), scratchModule()), append(humadoc.Sets(), scratchops.Operations), everyRouteDeps)
	joined, err := composition.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	composed := map[string]bool{api.RUMForward.Method + " " + api.RUMForward.Pattern: true}
	for _, route := range composition.Routes {
		composed[route.Key()] = true
	}
	stated := map[string]bool{}
	for _, file := range joined {
		for path, methods := range readDocument(t, file.Bytes).Paths {
			if hook := strings.Contains(path, "/_test"); hook != (file.Path == api.OpenAPITestHooksDocumentPath) {
				t.Errorf("%s states %s, whose path is a test hook's: %t", file.Path, path, hook)
			}
			for method := range methods {
				key := strings.ToUpper(method) + " " + path
				if stated[key] {
					t.Errorf("%s states %s, which another document states too", file.Path, key)
				}
				if !composed[key] {
					t.Errorf("%s states %s, which no module composes", file.Path, key)
				}
				stated[key] = true
			}
		}
	}
	for _, route := range composition.Routes {
		if !stated[route.Key()] {
			t.Errorf("%s of module %s is composed, and the document does not state it", route.Key(), route.Module)
		}
	}
	type wantedOperation struct {
		path, method, id string
		mediaType        string
		hook             bool
		parameters       []string
		statuses         []string
		refusal          string
	}
	documents := [][]wantedOperation{
		{
			{"/api/v1/scratch/paints/{name}", "get", "getApiV1ScratchPaintsByName", "application/json", false, []string{"name", "shade", "session"}, []string{"200", "400"}, "ErrorBody"},
			{"/api/v1/projects/{key}/scratch-paints", "post", "postApiV1ProjectsByKeyScratchPaints", "application/json", false, []string{"key", "session"}, []string{"201", "400"}, "ErrorBody"},
		},
		{
			{"/api/v2/scratch/paints/{name}", "get", "getApiV2ScratchPaintsByName", "application/json", false, []string{"name", "shade", "session"}, []string{"200", "400"}, "Problem"},
			{"/api/v2/scratch/paints/{name}/coats", "get", "getApiV2ScratchPaintsByNameCoats", "text/event-stream", false, nil, []string{"200", "400"}, "Problem"},
			{"/api/v2/projects/{key}/scratch-paints", "post", "postApiV2ProjectsByKeyScratchPaints", "application/json", false,
				[]string{"key", "Idempotency-Key", "Dispatch-Invocation-Id", "Dispatch-Invocation-Digest", "session"}, []string{"201", "400"}, "ProblemWithInvocationSteps"},
		},
		nil,
	}
	tint := wantedOperation{"/api/v2/projects/{key}/scratch-tints", "post", "postApiV2ProjectsByKeyScratchTints", "application/json", false,
		[]string{"key", "Idempotency-Key", "Dispatch-Invocation-Id", "Dispatch-Invocation-Digest", "session"}, []string{"201", "400"}, "ProblemWithInvocationSteps"}
	decal := tint
	decal.path, decal.id = "/api/v2/projects/{key}/scratch-decals", "postApiV2ProjectsByKeyScratchDecals"
	documents[1] = append(documents[1], tint, decal)
	if everyRouteDeps.TestHooks.On() {
		documents = append(documents, []wantedOperation{
			{"/api/v1/scratch/_test/strip", "post", "postApiV1ScratchTestStrip", "application/json", true, nil, []string{"200"}, "ErrorBody"},
			{"/api/v2/_test/scratch/strip", "post", "postApiV2TestScratchStrip", "application/json", true, nil, []string{"200"}, "ProblemWithInvocationSteps"},
		})
	}
	if len(joined) != len(documents) {
		t.Fatalf("the module list renders %d documents, want %d", len(joined), len(documents))
	}
	for index, stated := range documents {
		before, after := readDocument(t, rows[index].Bytes), readDocument(t, joined[index].Bytes)
		for _, want := range stated {
			raw, held := after.Paths[want.path][want.method]
			if !held {
				t.Errorf("%s states no %s %s", joined[index].Path, want.method, want.path)
				continue
			}
			var got statedOperation
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			var parameters []string
			for _, parameter := range got.Parameters {
				parameters = append(parameters, parameter.Name)
			}
			if got.ID != want.id || got.TestHook != want.hook || want.parameters != nil && !slices.Equal(parameters, want.parameters) {
				t.Errorf("%s %s is %s, a test hook %t, with parameters %v, want %s, %t and %v",
					want.method, want.path, got.ID, got.TestHook, parameters, want.id, want.hook, want.parameters)
			}
			for _, status := range append(want.statuses, "default") {
				if got.Responses[status] == nil {
					t.Errorf("%s %s states no answer %s: %s", want.method, want.path, status, raw)
				}
			}
			if answer := string(got.Responses[want.statuses[0]]); !strings.Contains(answer, `"`+want.mediaType+`"`) {
				t.Errorf("%s %s states its answer %s as %s, want %s", want.method, want.path, want.statuses[0], answer, want.mediaType)
			}
			if stated := got.RefusalCodes["QUERY_KEY_UNKNOWN"] != nil; stated == (strings.HasPrefix(want.path, "/api/v1/") || want.hook) {
				t.Errorf("%s %s states QUERY_KEY_UNKNOWN among its refusal codes: %t", want.method, want.path, stated)
			}
			if !strings.Contains(string(got.Responses["default"]), `"#/components/schemas/`+want.refusal+`"`) {
				t.Errorf("%s %s states its default refusal as %s, want %s", want.method, want.path, got.Responses["default"], want.refusal)
			}
		}
		if index == 1 {
			holdsTheFieldsOfADecal(t, after.Paths[decal.path][decal.method])
		}
		for path, methods := range before.Paths {
			for method, raw := range methods {
				if !bytes.Equal(after.Paths[path][method], raw) {
					t.Errorf("%s %s of a row changed in the joined document", method, path)
				}
			}
		}
		for name, schema := range before.Components.Schemas {
			shared := name == "ErrorBody" || name == "ErrorBodyWithInvocationSteps" || name == "InvocationStep" || name == "QueryKeyUnknownBody" || strings.HasPrefix(name, "WriteRecipient")
			if now := after.Components.Schemas[name]; !shared && !sameJSON(t, schema, now) {
				t.Errorf("the schema %s of the rows changed in the joined document: %s, was %s", name, now, schema)
			}
			if differences := routing.ClientShapeDiff(schema, after.Components.Schemas[name]); len(differences) > 0 {
				t.Errorf("the schema %s differs in the joined document: %v", name, differences)
			}
		}
	}
}

// holdsTheFieldsOfADecal reads the form that the document states of an upload whose fields Huma reads: the
// members of its JSON body, with the file beside them.
func holdsTheFieldsOfADecal(t *testing.T, operation json.RawMessage) {
	t.Helper()
	var stated struct {
		RequestBody struct {
			Content map[string]struct {
				Schema struct {
					Required   []string
					Properties map[string]json.RawMessage
				}
			}
		}
	}
	if err := json.Unmarshal(operation, &stated); err != nil {
		t.Fatal(err)
	}
	form := stated.RequestBody.Content["multipart/form-data"].Schema
	fields := slices.Sorted(maps.Keys(form.Properties))
	if want := []string{"batch", "content", "digest", "file", "finish", "made_at", "name", contracts.DispatchUploadSourceField}; !slices.Equal(fields, want) || !slices.Equal(form.Required, []string{"name"}) {
		t.Fatalf("the form of a decal has the fields %v and requires %v, want %v and the name: %s", fields, form.Required, want, operation)
	}
	for field, want := range map[string]string{
		"name":    `{"type":"string","minLength":1,"maxLength":20}`,
		"content": `{"type":"string"}`,
		"finish":  `{"type":"string","description":"Send its JSON, as the JSON body holds it."}`,
		"made_at": `{"type":"string","format":"date-time"}`,
		"batch":   `{"type":"string"}`,
		"digest":  `{"type":"string","format":"base64"}`,
	} {
		if !sameJSON(t, form.Properties[field], json.RawMessage(want)) {
			t.Errorf("the form of a decal states %s as %s, want %s", field, form.Properties[field], want)
		}
	}
}

func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var left, right any
	if err := errors.Join(json.Unmarshal(a, &left), json.Unmarshal(b, &right)); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(left, right)
}

// TestTheDocumentIsPackageAPIsWhereNoSetDeclaresAnOperation holds each document's bytes, whose
// escapes an encoding of it again would change.
func TestTheDocumentIsPackageAPIsWhereNoSetDeclaresAnOperation(t *testing.T) {
	t.Parallel()
	rows, err := api.RenderOpenAPI(apptest.Composed(true))
	if err != nil {
		t.Fatal(err)
	}
	files, err := app.BuildSets(app.Modules(), nil, everyRouteDeps).RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	for index, file := range files {
		if file.Version != rows[index].Version || file.Path != rows[index].Path || !bytes.Equal(file.Bytes, rows[index].Bytes) {
			t.Errorf("%s is not the bytes package api renders", file.Path)
		}
	}
}

// TestTheDocumentIsWrittenWhereAModuleServesAComputation puts an operation in the place of the
// computation POST /api/v2/markdown-round-trips. The row of its /api/v1 address admits a limited token
// because the computation stores nothing, so the table refuses that row where it cannot see the operation.
func TestTheDocumentIsWrittenWhereAModuleServesAComputation(t *testing.T) {
	t.Parallel()
	type input struct{ routing.Chain }
	set := routing.NewSet("scratch", routing.Policy{})
	computation := routing.Declare(set, routing.Operation[input, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/markdown-round-trips", Description: "Render a text."},
		Policy: routing.Policy{
			Versions: routing.OnlyV2, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Resource: "markdown-round-trips", Kind: routing.KindComputation, Scope: routing.ScopeNoWrite, DelegationRead: true,
		},
	})
	moved := apptest.Replacing([]routing.Binding{routing.Bind(computation, func(context.Context, *input) (*struct{}, error) {
		return nil, nil
	}, routing.Hooks{})}, "POST /api/v2/markdown-round-trips")
	before, err := app.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	after, err := app.BuildSets(moved, append(humadoc.Sets(), set), everyRouteDeps).RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	const predecessor = "/api/v1/markdown/round-trip"
	was, is := readDocument(t, before[0].Bytes).Paths[predecessor]["post"], readDocument(t, after[0].Bytes).Paths[predecessor]["post"]
	if len(was) == 0 || !bytes.Equal(was, is) {
		t.Errorf("the /api/v1 document states POST %s as %.300s, want it as before the move: %.300s", predecessor, is, was)
	}
	var stated statedOperation
	if err := json.Unmarshal(readDocument(t, after[1].Bytes).Paths["/api/v2/markdown-round-trips"]["post"], &stated); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stated.Description, "Render a text.") {
		t.Errorf("the /api/v2 document states the computation as %.300q, want the module's operation", stated.Description)
	}
}

type scratchDraft struct {
	Words string `json:"words"`
}

// TestTheDocumentStatesAnAnswerOfJSONOrEvents, of which the operation says nothing: the JSON with its schema,
// and the event stream beside it with none.
func TestTheDocumentStatesAnAnswerOfJSONOrEvents(t *testing.T) {
	t.Parallel()
	set := routing.NewSet("drafts", routing.Policy{Resource: "scratch-drafts"})
	binding := routing.Bind(routing.Declare(set, routing.Operation[struct{}, routing.JSONOrEvents[scratchDraft]]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/draft", Description: "Read a draft."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindSingleton,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}, Versions: routing.OnlyV2,
		},
	}), func(context.Context, *struct{}) (*routing.JSONOrEvents[scratchDraft], error) {
		return routing.AsJSON(scratchDraft{}), nil
	}, routing.Hooks{})
	files, err := app.BuildSets(append(app.Modules(), apptest.Serving("drafts", binding)), append(humadoc.Sets(), set), everyRouteDeps).RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		read, stated := readDocument(t, file.Bytes).Paths["/api/v2/scratch/draft"]["get"]
		if !stated {
			continue
		}
		var operation statedOperation
		if err := json.Unmarshal(read, &operation); err != nil {
			t.Fatal(err)
		}
		var success struct {
			Description string                    `json:"description"`
			Content     map[string]map[string]any `json:"content"`
		}
		if err := json.Unmarshal(operation.Responses["200"], &success); err != nil {
			t.Fatal(err)
		}
		events, streams := success.Content[routing.EventStreamType]
		if len(success.Content) != 2 || success.Content["application/json"]["schema"] == nil || !streams || len(events) != 0 || !strings.Contains(success.Description, routing.EventStreamType) {
			t.Errorf("%s states %+v, want the JSON with its schema and the event stream with none", file.Path, success)
		}
		return
	}
	t.Error("no document states the operation")
}
