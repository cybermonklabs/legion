package main

import "testing"

// allowed: a built test of the command that calls t.Parallel() first
func TestKeepsParallel(t *testing.T) {
	t.Parallel()
}
