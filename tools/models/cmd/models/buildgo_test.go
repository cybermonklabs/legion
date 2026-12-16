package main

import "testing"

// build-go builds nothing for a model without Go tests, refuses a model the manifest lacks, and
// refuses to run with no --out.
func TestBuildGoSelectsModelsByName(t *testing.T) {
	root := runRepo(t, lockCatalog)
	out := t.TempDir()
	command(t, root, []string{"build-go", "--out", out}, 0, "", "")
	command(t, root, []string{"build-go", "--out", out, "lock"}, 0, "", "")
	command(t, root, []string{"build-go", "--out", out, "nope"}, 2, "", "models: build-go: unknown model nope\n")
	command(t, root, []string{"build-go", "lock"}, 2, "", "models: build-go: --out names no directory\n")
}
