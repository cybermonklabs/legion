// Package kepttriggers supplies the contract-step schema for tests and comparisons.
package kepttriggers

import _ "embed"

// DropSQL drops the triggers and structures kept only for the previous release.
// It is not a boot migration.
//
//go:embed drop.sql
var DropSQL string
