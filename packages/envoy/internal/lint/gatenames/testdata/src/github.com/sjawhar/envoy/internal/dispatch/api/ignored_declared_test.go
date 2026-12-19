//go:build ignore

package api

// refuseDeclaredInAnIgnoredTest is cited in a test file no build of this run compiles, and declared
// there: the build that compiles the file holds the check, so the rule reports nothing.
func refuseDeclaredInAnIgnoredTest() {}
