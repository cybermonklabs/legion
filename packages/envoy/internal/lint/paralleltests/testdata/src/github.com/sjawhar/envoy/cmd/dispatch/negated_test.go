//go:build !memory

package main

import "testing"

// A test file whose constraint names the tag in a negation, reported at its constraint; the rule
// reads none of its tests.
func TestForgetsBothInANegation(t *testing.T) {
	_ = t.Name()
}
