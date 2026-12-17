package dbgauge_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

// TestAConnectionNameNamesProjectRegionAndInstance: DISPATCH_DATABASE_GAUGE names the instance by
// its connection name, <project>:<region>:<instance>, in the form infra/gcp's connectionNameRule
// takes, a domain-scoped project's domain included; anything else is refused naming the value.
func TestAConnectionNameNamesProjectRegionAndInstance(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][3]string{
		"example-project:us-central1:example-instance":                  {"example-project", "us-central1", "example-instance"},
		"example.com:example-project:europe-west4:db-1":                 {"example.com:example-project", "europe-west4", "db-1"},
		"project-123:asia-southeast1:a" + strings.Repeat("b", 96) + "9": {"project-123", "asia-southeast1", "a" + strings.Repeat("b", 96) + "9"},
	} {
		gauge, err := dbgauge.ParseConnectionName(name)
		if err != nil {
			t.Errorf("ParseConnectionName(%q): %v", name, err)
			continue
		}
		if got := [3]string{gauge.Project, gauge.Region, gauge.Instance}; got != want {
			t.Errorf("ParseConnectionName(%q) = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"", "example-project:example-instance", "Example-project:us-central1:example-instance",
		"example-project:us-central1:Example-instance", "example-project:us-central1:example-instance:extra",
		"example-project:us-central1:", ":us-central1:example-instance", "example-project:central:example-instance",
		" example-project:us-central1:example-instance",
	} {
		if gauge, err := dbgauge.ParseConnectionName(name); err == nil || !strings.Contains(err.Error(), "<project>:<region>:<instance>") {
			t.Errorf("ParseConnectionName(%q) = %+v, %v, want a refusal naming the form", name, gauge, err)
		}
	}
}
