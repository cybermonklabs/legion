package processes

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"HealthPoolSize":                 strconv.Itoa(HealthPoolSize),
		"RegistryPoolSize":               strconv.Itoa(RegistryPoolSize),
		"HeartbeatInterval":              HeartbeatInterval.String(),
		"LiveWindow":                     LiveWindow.String(),
		"LiveWindow + HeartbeatInterval": (LiveWindow + HeartbeatInterval).String(),
	}
	for _, row := range oplimit.All() {
		if row.Package != "internal/dispatch/processes" {
			continue
		}
		if value, ok := want[row.Name]; !ok || row.Value != value {
			t.Errorf("processes limit %q = %q, want %q", row.Name, row.Value, value)
		}
		delete(want, row.Name)
	}
	for name := range want {
		t.Errorf("missing processes limit %q", name)
	}
}
