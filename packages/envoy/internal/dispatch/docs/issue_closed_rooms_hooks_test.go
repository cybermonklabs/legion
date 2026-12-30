//go:build testhooks

package docs

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABrowserAppendOnAClosedIssueIsRefusedWithoutItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks = time.Hour, true
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{
		RereadOff:    true,
		DropReceived: []roombus.Kind{roombus.KindRelay, roombus.KindSignal, roombus.KindQuery, roombus.KindOwner},
	})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	runRoomSync(t, newRoomSync(service))
	readCounters := func() RoomCounters {
		t.Helper()
		counters, err := service.RoomCounters(artifactID)
		if err != nil {
			t.Fatalf("read the room counters: %v", err)
		}
		return counters
	}
	before := readCounters()
	requireUnnotifiedOpen := func() {
		t.Helper()
		state := service.lockExistingState(artifactID)
		if state == nil {
			t.Fatal("the room lost the open admission before the refused append")
		}
		open := !state.closed
		service.unlockState(artifactID, state)
		if !open {
			t.Fatal("the room learned the close before the browser's late append")
		}
	}
	requireUnnotifiedOpen()

	writeIssueClosed(t, database, "DOC-1", true)
	waitPastCloseMargin(t, database, "DOC-1")
	requireUnnotifiedOpen()
	requireRoomAnswers(t, alice, "with every wake and reread off the browser keeps its old admission")
	head := storedHead(t, database, artifactID)
	typeOver(t, alice, "before", "typed after the close")
	testwait.Until(t, "the room to close the late writer without storing its edit", func() (string, bool) {
		moved := storedHead(t, database, artifactID)
		if moved != head {
			t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue; stored text %q", head, moved, storedMarkdown(t, database, artifactID))
		}
		select {
		case <-alice.Ended:
			return "the socket ended and the stored head stayed unchanged", true
		default:
			return "the socket remains open and the stored head is unchanged", false
		}
	})
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue", head, moved)
	}
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	after := readCounters()
	if after.NotifiedIssueCloses != before.NotifiedIssueCloses || after.RecheckedIssueCloses != before.RecheckedIssueCloses {
		t.Fatalf("an issue wake or reread reached the room: before=%+v after=%+v", before, after)
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}
