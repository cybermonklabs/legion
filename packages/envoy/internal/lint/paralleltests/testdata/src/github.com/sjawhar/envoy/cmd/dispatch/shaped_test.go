//go:build memory || e2e

package main

import "testing"

// A test file whose constraint names the tag in a disjunction, reported at its constraint; the rule
// reads none of its tests.
func TestForgetsBothInADisjunction(t *testing.T) {
	_ = t.Name()
}
