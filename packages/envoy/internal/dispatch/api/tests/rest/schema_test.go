//go:build testhooks

package rest_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// The schema route answers the block schema this process installed, member for member, and the lens
// kinds route the lens catalogue, read from the store.
func TestTheSchemaRoutesServeTheInstalledSchemaAndTheLensCatalogue(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	body := testserver.ReadBlockSchemaRoute(t, handler)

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
	const linkedImages = 26
	imageAt := slices.IndexFunc(served.Nodes, func(node pmdoc.BlockSchemaNode) bool { return node.Name == "image" })
	if imageAt < 0 {
		t.Fatal("the served schema declares no image node")
	}
	if image := served.Nodes[imageAt]; image.Since > 1 || image.CreatableSince > 1 ||
		image.AttributeVersions["link"] != (pmdoc.BlockElementVersions{Since: linkedImages, CreatableSince: linkedImages}) ||
		image.AttributeVersions["linkTitle"] != (pmdoc.BlockElementVersions{Since: linkedImages, CreatableSince: linkedImages}) || len(image.AttributeVersions) != 2 {
		t.Fatalf("image node = %+v, want it read from version 1 with link and linkTitle read and created from version %d", image, linkedImages)
	}
	wantNames := []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "reading", "plan_role", "component", "conclusion"}
	if served.Version != 26 || !slices.Equal(names, wantNames) {
		t.Fatalf("schema = version %d, types %v; want version 26 and types %v", served.Version, names, wantNames)
	}
	for _, row := range []struct {
		block, name string
		kind        pmdoc.BlockAttributeKind
		choices     []string
		reads       int
		creates     int
	}{
		{"requirement", "kind", pmdoc.BlockAttributeEnum, []string{"behavior", "structure", "property"}, 23, 27},
		{"check", "statement", pmdoc.BlockAttributeString, nil, 23, 27},
		{"conclusion", "difference", pmdoc.BlockAttributeEnum, []string{"files_differ", "code_breaks", "check_wrong", "statement_wrong"}, 23, 27},
		{"plan_task", "fixes_defect", pmdoc.BlockAttributeString, nil, 24, 27},
		{"plan_task", "role", pmdoc.BlockAttributeString, nil, 25, 27},
	} {
		typ := served.Types[slices.Index(names, row.block)]
		attr, declared := typ.Attributes.Lookup(row.name)
		if !declared || attr.Kind != row.kind || !slices.Equal(attr.Choices, row.choices) || attr.Since != row.reads || attr.CreatableSince != row.creates {
			t.Errorf("%s.%s = %+v, want %s %v, readable from %d and creatable from %d", row.block, row.name, attr, row.kind, row.choices, row.reads, row.creates)
		}
	}
	kinds := testserver.ReadLensKindsRoute(t, handler)
	if len(kinds) < 10 {
		t.Fatalf("the route answers %d lens kinds, want the catalogue's", len(kinds))
	}
	for _, kind := range kinds {
		if kind.Ref != "dispatch://lens_kind/"+kind.ID || kind.Words == "" || len(kind.Sources) != 1 {
			t.Errorf("lens kind %+v, want its address, its words and one source", kind)
			continue
		}
		if source := kind.Sources[0]; source.Ref != "dispatch://constraint/"+source.ID || source.Standard == "" || source.Reference == "" {
			t.Errorf("lens kind %s's source %+v, want its address, a standard and a reference", kind.ID, source)
		}
	}
}
