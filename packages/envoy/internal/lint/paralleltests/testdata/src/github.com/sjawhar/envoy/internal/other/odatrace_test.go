//go:build odatrace

package other

import "testing"

// allowed: a test the build leaves out, of a package outside the census
func TestForgetsBothBehindATagOutsideTheCensus(t *testing.T) {
	_ = t.TempDir()
}
