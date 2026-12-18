package store

import (
	"strings"
	"testing"
)

// TestMaintenanceIdentitiesShareThePrefixAndFit: every maintenance backend's application_name
// starts with the prefix a repair gate and the give-way read, names a kind of its own after it, and
// fits in the 63 bytes PostgreSQL keeps of an application_name (NAMEDATALEN − 1), so the server
// never truncates one into another; and the condition over pg_stat_activity matches the prefix's
// own spelling.
func TestMaintenanceIdentitiesShareThePrefixAndFit(t *testing.T) {
	t.Parallel()
	if MaintenanceApplicationPrefix != "dispatch-maintenance:" {
		t.Fatalf("MaintenanceApplicationPrefix = %q, want %q, the identity #9339's repair gate and the give-way read", MaintenanceApplicationPrefix, "dispatch-maintenance:")
	}
	seen := map[string]bool{}
	for _, name := range []string{
		MaintenanceFreezeApplication,
		MaintenanceReindexApplication,
		MaintenanceCleanupApplication,
		MaintenanceIndexBuildApplication,
		MaintenanceLeftoverDropApplication,
		MeaningVectorPassApplicationName,
	} {
		kind, found := strings.CutPrefix(name, MaintenanceApplicationPrefix)
		if !found || kind == "" {
			t.Errorf("%q does not start with %q and name a kind after it", name, MaintenanceApplicationPrefix)
		}
		if len(name) > 63 {
			t.Errorf("%q is %d bytes, more than the 63 PostgreSQL keeps", name, len(name))
		}
		if seen[name] {
			t.Errorf("%q names two kinds of maintenance backend", name)
		}
		seen[name] = true
	}
	if want := "a.application_name like '" + MaintenanceApplicationPrefix + "%'"; !strings.Contains(MaintenanceBackend, want) {
		t.Errorf("MaintenanceBackend = %q, want it to hold %q", MaintenanceBackend, want)
	}
	for _, clause := range []string{"a.datname = pg_catalog.current_database()", "a.usename = current_user"} {
		if !strings.Contains(MaintenanceBackend, clause) {
			t.Errorf("MaintenanceBackend = %q, want it to hold %q", MaintenanceBackend, clause)
		}
	}
}
