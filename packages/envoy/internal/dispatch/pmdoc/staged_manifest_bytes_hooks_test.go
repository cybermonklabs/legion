//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"testing"
)

//nolint:paralleltest // it installs the process-wide manifest.
func TestUseStagedBlockForTestPreservesManifestJSONAndNormalizesAttributes(t *testing.T) {
	const served = `{"version":3,"nodes":[{"name":"doc"},{"name":"paragraph"},{"name":"text"}],"marks":[{"name":"strong"}],"types":[{"name":"pin","content":"block+","render":"host","attributes":{"ztitle":{"kind":"string","default":""},"aflag":{"kind":"bool","default":false},"mcount":{"kind":"minutes","default":90},"nil_default":{"kind":"string"},"list":{"kind":"string[]","default":[]},"hidden":{"kind":"string","server":true,"markdown":false},"choice":{"kind":"enum","choices":["later","first"],"default":"first","choice_versions":{"later":{"since":2,"creatable_since":3}}}}}]}`
	const normalized = `{"version":4,"nodes":[{"name":"doc","since":1,"creatable_since":1},{"name":"paragraph","since":1,"creatable_since":1},{"name":"text","since":1,"creatable_since":1}],"marks":[{"name":"strong","since":1,"creatable_since":1}],"types":[{"name":"pin","content":"block+","render":"host","attributes":{"aflag":{"kind":"bool","default":false,"since":1,"creatable_since":1},"choice":{"kind":"enum","choices":["later","first"],"default":"first","choice_versions":{"first":{"since":1,"creatable_since":1},"later":{"since":2,"creatable_since":3}},"since":1,"creatable_since":1},"hidden":{"kind":"string","server":true,"markdown":false,"since":1,"creatable_since":1},"list":{"kind":"string[]","default":[],"since":1,"creatable_since":1},"mcount":{"kind":"minutes","default":90,"since":1,"creatable_since":1},"nil_default":{"kind":"string","since":1,"creatable_since":1},"ztitle":{"kind":"string","default":"","since":1,"creatable_since":1}},"since":1,"creatable_since":1},`
	var schema BlockSchema
	if err := json.Unmarshal([]byte(served), &schema); err != nil {
		t.Fatal(err)
	}
	restoreSchema, err := SetBlockSchemaForTest(schema)
	if err != nil {
		t.Fatalf("install the manifest: %v", err)
	}
	t.Cleanup(restoreSchema)
	if got := string(SchemaJSON()); got != served {
		t.Fatalf("installed SchemaJSON() = %s, want %s", got, served)
	}
	for _, test := range []struct {
		name      string
		creatable bool
		want      string
	}{
		{"creatable", true, normalized + `{"name":"future","content":"block+","render":"host","attributes":{},"since":4,"creatable_since":4}]}`},
		{"read_only", false, normalized + `{"name":"future","content":"block+","render":"host","attributes":{},"since":4,"creatable_since":5}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			restore, err := UseStagedBlockForTest("future", test.creatable)
			if err != nil {
				t.Fatalf("stage the block: %v", err)
			}
			t.Cleanup(restore)
			if got := string(SchemaJSON()); got != served {
				t.Errorf("staged SchemaJSON() = %s, want unchanged %s", got, served)
			}
			got, err := json.Marshal(servedManifest().schema)
			if err != nil {
				t.Fatalf("encode the normalized manifest: %v", err)
			}
			if string(got) != test.want {
				t.Errorf("normalized staged manifest = %s, want %s", got, test.want)
			}
			const wantAttributes = `aflag="false" choice="first" list="null" mcount="90" ztitle=""`
			gotAttributes, _, err := renderTypedAttributes(&Node{Type: "pin", Attrs: Attrs{BlockID: Some("pin-1")}}, servedManifest().types["pin"])
			if err != nil {
				t.Fatalf("render the staged manifest's defaults: %v", err)
			}
			if want := "#pin-1 " + wantAttributes; gotAttributes != want {
				t.Errorf("rendered attributes = %q, want %q", gotAttributes, want)
			}
		})
	}
}
