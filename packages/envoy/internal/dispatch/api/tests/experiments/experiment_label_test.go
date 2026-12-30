//go:build testhooks

package experiments_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// TestALabelNamesItsExperimentByTheIDRule holds the label rule to the agreed table: a label is
// experiment:<id>, and the id, which matches ^[a-z][a-z0-9-]{1,29}$, is the
// experiment ID, unchanged; exp--x is one. Every other label names no experiment, and no label
// names a repository.
func TestALabelNamesItsExperimentByTheIDRule(t *testing.T) {
	t.Parallel()
	for _, check := range []struct{ label, id string }{
		{"experiment:exp-xb", "exp-xb"},
		{"experiment:exp--x", "exp--x"},
		{"experiment:ab", "ab"},
		{"experiment:a23456789012345678901234567890", "a23456789012345678901234567890"},
		{"experiment:", ""},
		{"experiment:exp_x", ""},
		{"experiment:EXP-xb", ""},
		{"experiment:9lives", ""},
		{"experiment:a", ""},
		{"experiment:a234567890123456789012345678901", ""},
		{"exp-xb", ""},
	} {
		id, ok := api.ExperimentOfLabelForTest(check.label)
		if id != check.id || ok != (check.id != "") {
			t.Errorf("experimentOfLabel(%q) = %q, %t; want %q, %t", check.label, id, ok, check.id, check.id != "")
		}
	}
}
