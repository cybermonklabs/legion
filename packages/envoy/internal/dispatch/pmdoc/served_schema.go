package pmdoc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

var manifestSerials atomic.Uint64
