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
