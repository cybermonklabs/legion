//go:build testhooks

package docs

import (
	"testing"
)

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}
<<<<<<< ours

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
	service.hooks = newTestHooks(TestHooks{Enabled: true})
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
||||||| base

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
=======
>>>>>>> theirs
