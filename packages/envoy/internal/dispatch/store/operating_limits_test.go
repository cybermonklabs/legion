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

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"sharedPoolSize":            strconv.Itoa(sharedPoolSize),
		"RoomsPoolSize":             strconv.Itoa(RoomsPoolSize),
		"roomAppendsPoolSize":       strconv.Itoa(roomAppendsPoolSize),
		"healthPoolSize":            strconv.Itoa(healthPoolSize),
		"LeasePoolSize":             strconv.Itoa(LeasePoolSize),
		"outboxPoolSize":            strconv.Itoa(outboxPoolSize),
		"compactionPoolSize":        strconv.Itoa(compactionPoolSize),
		"textTreePoolSize":          strconv.Itoa(textTreePoolSize),
		"registryPoolSize":          strconv.Itoa(registryPoolSize),
		"horizonPoolSize":           strconv.Itoa(horizonPoolSize),
		"listenerConnections":       strconv.Itoa(listenerConnections),
		"HNSWFreezeConnections":     strconv.Itoa(HNSWFreezeConnections),
		"ConnectionsPerProcess":     strconv.Itoa(ConnectionsPerProcess),
		"2 * ConnectionsPerProcess": strconv.Itoa(2 * ConnectionsPerProcess),
		"listenerConnections - 1":   strconv.Itoa(listenerConnections - 1),
		"LargeTableBytes":           strconv.FormatInt(LargeTableBytes, 10),
		"SmallIndexBuildBudget":     SmallIndexBuildBudget.String(),
	}
	got := storeLimitValues()
	for name, value := range want {
		if got[name] != value {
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
