package pmdoctest

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

const (
	MarkdownAnswersSchemaVersion   = 11
	MarkdownAnswersSchemaCreatable = 8
)

// CalloutKindCreatableSince is the served block schema with the callout's kind attribute creatable
// from block schema version since.
func CalloutKindCreatableSince(t testing.TB, since int) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if attribute := &schema.Types[index].Attributes[attr]; attribute.Name == "kind" {
				attribute.CreatableSince = since
				return schema
			}
		}
	}
	t.Fatal("the served schema declares no callout kind attribute")
	return schema
}

// CalloutKindDefault is CalloutKindCreatableSince(t, since) with kind as the kind of a callout that names none.
func CalloutKindDefault(t testing.TB, since int, kind string) pmdoc.BlockSchema {
	t.Helper()
	schema := CalloutKindCreatableSince(t, since)
	for _, typ := range schema.Types {
		for index := range typ.Attributes {
			if attribute := &typ.Attributes[index]; typ.Name == "callout" && attribute.Name == "kind" {
				attribute.Default = kind
			}
		}
	}
	return schema
}

// CalloutContentSchema is the served block schema with the callout's content rule set to content.
func CalloutContentSchema(t testing.TB, content pmdoc.BlockContentRule) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = content
			return schema
		}
	}
	t.Fatal("the served schema declares no callout type")
	return schema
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

// EncodeTokenJSON validates n, which need not be a whole document, and answers its token JSON as
// pmdoc.ValidDocument.TokenJSON does for a document.
func EncodeTokenJSON(n *pmdoc.Node, blocks *[]pmdoc.TokenSpan) ([]byte, error) {
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return pmdoc.ValidDocument{}.BlockTokenJSON(n, blocks)
}

// NearestFirst lists every match of quote by its distance from near, the earlier of two as near first.
func NearestFirst(finder *pmdoc.QuoteFinder, quote string, near int) ([]pmdoc.Range, error) {
	matches, err := finder.Matches(quote)
	slices.SortFunc(matches, func(left, right pmdoc.Range) int {
		return cmp.Or(max(left.From-near, near-left.From)-max(right.From-near, near-right.From), left.From-right.From)
	})
	return matches, err
}
