//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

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
	documents[1] = append(documents[1], tint)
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
		for path, methods := range before.Paths {
			for method, raw := range methods {
				if !bytes.Equal(after.Paths[path][method], raw) {
					t.Errorf("%s %s of a row changed in the joined document", method, path)
				}
			}
		}
		for name, schema := range before.Components.Schemas {
			shared := name == "ErrorBody" || name == "ErrorBodyWithInvocationSteps" || name == "InvocationStep" || name == "QueryKeyUnknownBody" || strings.HasPrefix(name, "WriteRecipient")
			now := withoutRecipientsOfAMovedWrite(t, before, after, name)
			if !shared && !sameJSON(t, schema, now) {
				t.Errorf("the schema %s of the rows changed in the joined document: %s, was %s", name, now, schema)
			}
			if differences := routing.ClientShapeDiff(schema, now); len(differences) > 0 {
				t.Errorf("the schema %s differs in the joined document: %v", name, differences)
			}
		}
	}
}

// withoutRecipientsOfAMovedWrite is the schema name of the joined document, without write_recipients where a
// write that the rows do not hold answers it. The answer of a write states that member. So a schema that is also
// a part of other answers loses it in the rows' document when its one write becomes an operation, and the joined
// document states it as before. A schema that differs in anything else stays whole.
func withoutRecipientsOfAMovedWrite(t *testing.T, rows, joined statedDocument, name string) json.RawMessage {
	t.Helper()
	const member = "write_recipients"
	now := joined.Components.Schemas[name]
	before, after := objectOf(t, rows.Components.Schemas[name]), objectOf(t, now)
	was, _ := before["properties"].(map[string]any)
	is, _ := after["properties"].(map[string]any)
	if was[member] != nil || !reflect.DeepEqual(is[member], map[string]any{"$ref": "#/components/schemas/WriteRecipients"}) {
		return now
	}
	delete(is, member)
	if !reflect.DeepEqual(before, after) || !aMovedWriteAnswers(t, rows, joined, name) {
		return now
	}
	rest, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	return rest
}

func aMovedWriteAnswers(t *testing.T, rows, joined statedDocument, name string) bool {
	t.Helper()
	for path, methods := range joined.Paths {
		for method, raw := range methods {
			if method == "get" || rows.Paths[path][method] != nil {
				continue
			}
			var operation struct {
				Responses map[string]struct {
					Content map[string]struct {
						Schema struct {
							Ref string `json:"$ref"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			}
			if err := json.Unmarshal(raw, &operation); err != nil {
				t.Fatal(err)
			}
			for status, answer := range operation.Responses {
				for _, content := range answer.Content {
					if strings.HasPrefix(status, "2") && content.Schema.Ref == "#/components/schemas/"+name {
						return true
					}
				}
			}
		}
	}
	return false
}

func objectOf(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	if raw == nil {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	object, _ := value.(map[string]any)
	return object
}

// TestASchemaMayGainOnlyTheRecipientsOfAMovedWrite holds what TestTheJoinedDocumentHoldsEachOperationOnce lets
// a schema of the rows differ in.
func TestASchemaMayGainOnlyTheRecipientsOfAMovedWrite(t *testing.T) {
	t.Parallel()
	const (
		read       = `"/paints/{name}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Paint"}}}}}}}`
		write      = `"/paints":{"put":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Paint"}}}}}}}`
		refusal    = `"/paints":{"put":{"responses":{"409":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Paint"}}}}}}}`
		shade      = `"shade":{"type":"string"}`
		recipients = `"write_recipients":{"$ref":"#/components/schemas/WriteRecipients"}`
	)
	document := func(paths, properties string) statedDocument {
		return readDocument(t, []byte(`{"paths":{`+paths+`},"components":{"schemas":{"Paint":{"type":"object","properties":{`+properties+`}}}}}`))
	}
	for _, row := range []struct {
		name                     string
		rows, joined             string
		rowsMembers, joinMembers string
		same                     bool
	}{
		{"the recipients, and a write that no row states", "", write, shade, shade + "," + recipients, true},
		{"nothing", "", write, shade, shade, true},
		{"another member beside the recipients", "", write, shade, shade + "," + recipients + `,"coats":{"type":"integer"}`, false},
		{"another member alone", "", write, shade, shade + `,"coats":{"type":"integer"}`, false},
		{"the recipients, and no write", "", "", shade, shade + "," + recipients, false},
		{"the recipients, and a read alone", "", read, shade, shade + "," + recipients, false},
		{"the recipients, and a write of the rows", write, write, shade, shade + "," + recipients, false},
		{"the recipients, and a write that answers the schema as a refusal alone", "", refusal, shade, shade + "," + recipients, false},
		{"recipients of another form", "", write, shade, shade + `,"write_recipients":{"type":"object"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows, joined := document(row.rows, row.rowsMembers), document(row.joined, row.joinMembers)
			now := withoutRecipientsOfAMovedWrite(t, rows, joined, "Paint")
			if same := sameJSON(t, rows.Components.Schemas["Paint"], now); same != row.same {
				t.Errorf("the schema is the rows' own: %t, want %t: %s", same, row.same, now)
			}
			if differences := routing.ClientShapeDiff(rows.Components.Schemas["Paint"], now); (len(differences) == 0) != row.same {
				t.Errorf("the schema has the differences %v, want none: %t", differences, row.same)
			}
		})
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
