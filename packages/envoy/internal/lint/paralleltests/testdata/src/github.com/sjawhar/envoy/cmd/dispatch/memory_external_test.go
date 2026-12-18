//go:build memory

package main_test

import "testing"

// A test of the tag in the external test package that breaks the rule.
func TestBreaksOutsideOfTheTag(t *testing.T) {
	_ = t.Name()
}
