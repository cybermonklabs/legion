//go:build testhooks && !race

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestABlocksReadInstallsAndReusesTheResidentEntry verifies on a room held by a read-only peer
// (running in a child copy of the test binary, as in arm 2 of the heap test) that a first
// service.Blocks read installs the resident entry (ResidentReadBuildsForTest rises by 1), a second
// reuses it (count unchanged), and the room remains resident after both.
func TestABlocksReadInstallsAndReusesTheResidentEntry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.srv.RoomIdleTimeout = time.Hour
	httpServer := newTestServer(t, service)
	markdown := heapFixtureMarkdown(t)
	fixture, docID, _ := prepareHeapFixture(t, service, 1, markdown)

	writeIssueClosed(t, database, "DOC-1", true)
	peer := startHeapPeer(t, httpServer.URL, docID, "alice")
	peer.connect(t, "readonly", fixture.sha256)
	if service.srv.GetDoc(docID) == nil {
		t.Fatalf("document %s is not resident after readonly peer connected", docID)
	}

	ctx := context.Background()
	before := service.ResidentReadBuildsForTest()
	checkBlocksRead(t, service, docID)
	afterFirst := service.ResidentReadBuildsForTest()
	if afterFirst != before+1 {
		t.Errorf("ResidentReadBuildsForTest after first Blocks = %d (before %d), want %d", afterFirst, before, before+1)
	}

	checkBlocksRead(t, service, docID)
	afterSecond := service.ResidentReadBuildsForTest()
	if afterSecond != afterFirst {
		t.Errorf("ResidentReadBuildsForTest after second Blocks = %d (after first %d), want no second build", afterSecond, afterFirst)
	}
	if service.srv.GetDoc(docID) == nil {
		t.Errorf("document %s is no longer resident after both Blocks reads", docID)
	}

	peer.leave(t)
	if err := service.Evict(ctx, docID); err != nil {
		t.Fatalf("evict room %s: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
}
