// Package helper is a package no main package imports, which a test imports: its violation is
// reported in the pass of the test that holds it.
package helper

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

// Settle takes a pending row, then the copy lock.
func Settle() {
	_ = docs.MarkPending()
	_ = docs.TakeCopyLock()
}
