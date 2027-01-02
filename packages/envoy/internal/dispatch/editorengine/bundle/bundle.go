//go:build editorengine

package bundle

import _ "embed"

// Code is packages/proof-editor's src/engine-bundle.ts, built by its scripts/build-engine-bundle.ts.
//
//go:embed engine.js
var Code string

// Start holds requests over the fixed text, each with the answer that Code gives under Bun, as
// packages/proof-editor's scripts/engine-answers.ts writes them.
//
//go:embed start.json
var Start []byte
