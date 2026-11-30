package docs

import "testing"

func TestValidCheckBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		branch string
		valid  bool
	}{
		{"@", false},
		{"a@b", true},
		{"@a", true},
		{"topic/@", true},
		{"@{-1}", false},
	} {
		if got := validCheckBranch(row.branch); got != row.valid {
			t.Errorf("validCheckBranch(%q) = %t, want %t", row.branch, got, row.valid)
		}
	}
}
