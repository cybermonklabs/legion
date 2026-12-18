//go:build memory

package main

import "testing"

// A test of the tag that breaks the rule.
func TestBreaksOfTheTag(t *testing.T) {
	_ = t.Name()
}

// allowed: a test of the tag that calls t.Parallel() first
func TestKeepsOfTheTag(t *testing.T) {
	t.Parallel()
}

// allowed: a test of the tag that runs alone for the reason its first line gives
func TestKeepsSayingWhyNotOfTheTag(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	t.Setenv("PARALLELTESTS_FIXTURE", "1")
}
