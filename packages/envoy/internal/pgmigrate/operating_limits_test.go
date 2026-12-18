package pgmigrate

import (
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	want := map[string]string{
		"LockTimeout":                LockTimeout.String(),
		"IndexBuildStatementTimeout": IndexBuildStatementTimeout.String(),
	}
	for _, row := range oplimit.All() {
		if row.Package != "internal/pgmigrate" {
			continue
		}
		value, ok := want[row.Name]
		if !ok {
			t.Errorf("unexpected pgmigrate limit %q", row.Name)
			continue
		}
		if row.Value != value {
			t.Errorf("pgmigrate limit %q = %q, want %q", row.Name, row.Value, value)
		}
		delete(want, row.Name)
	}
	for name := range want {
		t.Errorf("missing pgmigrate limit %s", name)
	}
}
