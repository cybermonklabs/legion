package docs

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// DurableTree reads whether a room of the document is resident and how many browsers are connected
// to it while it holds the document's record, which a browser takes to register. A browser that
// joins, and so makes the room resident, between the record's lookup and its lock is counted with
// its room: residency read before the record would answer the connection without the room.
func TestDurableTreeReadsResidencyAndConnectionsTogether(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	// The seed can leave a room resident, which would answer resident however the read orders
	// its two looks; with none, only the browser that joins makes one.
	if slices.Contains(service.srv.Rooms(), artifactID) {
		if err := service.srv.CloseRoom(artifactID, true); err != nil {
			t.Fatalf("close the seed's room: %v", err)
		}
	}
	if slices.Contains(service.srv.Rooms(), artifactID) {
		t.Fatal("the seed's room is still resident")
	}
	var reading, joined atomic.Bool
	service.afterStateLookup = func(room string) {
		if room == artifactID && reading.Load() && joined.CompareAndSwap(false, true) {
			connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
		}
	}
	reading.Store(true)
	durable, err := service.DurableTree(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the durable tree: %v", err)
	}
	if !joined.Load() || durable.Connections != 1 || !durable.Resident {
		t.Fatalf("a browser that joined as the record was looked up: browser joined %t, connections %d, resident %t; want 1 connection and a resident room",
			joined.Load(), durable.Connections, durable.Resident)
	}
}
