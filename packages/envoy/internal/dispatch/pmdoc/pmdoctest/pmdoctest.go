// Package pmdoctest swaps the block schema for Dispatch tests in more than one package, and holds
// the schema numbers of the release before that they register. It is an ordinary package rather
// than a _test.go file because api and docs cannot import one another's test helpers, and keeping
// it out of pmdoc keeps package testing out of the server binary.
package pmdoctest

import (
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ReleaseBeforeSchemaVersion and ReleaseBeforeSchemaCreatable are the schema numbers a process of
// the release before the one that took an ask's answer out of the markdown registers
// (processes.Register): the version its pmdoc/schema/blocks.json reads, one below the `decision`
// type's since, and the highest version it creates. A test registers a process with them so that
// the fleet guard (docs' anotherBuildServes) is driven at its real boundary: the guard counts a
// process below the `decision` type's since (docs' answersLeftTheMarkdown) as another build, and
// that since does not move when this build's version does.
const (
	ReleaseBeforeSchemaVersion   = 11
	ReleaseBeforeSchemaCreatable = 8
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
