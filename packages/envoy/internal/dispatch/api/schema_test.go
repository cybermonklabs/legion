package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func readBlockSchemaRoute(t *testing.T, handler http.Handler) (blockSchemaRead, []byte) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/schema/blocks", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/schema/blocks status = %d, body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("schema content type = %q, want application/json", got)
	}
	var read blockSchemaRead
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the schema route's answer: %v", err)
	}
	return read, response.Body.Bytes()
}

// The schema route answers the block schema this process installed, member for member, so a
// reader of the block schema alone reads what it always read; and beside it the store's types
// that declare no block type, with their attributes in order, and the lens catalogue, read from
// the store.
func TestBlockSchemaRouteServesTheInstalledSchemaBesideTheStoresTypes(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	read, body := readBlockSchemaRoute(t, handler)

	var served, installed pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the schema route's answer as a block schema: %v", err)
	}
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed schema: %v", err)
	}
	servedText, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the served schema: %v", err)
	}
	installedText, err := json.Marshal(installed)
	if err != nil {
		t.Fatalf("encode the installed schema: %v", err)
	}
	if string(servedText) != string(installedText) {
		t.Fatalf("the route's block schema differs from the installed one\nserved:    %s\ninstalled: %s", servedText, installedText)
	}
	names := make([]string, len(served.Types))
	for index, typ := range served.Types {
		names[index] = typ.Name
	}
	if served.Version != pmdoc.BuiltSchemaVersion() {
		t.Fatalf("schema = version %d, want %d, this build's", served.Version, pmdoc.BuiltSchemaVersion())
	}
	wantNames := []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "reading", "plan_role", "component", "conclusion"}
	if served.Version != 23 || !slices.Equal(names, wantNames) {
		t.Fatalf("schema = version %d, types %v; want version 23 and types %v", served.Version, names, wantNames)
	}
	for _, row := range []struct {
		block, name string
		kind        pmdoc.BlockAttributeKind
		choices     []string
	}{
		{"requirement", "kind", pmdoc.BlockAttributeEnum, []string{"behavior", "structure", "property"}},
		{"check", "statement", pmdoc.BlockAttributeString, nil},
		{"conclusion", "difference", pmdoc.BlockAttributeEnum, []string{"files_differ", "code_breaks", "check_wrong", "statement_wrong"}},
	} {
		typ := served.Types[slices.Index(names, row.block)]
		attr, declared := typ.Attributes.Lookup(row.name)
		if !declared || attr.Kind != row.kind || !slices.Equal(attr.Choices, row.choices) || attr.Since != 23 || attr.CreatableSince != 24 {
			t.Errorf("%s.%s = %+v; want %s %v, readable from 23 and creatable from 24", row.block, row.name, attr, row.kind, row.choices)
		}
	}
	requireStagedContentShapes(t, "GET /api/v1/schema/blocks", body)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/block-schema", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/block-schema status = %d, body=%s", response.Code, response.Body.String())
	}
	requireStagedContentShapes(t, "GET /api/v2/block-schema", response.Body.Bytes())
	types := map[string][]storeAttributeRead{}
	for _, typ := range read.StoreTypes {
		types[typ.Name] = typ.Attributes
		if slices.Contains(names, typ.Name) {
			t.Errorf("store_types lists %s, which is a block type of the schema", typ.Name)
		}
	}
	want := []storeAttributeRead{{Name: "verdict", Kind: "string"}, {Name: "artifact_id", Kind: "string"}}
	if held, listed := types[graphstore.KindLens]; !listed || !slices.Equal(held, want) {
		t.Errorf("store_types lists %s with %v (listed %t), want %v", graphstore.KindLens, held, listed, want)
	}
	if len(read.LensKinds) < 10 {
		t.Fatalf("the route answers %d lens kinds, want the catalogue's", len(read.LensKinds))
	}
	for _, kind := range read.LensKinds {
		if kind.Ref != "dispatch://lens_kind/"+kind.ID || kind.Words == "" || len(kind.Sources) != 1 {
			t.Errorf("lens kind %+v, want its address, its words and one source", kind)
			continue
		}
		if source := kind.Sources[0]; source.Ref != "dispatch://constraint/"+source.ID || source.Standard == "" || source.Reference == "" {
			t.Errorf("lens kind %s's source %+v, want its address, a standard and a reference", kind.ID, source)
		}
	}
}

// stagedContentShape is the content_versions entry each widened type carries, compacted: block+,
// read and created from this build's version.
func stagedContentShape() string {
	return fmt.Sprintf(`{"block+":{"since":%[1]d,"creatable_since":%[1]d}}`, pmdoc.BuiltSchemaVersion())
}

// requireStagedContentShapes holds body, the bytes route answered, to giving requirement, plan_task,
// check and reading their own content rule, paragraph+, and the content_versions entry
// stagedContentShape, its bytes compacted, so a creatable_since left out differs from a null one,
// and no other type a content_versions member. The routes serve the installed manifest's own bytes,
// with whatever spacing it holds.
func requireStagedContentShapes(t *testing.T, route string, body []byte) {
	t.Helper()
	var schema struct {
		Types []map[string]json.RawMessage `json:"types"`
	}
	if err := json.Unmarshal(body, &schema); err != nil {
		t.Fatalf("decode %s's answer: %v", route, err)
	}
	widened := []string{"requirement", "plan_task", "check", "reading"}
	var held []string
	for _, typ := range schema.Types {
		var name string
		if err := json.Unmarshal(typ["name"], &name); err != nil {
			t.Fatalf("read a type's name in %s's answer: %v", route, err)
		}
		entry, carries := typ["content_versions"]
		var compact bytes.Buffer
		if carries {
			if err := json.Compact(&compact, entry); err != nil {
				t.Fatalf("compact %s's content_versions in %s's answer: %v", name, route, err)
			}
		}
		switch {
		case !slices.Contains(widened, name):
			if carries {
				t.Errorf("%s gives %s the content_versions %s, which only %v carry", route, name, entry, widened)
			}
		case compact.String() != stagedContentShape() || string(typ["content"]) != `"paragraph+"`:
			t.Errorf("%s gives %s the content %s and the content_versions %s, want \"paragraph+\" and %s", route, name, typ["content"], compact.String(), stagedContentShape())
		default:
			held = append(held, name)
		}
	}
	if !slices.Equal(held, widened) {
		t.Errorf("%s gives the staged content_versions entry to %v, want %v", route, held, widened)
	}
}
