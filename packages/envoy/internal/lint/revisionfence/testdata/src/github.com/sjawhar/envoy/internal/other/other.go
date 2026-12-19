// Package other is neither the Dispatch tree nor a command.
package other

// Revision is a statement the rule does not read.
var Revision = `update document_block_versions set version = 3 where artifact_id = $1` // allowed: a package outside internal/dispatch and cmd
