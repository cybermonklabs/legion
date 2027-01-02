//go:build testhooks

package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const (
	publicLabels   = "/api/v2/projects/ACME/scratch-labels"
	internalLabels = "/api/internal/scratch/labels/ACME"
)

// TestAnOperationKeepsItsRulesAtItsInternalAddress sends the scratch module's write with an internal
// address to that address, whose method and words are its own, as an operation and as a row: the two
// answer alike, through the layers that the write's public address has. A write sent under one key at
// its public address and again at its internal one gets its first answer.
func TestAnOperationKeepsItsRulesAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	const newPaint = `{"name":"red","finish":{"gloss":true}}`
	const created = `{"name":"red","shade":"","finish":{"gloss":true},"version":2,"by":"alice","write_recipients":{`
	label := func(path, body string, headers ...string) scratchRequest {
		return scratchRequest{method: http.MethodPut, path: path, person: "alice", body: body, headers: headers}
	}
	forms.answers(t, "a write", label(internalLabels, newPaint), http.StatusCreated, created)
	forms.answers(t, "an unknown query key", label(internalLabels+"?colour=red", newPaint), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`)
	forms.answers(t, "a body that its handler refuses", label(internalLabels, `{"name":""}`), http.StatusBadRequest, `{"code":"INVALID_BODY",`)
	forms.answers(t, "no caller", scratchRequest{method: http.MethodPut, path: internalLabels, body: newPaint}, http.StatusUnauthorized, `{"code":"NO_IDENTITY",`)
	forms.answers(t, "another project's credential",
		scratchRequest{method: http.MethodPut, path: "/api/internal/scratch/labels/HIDDEN", token: ofACME, body: newPaint}, http.StatusForbidden, `{"code":"PROJECT_SCOPE",`)

	key := []string{"Idempotency-Key", "a-key-of-two-addresses"}
	first := forms.answers(t, "a keyed write at the public address",
		scratchRequest{method: http.MethodPost, path: publicLabels, person: "alice", body: newPaint, headers: key}, http.StatusCreated, created)
	again := forms.answers(t, "the same write at the internal address", label(internalLabels, newPaint, key...), http.StatusCreated, created)
	if again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "?1" {
		t.Errorf("under one key the two addresses answered %q and then %v %q, want the first answer replayed", first.Body, again.Header(), again.Body)
	}
}

// TestTheServedInternalDocumentNamesAnOperationsPrograms reads GET /api/internal/openapi: it states
// the operation at its internal address alone, with the programs that it is for and with each code it
// can answer in the document's own list, and the document of /api/v2 states the public address alone.
func TestTheServedInternalDocumentNamesAnOperationsPrograms(t *testing.T) {
	t.Parallel()
	server := apptest.New(t, apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations))
	const public, internal = "/api/v2/projects/{key}/scratch-labels", "/api/internal/scratch/labels/{key}"
	type document struct {
		Paths map[string]map[string]struct {
			Programs     []string       `json:"x-programs"`
			RefusalCodes map[string]any `json:"x-refusal-codes"`
		} `json:"paths"`
		Components struct {
			RefusalCodes map[string]any `json:"x-refusal-codes"`
		} `json:"components"`
	}
	read := func(path string) document {
		answer := httptest.NewRecorder()
		server.Mux.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		var stated document
		if err := json.NewDecoder(strings.NewReader(answer.Body.String())).Decode(&stated); err != nil || answer.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %v", path, answer.Code, err)
		}
		return stated
	}
	own, others := read("/api/internal/openapi"), read("/api/v2/openapi")
	label, held := own.Paths[internal]["put"]
	if want := []string{"the Legion daemon", "the worker of the launch"}; !held || !slices.Equal(label.Programs, want) {
		t.Errorf("the document states PUT %s: %t, for the programs %q, want %q", internal, held, label.Programs, want)
	}
	if len(label.RefusalCodes) == 0 {
		t.Errorf("the document states no refusal code of PUT %s", internal)
	}
	for code, status := range label.RefusalCodes {
		if own.Components.RefusalCodes[code] != status {
			t.Errorf("the document lists the code %s with the status %v, want %v as its operation states it", code, own.Components.RefusalCodes[code], status)
		}
	}
	if stated, held := others.Paths[public]["post"]; !held || stated.Programs != nil || others.Paths[internal] != nil || own.Paths[public] != nil {
		t.Errorf("GET /api/v2/openapi states POST %s: %t, for the programs %q, and %s: %t, want the public address alone, and GET /api/internal/openapi states it: %t, want not",
			public, held, stated.Programs, internal, others.Paths[internal] != nil, own.Paths[public] != nil)
	}
}
