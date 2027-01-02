// Package schema holds the two files of the document schema as bytes.
package schema

import _ "embed"

// Blocks is blocks.json, the block schema manifest this build declares.
//
//go:embed blocks.json
var Blocks []byte

// BlockNodeTypes is block-node-types.json, the names of the Proof schema's block nodes.
//
//go:embed block-node-types.json
var BlockNodeTypes []byte
