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
