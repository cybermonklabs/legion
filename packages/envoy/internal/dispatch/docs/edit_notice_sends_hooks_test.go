//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEditNoticeSweepSendsNothingForANoticeMovedBehindItsClaim(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	ctx := context.Background()
	service.afterEditNoticeRead = func(artifactID string) {
		if _, err := service.store.Pool.Exec(ctx, `
			update document_edit_notices set to_version = to_version + 1 where artifact_id = $1
		`, artifactID); err != nil {
			t.Errorf("move the notice on behind the sweep: %v", err)
		}
	}
	var eventsBefore int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatalf("count events: %v", err)
	}
	published, unsubscribe := service.events.Subscribe()
	defer unsubscribe()

	sent, err := service.sendDueEditNotices(ctx)
	if err != nil || sent != 0 {
		t.Fatalf("sweep = %d sent, %v; want none sent and no failure", sent, err)
	}
	var eventsAfter, from, to int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsAfter); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("events went from %d to %d, want the claim's refusal to roll its batch's append back", eventsBefore, eventsAfter)
	}
	if err := service.store.Pool.QueryRow(ctx, `
		select from_version, to_version from document_edit_notices where artifact_id = $1
	`, document).Scan(&from, &to); err != nil {
		t.Fatalf("read the moved notice: %v", err)
	}
	if from != 1 || to != 3 {
		t.Fatalf("notice = %d..%d, want the moved 1..3 left as it stands", from, to)
	}
	marker := model.Event{Type: "test.edit-notice-sweep-returned"}
	service.events.Publish(marker)
	if event := testwait.Receive(t, "the marker published once the sweep returned", published); event.Type != marker.Type {
		t.Fatalf("published %s for a notice the sweep did not claim", event.Type)
	}
}

// If this test fails because it is brittle, delete it.
func TestEditNoticeSweepSkipsDeletedArtifact(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, _ := newTestServiceTo(t, logger)
	gone := createIssueDocument(t, service.store, 5, "Gone.")
	kept := createIssueDocument(t, service.store, 6, "Kept.")
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	addPersonsVersion(t, service.store, gone, 2, "Gone, edited.\n", alice)
	addPersonsVersion(t, service.store, kept, 2, "Kept, edited.\n", alice)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update document_edit_notices set due_at = due_at - interval '1 minute' where artifact_id = $1
	`, gone); err != nil {
		t.Fatalf("make the deleted document's notice the first due: %v", err)
	}
	var read []string
	service.afterEditNoticeIDs = func(ids []string) {
		read = slices.Clone(ids)
		ctx := context.Background()
		for _, table := range []string{"doc_snapshots", "doc_updates", "doc_checkpoints", "artifact_versions", "events"} {
			if _, err := service.store.Pool.Exec(ctx, "delete from "+table+" where artifact_id = $1", gone); err != nil {
				t.Errorf("delete %s of the document: %v", table, err)
			}
		}
		if _, err := service.store.Pool.Exec(ctx, `delete from artifacts where id = $1`, gone); err != nil {
			t.Errorf("delete the document: %v", err)
		}
	}
	sent, err := service.sendDueEditNotices(context.Background())
	if err != nil || sent != 1 {
		t.Fatalf("sweep = %d sent, %v; want the kept document's notice sent:\n%s", sent, err, logs.String())
	}
	if !slices.Equal(read, []string{gone, kept}) {
		t.Fatalf("the sweep read the due ids %v, want the deleted document's first, then the kept one's", read)
	}
	if edits := humanEdits(t, service.store, kept); len(edits) != 1 {
		t.Fatalf("the kept document's edit notices = %d, want 1", len(edits))
	}
	if edits := humanEdits(t, service.store, gone); len(edits) != 0 {
		t.Fatalf("the deleted document's edit notices = %d, want none", len(edits))
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("the sweep logged an error for a deleted document:\n%s", logs.String())
	}
}

func TestEditNoticeAVersionFromTheStoreNamesNoEditInFlightInTheRoom(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
	if person := storedLastPerson(t, pair.taskA, pair.artifactID); person == nil || *person != bob {
		t.Fatalf("the stored latest person sender after bob's edit = %+v, want bob", person)
	}
	if row, open := readEditNotice(t, pair.taskA, pair.artifactID); open {
		t.Fatalf("a window names %+v before any version over bob's edit, want none", row.lastEditor)
	}

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	version := commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	if slices.Contains(version.Authors, alice) || !slices.Contains(version.Authors, bob) {
		t.Fatalf("the version named while alice's edit was in flight lists %+v, want bob and no alice", version.Authors)
	}
	row, open := readEditNotice(t, pair.taskA, pair.artifactID)
	if !open {
		t.Fatal("the version over bob's stored edit opened no window naming anyone, want one naming bob")
	}
	if row.lastEditor != bob {
		t.Fatalf("last editor = %+v, want bob, whose edit the version holds, not alice, whose edit was in flight", row.lastEditor)
	}
	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
}
