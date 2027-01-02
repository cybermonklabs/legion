//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const stockPath = "/scratch/stock/{name}"

func stockModule() (app.Module, *routing.Set, routing.Operation[scratchops.ReadPaintInput, scratchops.PaintOutput]) {
	set := routing.NewSet("stock", routing.Policy{})
	read := scratchops.ReadPaint
	read.Huma.Path, read.Policy.Versions = stockPath, routing.OnlyInternal
	read.Policy.Internal = routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon, routing.MergeBotCheck}}
	read = routing.Declare(set, read)
	binding := routing.Bind(read, func(_ context.Context, in *scratchops.ReadPaintInput) (*scratchops.PaintOutput, error) {
		return &scratchops.PaintOutput{Body: scratchops.Paint{Name: in.Name, Version: in.Version()}}, nil
	}, routing.Hooks{})
	return app.Module{Name: "stock", Build: func(core.Deps) app.Built {
		return app.Built{Operations: []routing.Binding{binding}}
	}}, set, read
}

// TestAnOperationForDispatchsOwnProgramsStandsUnderTheInternalRootAlone serves one operation that
// states OnlyInternal: it answers under /api/internal behind the layers of version 2, the client's
// Call finds it there, neither version of the API has it, and of the documents that the server serves
// and that `envoy-dispatch openapi` writes, the one of /api/internal alone states it, with the
// programs it is for and its refusal codes among those the document lists.
func TestAnOperationForDispatchsOwnProgramsStandsUnderTheInternalRootAlone(t *testing.T) {
	t.Parallel()
	const address = "/api/internal" + stockPath
	module, set, read := stockModule()
	server := apptest.New(t, apptest.WithModule(module), apptest.WithSet(set))
	var composed []string
	for _, route := range server.Composed {
		if route.Module == module.Name {
			composed = append(composed, route.Key())
		}
	}
	if want := []string{"GET " + address}; !slices.Equal(composed, want) {
		t.Errorf("the server composes %q, want %q", composed, want)
	}

	get := func(target, person string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if person != "" {
			request.Header.Set(identity.UserHeader, person)
		}
		answer := httptest.NewRecorder()
		server.Mux.ServeHTTP(answer, request)
		return answer
	}
	for _, sent := range []struct {
		target, person string
		status         int
		starting       string
	}{
		{"/api/internal/scratch/stock/red", "alice", http.StatusOK, `{"name":"red","shade":"","finish":{"gloss":false},"version":2,`},
		{"/api/internal/scratch/stock/red", "", http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
		{"/api/internal/scratch/stock/red?nope=1", "alice", http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
		{"/api/v1/scratch/stock/red", "alice", http.StatusGone, `{"code":"API_V1_ENDED",`},
		{"/api/v2/scratch/stock/red", "alice", http.StatusNotFound, `{"code":"NOT_FOUND",`},
	} {
		if answer := get(sent.target, sent.person); answer.Code != sent.status || !startsAs(sent.target, sent.status, answer.Body.String(), sent.starting) {
			t.Errorf("GET %s as %q answered %d %s, want %d %s", sent.target, sent.person, answer.Code, answer.Body, sent.status, sent.starting)
		}
	}

	listening := httptest.NewServer(server.Mux)
	testcleanup.Add(t, listening.Close)
	called, err := apptest.Call(t.Context(), read, &http.Client{Transport: signedIn{"alice"}}, listening.URL, scratchops.ReadPaintInput{Name: "blue"})
	if err != nil || called.Status != http.StatusOK || called.Output.Body.Name != "blue" {
		t.Errorf("the client's call answered %d %+v (%v), want 200 and the paint blue", called.Status, called.Output, err)
	}

	composition := app.BuildSets(append(app.Modules(), module), append(humadoc.Sets(), set), everyRouteDeps)
	written, err := composition.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	documents := map[string][]byte{
		"GET /api/v2/openapi":       get("/api/v2/openapi", "").Body.Bytes(),
		"GET /api/internal/openapi": get("/api/internal/openapi", "").Body.Bytes(),
	}
	for _, file := range written {
		documents[file.Path] = file.Bytes
	}
	for name, rendered := range documents {
		stated := readDocument(t, rendered).Paths
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			if stated[prefix+stockPath] != nil {
				t.Errorf("%s states the operation at %s%s", name, prefix, stockPath)
			}
		}
		raw, held := stated[address]["get"]
		if want := name == "GET /api/internal/openapi" || name == api.OpenAPIInternalDocumentPath; held != want {
			t.Errorf("%s states GET %s: %t, want %t", name, address, held, want)
			continue
		}
		if !held {
			continue
		}
		var operation struct {
			ID       string                     `json:"operationId"`
			Programs []string                   `json:"x-programs"`
			Codes    map[string]json.RawMessage `json:"x-refusal-codes"`
		}
		if err := json.Unmarshal(raw, &operation); err != nil {
			t.Fatal(err)
		}
		if want := []string{"the Legion daemon", "merge-bot-check"}; operation.ID != "getApiInternalScratchStockByName" || !slices.Equal(operation.Programs, want) {
			t.Errorf("%s states the operation as %s for %q, want getApiInternalScratchStockByName for %q", name, operation.ID, operation.Programs, want)
		}
		var listed struct {
			Components struct {
				Codes map[string]json.RawMessage `json:"x-refusal-codes"`
			} `json:"components"`
		}
		if err := json.Unmarshal(rendered, &listed); err != nil {
			t.Fatal(err)
		}
		if len(operation.Codes) == 0 {
			t.Errorf("%s states no refusal code for the operation", name)
		}
		for code, status := range operation.Codes {
			if string(listed.Components.Codes[code]) != string(status) {
				t.Errorf("%s lists the code %s at %q, want %s as its operation states", name, code, listed.Components.Codes[code], status)
			}
		}
	}
}
