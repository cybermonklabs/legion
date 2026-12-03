package other

import "testing"

// allowed: a test of a package outside the census, which the rule does not judge
func TestForgetsBothOutsideTheCensus(t *testing.T) {
	_ = t.TempDir()
}
