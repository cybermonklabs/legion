package store

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

// The store declares the shared pool's size alone: each purpose pool's size is its user's row
// (Purpose), and the connections one process opens are cmd/dispatch's row.
func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]int{
		"SharedPoolSize": SharedPoolSize,
	}
	got := storeLimitValues()
	for name, count := range want {
		if value := strconv.Itoa(count); got[name] != value {
			t.Errorf("store limit %q = %q, want %q", name, got[name], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("store has %d rows, want %d: %v", len(got), len(want), got)
	}
}

func storeLimitValues() map[string]string {
	values := make(map[string]string)
	for _, row := range oplimit.All() {
		if row.Package == "internal/dispatch/store" {
			values[row.Name] = row.Value
		}
	}
	return values
}
