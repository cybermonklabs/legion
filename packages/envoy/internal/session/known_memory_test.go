//go:build !race

package session

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

const knownSessionMemoryBound = 127 << 20
const knownSessionMemoryRecords = 100_000

//nolint:paralleltest // runtime.ReadMemStats reads the heap of the whole process.
func TestKnownSessionsMemoryForAHundredThousandRecords(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	known := newKnownSessions(nil, knownSessionsOpts{now: time.Now})
	now := time.Now().UnixMilli()
	const wire = `{"session_id":%q,"title":"session %d of the memory measurement","capabilities":["aside"],` +
		`"topics":["notifications.agent.%s","notifications.team.squad-%d"],"last_seen":%d,` +
		`"principal":%q,"principal_recorded":true,"scope":{"projects":["INFRA"],"principal":%q,"recorded_at":%d}}`
	var value []byte
	for i := range knownSessionMemoryRecords {
		sessionID := fmt.Sprintf("ses_%024d", i)
		principal := fmt.Sprintf("person-%d@example.com", i%10)
		value = fmt.Appendf(value[:0], wire, sessionID, i, sessionID, i%10, now, principal, principal, now)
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
	matched, wrongScope := 0, 0
	known.eachMatch("notifications.team.squad-3", func(row KnownSession) {
		matched++
		projects := row.scopeProjects()
		if !row.ScopeRecorded() || row.Principal != "person-3@example.com" || len(projects) != 1 || projects[0] != "INFRA" {
			wrongScope++
		}
	})
	if matched != knownSessionMemoryRecords/10 {
		t.Fatalf("the team topic matched %d records, want %d", matched, knownSessionMemoryRecords/10)
	}
	if wrongScope != 0 {
		t.Fatalf("%d team-topic records did not retain their principal and project scope", wrongScope)
	}
	t.Logf("%d records and their subject index hold %d bytes (%.1f MiB), %d bytes each",
		knownSessionMemoryRecords, held, float64(held)/(1<<20), held/knownSessionMemoryRecords)
	if held > knownSessionMemoryBound {
		t.Errorf("%d records hold %d bytes, above the %d-byte bound", knownSessionMemoryRecords, held, knownSessionMemoryBound)
	}
}

func TestASecondTestOfTheMemoryFileThatNoTargetNames(t *testing.T) {}
