package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}

// The room-counters hook counts each notification that a document's issue closed or reopened
// which the issue-open lane applies to the document (issueOpenChanged), and apart from it each
// close the recheck after a LISTEN (recheckResidentIssues) makes. Here the issue closes with
// nothing notified, as a listener's redial leaves it, and the recheck closes alice's room: a
// close of the service's, one recheck's close and no notification applied. The reopen is then
// notified, and the lane's close of alice's read-only room counts one notification and no
// recheck. A recheck that finds the room's record matching the issue, as the one after alice
// reconnects does, closes nothing and counts nothing.
func TestRoomCountersCountTheIssueNotificationsTheIssueOpenLaneApplies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")

	writeIssueClosed(t, database, "DOC-1", true)
	service.recheckResidentIssues(poolguard.WithTransactionTracking(context.Background()))
	requireEnds(t, alice, "the recheck of issue DOC-1's close left alice's browser connected")
	if counters := requireRoomCounters(t, service, artifactID); counters.RoomCloses == 0 || counters.NotifiedIssueCloses != 0 {
		t.Fatalf("after the recheck closed alice's room the counters hold %d room closes and %d notified issue closes, want a close and no notification applied",
			counters.RoomCloses, counters.NotifiedIssueCloses)
	}
	if rechecked := requireRoomCounters(t, service, artifactID).RecheckedIssueCloses; rechecked != 1 {
		t.Fatalf("after the recheck closed alice's room the counters hold %d rechecked issue closes, want 1", rechecked)
	}

	alice = connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
	setIssueClosedHere(t, service, "DOC-1", false)
	requireEnds(t, alice, "the notified reopen of issue DOC-1 left alice's read-only browser connected")
	if closes := requireRoomCounters(t, service, artifactID).NotifiedIssueCloses; closes != 1 {
		t.Fatalf("after one notified reopen the counters hold %d notified issue closes, want 1", closes)
	}
	if rechecked := requireRoomCounters(t, service, artifactID).RecheckedIssueCloses; rechecked != 1 {
		t.Fatalf("after a notified reopen the counters hold %d rechecked issue closes, want the recheck's 1 alone", rechecked)
	}

	connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	service.recheckResidentIssues(poolguard.WithTransactionTracking(context.Background()))
	if rechecked := requireRoomCounters(t, service, artifactID).RecheckedIssueCloses; rechecked != 1 {
		t.Fatalf("after a recheck of a room whose record matches its issue the counters hold %d rechecked issue closes, want the first recheck's 1 alone", rechecked)
	}
}

// storedVersionHead is the highest version database stores of artifactID.
func storedVersionHead(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read the stored head of %s: %v", artifactID, err)
	}
	return head
}

// A hold of a room's persistence ends at its release (ReleaseRoomPersistence) as well as at its
// bound, so a test that holds an append past any run it makes lets it go by an event: alice's
// keystroke, held under a ten-minute bound, is stored once the hold is released, within the room's
// own wait for its appends, which gives up when appends stop landing far inside that bound.
func TestAReleaseOfAPersistenceHoldWakesAHeldAppendAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	head := storedVersionHead(t, database, artifactID)

	if err := service.HoldRoomPersistence(artifactID, 10*time.Minute); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, alice, "before", "typed under the hold")
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	if stored := storedVersionHead(t, database, artifactID); stored != head {
		t.Fatalf("the document moved from update %d to %d under the hold: the hold held nothing, so its release is not tested", head, stored)
	}

	if err := service.ReleaseRoomPersistence(artifactID); err != nil {
		t.Fatalf("release the hold of the room's appends: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedVersionHead(t, database, artifactID); stored <= head {
		t.Fatalf("the document stands at update %d after the release, want past %d: the held keystroke was not stored", stored, head)
	}
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed under the hold") {
		t.Fatalf("the store renders %q, without the keystroke the hold held", stored)
	}
}
