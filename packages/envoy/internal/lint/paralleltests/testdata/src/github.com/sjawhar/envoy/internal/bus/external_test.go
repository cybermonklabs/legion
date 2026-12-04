package bus_test

import "testing"

// want +1 `^paralleltests: TestBreaksOutside neither calls t\.Parallel\(\) as its first statement`
func TestBreaksOutside(t *testing.T) {
	_ = t.Name()
}

// allowed: a test of the external test package that calls t.Parallel() first
func TestKeepsOutside(t *testing.T) {
	t.Parallel()
}
