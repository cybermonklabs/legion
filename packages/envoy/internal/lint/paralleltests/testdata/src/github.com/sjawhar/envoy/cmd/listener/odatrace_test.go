//go:build odatrace

package main

import "testing"

// A test the build leaves out that breaks the rule, reported from the file's syntax.
func TestBreaksBehindATag(t *testing.T) {
	_ = t.Name()
}

// allowed: a test the build leaves out that runs alone for the reason its first line gives
func TestKeepsSayingWhyNotBehindATag(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	t.Setenv("PARALLELTESTS_FIXTURE", "1")
}
