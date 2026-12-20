// Package pmdoctest swaps the block schema for Dispatch tests in more than one package, holds the
// schema numbers of the earlier releases that they register, and checks that a stored text holds
// no raw lone carriage return and reads as the text it stands for (RequireStoredWithoutLoneCR). It
// is an ordinary package rather than a _test.go file because api and docs cannot import one
// another's test helpers, and keeping it out of pmdoc keeps package testing out of the server
// binary.
package pmdoctest

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// MarkdownAnswersSchemaVersion and MarkdownAnswersSchemaCreatable are the schema numbers a process
// of the last release whose build still reads an ask's answer from its markdown registers
// (processes.Register): version 11, creating 8, one below the `decision` type's since (docs'
// answersLeftTheMarkdown). A test that drives the ask roll-window guard (docs'
// anotherBuildServes) with a build that counts as a second build registers these. They do not
// move with a later bump of this build's schema, since the `decision` type keeps its since.
const (
	MarkdownAnswersSchemaVersion   = 11
	MarkdownAnswersSchemaCreatable = 8
)

// BeforeLinkedImagesSchemaVersion and BeforeLinkedImagesSchemaCreatable are the schema numbers of
// the release before the image's link and link title, built from pmdoc/schema/blocks.json version
// 19: what each of its processes registers, and what each of its pages presents on a document
// socket, as schema_version and schema_creatable, with the version alone as its token
// (packages/proof-editor/src/transport.ts). Such an editor knows no image link and drops it from
// its copy of a document, and the numbers are what a process of a later build tells it apart by
// (docs' schemaFleet). They are a past build's, so they do not move when this build's version does.
const (
	BeforeLinkedImagesSchemaVersion   = 19
	BeforeLinkedImagesSchemaCreatable = 18
)

// UseBlockSchema makes schema the block schema for the rest of t, as if the server had been built
// with it (pmdoc.SetBlockSchemaForTest). It fails t when schema is not a valid schema. The schema
// in use before is restored by a t.Cleanup, so a test calls this before it builds any server or
// service: cleanups run last in first out, so the restore runs after the server's own cleanup has
// stopped its room and settlement goroutines, which read the schema (a defer would restore it
// first and race them). A test that calls it does not call t.Parallel, and the testing package
// holds it to that: t.Setenv fails a test that has called t.Parallel, or whose parent has, and
// t.Parallel fails one that has called t.Setenv. Nothing reads the variable.
func UseBlockSchema(t testing.TB, schema pmdoc.BlockSchema) {
	t.Helper()
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	restore, err := pmdoc.SetBlockSchemaForTest(schema)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

// BlockPointerSchema is the block schema in use (the shipped one, its callout and its requirement
// included, unless a test swapped it) with one test type in place of any earlier one of its name:
// a claim holding claimAttributes. Nil claimAttributes is a serves attribute pointing only at
// requirements, the shipped type of that name. No shipped type is named claim, so this schema
// shadows none of them. Called again after UseBlockSchema, it replaces the claim.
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

// WaitingCopySchema is the block schema in use with a type of the given name, a copy of the one
// type that schema makes wait on a person (ask, in the shipped one), waiting on a person in its
// place, and the copied type waiting on nobody. A code path that finds the blocks that wait on a
// person by a type name it holds, rather than through the installed manifest (pmdoc.WaitingTypes,
// pmdoc.TypeWaitsOnPerson), finds the wrong block under it.
func WaitingCopySchema(name string) pmdoc.BlockSchema {
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		panic("pmdoctest: decode the block schema: " + err.Error())
	}
	at := slices.IndexFunc(schema.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.WaitsOnPerson })
	if at < 0 || slices.ContainsFunc(schema.Types[at+1:], func(typ pmdoc.BlockTypeSchema) bool { return typ.WaitsOnPerson }) {
		panic("pmdoctest: the block schema in use does not make exactly one type wait on a person")
	}
	waiting := schema.Types[at]
	waiting.Name, waiting.WaitsOnPerson = name, true
	schema.Types[at].WaitsOnPerson = false
	schema.Types = append(schema.Types, waiting)
	return schema
}
