//go:build ignore

package tools

import "testing"

// allowed: a test file the build leaves out whose package clause names another package
func TestForgetsBothInAnotherPackage(t *testing.T) {
	_ = t.Name()
}
