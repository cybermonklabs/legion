//go:build odatrace

package main_test

import "testing"

// A test of the external test package the build leaves out that breaks the rule, reported in the
// pass of the command's own package.
func TestBreaksOutsideBehindATag(t *testing.T) {
	_ = t.Name()
}
