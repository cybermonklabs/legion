package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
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

// KeptDefaultsSince reports whether each install since the one that served s kept every attribute
// default that the schema before it wrote. A read tree holds the defaults of the schema it was read
// under as values of its own, and the renderer adds the served schema's to a block that holds none:
// so where this is false, a tree read under s, or under a schema served since, can hold a default
// that the served schema no longer writes, and render otherwise than a tree read now. It follows each
// install and does not compare s with the served schema alone: a default that one install added and
// the next moved is in neither, and a tree read between them holds it.
func KeptDefaultsSince(s Schema) bool { return active.Load().defaultsMoved <= s.Serial() }

// ErrSchemaChangedTwice answers work that two block schema installs overtook: one during its run
// and one during its second run.
var ErrSchemaChangedTwice = errors.New("the block schema changed twice during the work")

// UnderOneSchema runs work under the schema served when it starts, and answers what work made
// with that schema once the schema is still served when work returns, so nothing work read was
// read under two schemas. Where an install landed during work, it runs work once more; a second
// install during that run answers ErrSchemaChangedTwice.
func UnderOneSchema[T any](work func(Schema) (T, error)) (T, Schema, error) {
	for range 2 {
		schema := ServedSchema()
		made, err := work(schema)
		if ServedSchema() == schema {
			return made, schema, err
		}
	}
	var zero T
	return zero, Schema{}, ErrSchemaChangedTwice
}

var manifestSerials atomic.Uint64
