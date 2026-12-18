//go:build memorylimit

package main

import "testing"

// allowed: a test of a tag that holds the tag's name in a longer one
func TestForgetsBothOfALongerTag(t *testing.T) {
	_ = t.Name()
}
