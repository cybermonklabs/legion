package pgmigrate

import (
	"testing"

	"github.com/sjawhar/envoy/internal/oplimit"
)

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	found := false
	for _, row := range oplimit.All() {
		if row.Package != "internal/pgmigrate" {
			continue
		}
		if row.Name != "LockTimeout" || found {
			t.Errorf("unexpected pgmigrate limit %q", row.Name)
			continue
		}
		found = true
		if want := LockTimeout.String(); row.Value != want {
			t.Errorf("pgmigrate limit %q = %q, want %q", row.Name, row.Value, want)
		}
	}
	if !found {
		t.Error("missing pgmigrate limit LockTimeout")
	}
}
