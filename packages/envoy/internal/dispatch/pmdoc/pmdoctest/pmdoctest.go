package pmdoctest

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	MarkdownAnswersSchemaVersion   = 11
	MarkdownAnswersSchemaCreatable = 8
)

// BeforeLinkedImagesSchemaVersion and BeforeLinkedImagesSchemaCreatable are the schema numbers of
// the release before the image's link and link title, built from pmdoc/schema/blocks.json version
// 25: what each of its processes registers, and what each of its pages presents on a document
// socket, as schema_version and schema_creatable, with the version alone as its token
// (packages/proof-editor/src/transport.ts). Such an editor knows no image link and drops it from
// its copy of a document, and the numbers are what a process of a later build tells it apart by
// (docs' schemaFleet). They are a past build's, so they do not move when this build's version does.
const (
	BeforeLinkedImagesSchemaVersion   = 25
	BeforeLinkedImagesSchemaCreatable = 25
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

func BlockPointerSchema(claimAttributes pmdoc.BlockAttributes) pmdoc.BlockSchema {
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		panic("pmdoctest: decode the block schema: " + err.Error())
	}
	if claimAttributes == nil {
		claimAttributes = pmdoc.BlockAttributes{{
			Name:                 "serves",
			BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList, Targets: []string{"requirement"}},
		}}
	}
	schema.Types = slices.DeleteFunc(schema.Types, func(typ pmdoc.BlockTypeSchema) bool {
		return typ.Name == "claim"
	})
	schema.Types = append(schema.Types,
		pmdoc.BlockTypeSchema{Name: "claim", Content: pmdoc.BlockContentParagraphs, Render: "host", Attributes: claimAttributes},
	)
	return schema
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
