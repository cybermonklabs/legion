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
		"outboxPoolSize", "compactionPoolSize", "textTreePoolSize", "registryPoolSize", "horizonPoolSize",
		"listenerConnections", "HNSWFreezeConnections",
	} {
		sum += readCount(name)
	}
	if total := readCount("ConnectionsPerProcess"); sum != total {
		t.Errorf("pool rows sum to %d, printed ConnectionsPerProcess is %d", sum, total)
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
