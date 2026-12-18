//go:build memory

package main

import "testing"

// allowed: a function of a non-test file of the tag, which go test does not run
func TestShapedMemoryHelper(t *testing.T) {
	_ = t.Name()
}
