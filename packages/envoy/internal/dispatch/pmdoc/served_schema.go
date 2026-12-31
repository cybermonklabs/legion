package pmdoc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"sync/atomic"
)

func contentDigest(source []byte) string {
	sum := sha256.Sum256(source)
	return hex.EncodeToString(sum[:])
}

// Schema is one block schema manifest this process installed. An installed manifest never
// changes, so what is made under one (a rendering, a parse, a cached answer) can name it, and two
// Schemas are equal exactly when they name the same installed manifest. Install keeps the served
// manifest when the store's schema encodes to the same content, and serves a new manifest, with
// a higher serial, for any other content, the content of a schema served before included; no
// production path serves an older manifest again (the test hooks' restore alone does). So a
// Schema taken at an operation's start equals ServedSchema at its end exactly when no install
// landed between the two. The zero Schema names none, so nothing made under a manifest equals it.
type Schema struct{ manifest *compiledManifest }

// ServedSchema is the schema this process serves now.
func ServedSchema() Schema { return Schema{manifest: active.Load()} }

// Serial numbers the manifest s names among those this process compiled, for a key that must be
// a string; the zero Schema's is 0.
func (s Schema) Serial() uint64 {
	if s.manifest == nil {
		return 0
	}
	return s.manifest.serial
}

// Digest names the content of the manifest s names, so two processes serving one schema give it
// one Digest, where their Serials can differ; the zero Schema's is "".
func (s Schema) Digest() string {
	if s.manifest == nil {
		return ""
	}
	return s.manifest.digest
}

// Version is the declared version of this captured schema, or zero for the zero Schema.
func (s Schema) Version() int {
	if s.manifest == nil {
		return 0
	}
	return s.manifest.schema.Version
}

// StorageIdentity is empty only for the deployment baseline, whose stored values predate
// schema-qualified keys. Every later effective schema uses its content digest.
func (s Schema) StorageIdentity() string {
	if s.manifest != nil && s.manifest.baseline == s.manifest.digest {
		return ""
	}
	return s.Digest()
}

// MatchesStoredDigest compares a version's spelling provenance, treating an empty legacy stamp
// as the immutable deployment baseline rather than the currently served schema.
func (s Schema) MatchesStoredDigest(digest string) bool {
	if s.manifest == nil {
		return false
	}
	if digest == "" {
		digest = s.manifest.baseline
	}
	return digest != "" && digest == s.manifest.digest
}

// DisplaySumDomain separates schema-qualified display keys from ordinary text sums.
const DisplaySumDomain = "dispatch.display-tree.schema.v1:"

// DisplaySum qualifies a text sum with this schema's stable storage identity. The deployment
// baseline keeps its original sum so trees stored before deployment remain readable.
func (s Schema) DisplaySum(sum [32]byte) [32]byte {
	identity := s.StorageIdentity()
	if identity == "" {
		return sum
	}
	var input [len(DisplaySumDomain) + 64 + 32]byte
	at := copy(input[:], DisplaySumDomain)
	at += copy(input[at:], identity)
	copy(input[at:], sum[:])
	return sha256.Sum256(input[:])
}

// UnderOneSchema runs work under the schema served when it starts, and answers what work made
// with that schema once the schema is still served when work returns, so nothing work read was
// read under two schemas. Work that an install overtakes runs again under the installed schema,
// as often as an install overtakes it: each further run needs another install, so the runs end.
// Work must therefore keep nothing of an overtaken run. Once ctx has ended, an overtaken run
// answers ctx's error in place of another run.
func UnderOneSchema[T any](ctx context.Context, work func(Schema) (T, error)) (T, Schema, error) {
	for {
		schema := ServedSchema()
		made, err := work(schema)
		afterSchemaRun()
		if ServedSchema() == schema {
			return made, schema, err
		}
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, Schema{}, err
		}
	}
}

func readUnderOneSchema[T any](read func(Schema) T) (T, Schema) {
	made, schema, _ := UnderOneSchema(context.Background(), func(schema Schema) (T, error) { return read(schema), nil })
	return made, schema
}

var manifestSerials atomic.Uint64

// AsServed is value, the store's block schema, as this build serves it once Install has made it the
// installed manifest: read at this build's version where value's is higher, with this build's own
// nodes and marks, and with each typed block, attribute, enum choice and issue-tree reference
// created from the later of value's version and the embedded manifest's, but for the plan fields that
// CreateHeldPlanFields opens, which are created from value's. It changes nothing of value.
func AsServed(value BlockSchema) BlockSchema {
	if built := embedded.schema.Version; value.Version > built {
		value = asOfVersion(value, built)
	}
	value.Nodes, value.Marks = embeddedElements(value.Version)
	value.Types = slices.Clone(value.Types)
	for index := range value.Types {
		typ := &value.Types[index]
		own, declared := embedded.types[typ.Name]
		if !declared {
			continue
		}
		typ.CreatableSince = laterCreation(typ.CreatableSince, own.CreatableSince)
		typ.Attributes = slices.Clone(typ.Attributes)
		for index := range typ.Attributes {
			attribute := &typ.Attributes[index]
			if ownAttribute, declared := own.Attributes.Lookup(attribute.Name); declared && !createsHeldPlanField(typ.Name, attribute.Name) {
				holdBackAttribute(&attribute.BlockAttributeSchema, ownAttribute)
			}
		}
	}
	return value
}

func holdBackAttribute(attr *BlockAttributeSchema, own BlockAttributeSchema) {
	attr.CreatableSince = laterCreation(attr.CreatableSince, own.CreatableSince)
	if attr.IssueTreeCreatableSince > 0 {
		attr.IssueTreeCreatableSince = max(attr.IssueTreeCreatableSince, own.IssueTreeCreatableSince)
	}
	versions := maps.Clone(attr.ChoiceVersions)
	for _, choice := range attr.Choices {
		held := versions[choice]
		created := laterCreation(held.CreatableSince, own.ChoiceVersions[choice].CreatableSince)
		if created == held.CreatableSince {
			continue
		}
		if versions == nil {
			versions = make(map[string]BlockElementVersions, 1)
		}
		held.CreatableSince = created
		versions[choice] = held
	}
	attr.ChoiceVersions = versions
}

func laterCreation(stored, own int) int {
	if own > max(stored, 1) {
		return own
	}
	return stored
}
