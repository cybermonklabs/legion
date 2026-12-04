//go:build odatrace

package main

import "testing"

// allowed: a function of a non-test file the build leaves out, which go test does not run
func TestShapedTraceHelper(t *testing.T) {
	_ = t.Name()
}
