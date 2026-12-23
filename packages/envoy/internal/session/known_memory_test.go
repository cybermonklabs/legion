package session

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

const knownSessionMemoryBound = 128 << 20
const knownSessionMemoryRecords = 100_000

//nolint:paralleltest // runtime.ReadMemStats reads the heap of the whole process.
func TestKnownSessionsMemoryForAHundredThousandRecords(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	known := newKnownSessions(nil, knownSessionsOpts{now: time.Now})
	now := time.Now().UnixMilli()
	for i := range knownSessionMemoryRecords {
		sessionID := fmt.Sprintf("ses_%024d", i)
		principal := fmt.Sprintf("person-%d@example.com", i%10)
		value, err := json.Marshal(KnownSession{
			SessionID:         sessionID,
			Title:             fmt.Sprintf("session %d of the memory measurement", i),
			Capabilities:      []string{"aside"},
			Topics:            []string{"notifications.agent." + sessionID, fmt.Sprintf("notifications.team.squad-%d", i%10)},
			LastSeen:          now,
			Principal:         principal,
			PrincipalRecorded: true,
			Scope:             NewKnownScope(principal, []string{"INFRA"}),
		})
		if err != nil {
			t.Fatalf("encode %s: %v", sessionID, err)
		}
		knownCache{known}.Apply(kvwatch.Entry{Key: sessionID, Value: value, Revision: uint64(i + 1), Op: kvwatch.OpPut}, kvwatch.Read{})
	}

	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc < before.HeapAlloc {
		t.Fatalf("memory sample is invalid: the retained heap fell from %d to %d bytes", before.HeapAlloc, after.HeapAlloc)
	}
	held := after.HeapAlloc - before.HeapAlloc

	known.mu.RLock()
	stored := known.records.Len()
	known.mu.RUnlock()
	if stored != knownSessionMemoryRecords {
		t.Fatalf("the store holds %d records, want %d", stored, knownSessionMemoryRecords)
	}
	matched := 0
	known.eachMatch("notifications.team.squad-3", func(KnownSession) { matched++ })
	if matched != knownSessionMemoryRecords/10 {
		t.Fatalf("the team topic matched %d records, want %d", matched, knownSessionMemoryRecords/10)
	}
	t.Logf("%d records and their subject index hold %d bytes (%.1f MiB), %d bytes each",
		knownSessionMemoryRecords, held, float64(held)/(1<<20), held/knownSessionMemoryRecords)
	if held > knownSessionMemoryBound {
		t.Errorf("%d records hold %d bytes, above the %d-byte bound", knownSessionMemoryRecords, held, knownSessionMemoryBound)
	}
}
