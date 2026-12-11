package main

import "testing"

// build-go builds nothing for a model without Go tests, and refuses a model the manifest lacks.
func TestBuildGoSelectsModelsByName(t *testing.T) {
	root := runRepo(t, lockCatalog)
	command(t, root, []string{"build-go"}, 0, "", "")
	command(t, root, []string{"build-go", "lock"}, 0, "", "")
	command(t, root, []string{"build-go", "nope"}, 2, "", "models: build-go: unknown model nope\n")
}
