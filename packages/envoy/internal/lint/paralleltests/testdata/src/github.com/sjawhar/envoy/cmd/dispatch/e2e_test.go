//go:build e2e

package main

import "testing"

// allowed: a test of another tag, which the rule does not judge in a package of Tagged
func TestForgetsBothOfAnotherTag(t *testing.T) {
	_ = t.Name()
}
