package main_test

import "testing"

// allowed: a built test of the external test package that calls t.Parallel() first
func TestKeepsOutside(t *testing.T) {
	t.Parallel()
}
