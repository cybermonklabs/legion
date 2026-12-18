// A test file of the tag whose name does not say so, with a comment before its constraint.
//go:build memory

package main

import "testing"

// A test of the tag that breaks the rule.
func TestBreaksInAFileOfTheTagNamedOtherwise(t *testing.T) {
	_ = t.Name()
}
