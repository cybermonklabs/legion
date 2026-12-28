package pmdoc

import "sync/atomic"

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

var manifestSerials atomic.Uint64
