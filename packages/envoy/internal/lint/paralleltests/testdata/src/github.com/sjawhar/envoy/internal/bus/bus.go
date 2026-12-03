// Package bus stands in for a package of paralleltests.Packages.
package bus

import "testing"

// allowed: a function of a non-test file, which go test does not run
func TestShapedHelper(t *testing.T) {
	_ = t.TempDir()
}
