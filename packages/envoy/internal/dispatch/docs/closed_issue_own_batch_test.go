//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestABrowserUpdateTheClosedIssuesGateCutsFromItsOwnBatchIsRefusedToItsSender(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatalf("alice's browser loaded no room of %s that lists an instance, so the keystrokes below are recorded on none", artifactID)
	}
	head := storedHead(t, database, artifactID)
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)

	browser := &browserOrigin{}
	record := func(seq uint64, update []byte, observed time.Time) *queuedClass {
		class := service.queueUpdateClass(artifactID, update, documentUpdateClass{
			seq:            seq,
			contentChanged: true,
			durable:        true,
			credit:         service.creditContentChange(artifactID, browser, &instance.hold, roomPoint{cursor: &instance.cursor, seq: seq}, nil),
			cursor:         &instance.cursor,
			observed:       observed,
			instance:       instance,
		}, false)
		instance.listUnstored(class)
		return class
	}
	_, inTime := peerEdit(t, live, appendBlocks(t, "typed in time\n"))
	_, late := peerEdit(t, live, appendBlocks(t, "typed after the close\n"))
	now := time.Now()
	a := record(1, inTime, now.Add(-time.Minute))
	b := record(2, late, now)
	adapter := &servicePersistenceAdapter{store: service.persistence, service: service}

	if err := adapter.StoreUpdateContext(ctx, artifactID, late); err != nil {
		t.Fatalf("B's call = %v, want nil: a closed issue's refusal fails no room", err)
	}
	if !a.stored.Load() {
		t.Fatal("B's call did not store A, so its batch's run did not hold the keystroke recorded before B and the gate cut nothing from it: nothing here is tested")
	}
	if b.stored.Load() {
		t.Fatal("B's call marked B stored: the gate admitted the keystroke the room took after the close margin was out")
	}
	refused := instance.refusedAppendClose.Load() == appendCloseIssue
	if err := adapter.StoreUpdateContext(ctx, artifactID, inTime); err != nil {
		t.Fatalf("A's call = %v, want nil: B's call stored A", err)
	}

	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d, want one stored update: A, the keystroke the room took in time", head, moved)
	}
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, without A, the keystroke the room took while the issue was open", stored)
	}
	if strings.Contains(stored, "typed after the close") {
		t.Fatalf("the store reads %q, holding B, the keystroke the room took after the close margin was out", stored)
	}
	if !refused {
		t.Fatal("B's call returned with B neither stored nor refused: refuseClosedIssueAppend never ran for the room, which goes on taking alice's keystrokes on the closed issue, and no later call meets the gate for B, whose class left the queue as its call ended")
	}
	requireEnds(t, alice, "B's call refused B on the closed issue and left alice's browser connected")
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", live)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", stored)
}
