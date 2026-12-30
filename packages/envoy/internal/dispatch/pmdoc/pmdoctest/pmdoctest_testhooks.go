//go:build testhooks

package pmdoctest

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BeforeLinkedImagesManifest is the manifest of the release before the image's link and link
// title. That release created the attributes of plan_task that this build only reads, so
// pmdoc.ManifestAsOfForTest alone, which keeps this build's creatable_since, is not its manifest.
func BeforeLinkedImagesManifest(t testing.TB) []byte {
	t.Helper()
	encoded, err := pmdoc.ManifestAsOfForTest(BeforeLinkedImagesSchemaVersion)
	if err != nil {
		t.Fatalf("build the manifest of the release before linked images: %v", err)
	}
	var manifest pmdoc.BlockSchema
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatalf("decode the manifest of the release before linked images: %v", err)
	}
	created := []string{"agent", "attests", "fixes_defect", "model", "role"}
	for _, typ := range manifest.Types {
		for index := range typ.Attributes {
			if typ.Name == "plan_task" && slices.Contains(created, typ.Attributes[index].Name) {
				typ.Attributes[index].CreatableSince = BeforeLinkedImagesSchemaCreatable
			}
		}
	}
	if encoded, err = json.Marshal(manifest); err != nil {
		t.Fatalf("encode the manifest of the release before linked images: %v", err)
	}
	return encoded
}

func UseBlockSchema(t testing.TB, schema pmdoc.BlockSchema) {
	t.Helper()
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	restore, err := pmdoc.SetBlockSchemaForTest(schema)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

func WaitingCopySchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.WaitingCopySchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}

func BothWaitingSchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.BothWaitingSchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}
