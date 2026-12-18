package store

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

func TestThePoolRowsSumToConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	rows := storeLimitValues()
	readCount := func(name string) int {
		value, ok := rows[name]
		if !ok {
			t.Fatalf("missing store limit %q", name)
		}
		count, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("store limit %q = %q, want a count", name, value)
		}
		return count
	}

	sum := 0
	for _, name := range []string{
		"sharedPoolSize", "RoomsPoolSize", "roomAppendsPoolSize", "healthPoolSize", "LeasePoolSize",
		"observerPoolSize",
		"outboxPoolSize", "compactionPoolSize", "textTreePoolSize", "registryPoolSize", "horizonPoolSize",
		"listenerConnections", "HNSWFreezeConnections",
	} {
		sum += readCount(name)
	}
	if total := readCount("ConnectionsPerProcess"); sum != total {
		t.Errorf("pool rows sum to %d, printed ConnectionsPerProcess is %d", sum, total)
	}
}

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]int{
		"sharedPoolSize":            sharedPoolSize,
		"RoomsPoolSize":             RoomsPoolSize,
		"roomAppendsPoolSize":       roomAppendsPoolSize,
		"healthPoolSize":            healthPoolSize,
		"observerPoolSize":          observerPoolSize,
		"LeasePoolSize":             LeasePoolSize,
		"outboxPoolSize":            outboxPoolSize,
		"compactionPoolSize":        compactionPoolSize,
		"textTreePoolSize":          textTreePoolSize,
		"registryPoolSize":          registryPoolSize,
		"horizonPoolSize":           horizonPoolSize,
		"listenerConnections":       listenerConnections,
		"HNSWFreezeConnections":     HNSWFreezeConnections,
		"ConnectionsPerProcess":     ConnectionsPerProcess,
		"2 * ConnectionsPerProcess": 2 * ConnectionsPerProcess,
		"listenerConnections - 1":   listenerConnections - 1,
	}
	got := storeLimitValues()
	for name, count := range want {
		if value := strconv.Itoa(count); got[name] != value {
			t.Errorf("store limit %q = %q, want %q", name, got[name], value)
		}
	}
	if timeout := MigrationLockTimeout.String(); got["MigrationLockTimeout"] != timeout {
		t.Errorf("store limit %q = %q, want %q", "MigrationLockTimeout", got["MigrationLockTimeout"], timeout)
	}
	if len(got) != len(want)+1 {
		t.Errorf("store has %d rows, want %d: %v", len(got), len(want)+1, got)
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
