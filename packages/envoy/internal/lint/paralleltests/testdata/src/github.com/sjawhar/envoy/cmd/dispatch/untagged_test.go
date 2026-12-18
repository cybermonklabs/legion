package main

import "testing"

// allowed: a test of a file with no constraint, which the rule does not judge in a package of Tagged
func TestForgetsBothUntagged(t *testing.T) {
	_ = t.Name()
}
