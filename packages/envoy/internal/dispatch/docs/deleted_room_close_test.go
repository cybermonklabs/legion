package docs

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deleteCloses are the closes of a room a delete makes, each after the delete's commit: the
// deleting process's own (CloseDeletedRoom, which api.deleteArtifactAs calls once it has
// committed), the close the delete's announcement makes on every process (documentRemoved, the
// removal lane's handler) and the lane's pass after a LISTEN (recheckRemovedRooms). Each runs on a
// context the pool tracks, as each of theirs is (the request's, the lane's), so a second pooled
// connection one took while its transaction is open would be refused (store.ErrNestedAcquire).
var deleteCloses = []struct {
	name  string
	close func(t *testing.T, service *Service, artifactID string)
}{
	{name: "the deleting process's own close", close: func(t *testing.T, service *Service, artifactID string) {
		if err := service.CloseDeletedRoom(store.WithTransactionTracking(context.Background()), artifactID); err != nil {
			t.Fatalf("close the room of %s for its delete: %v", artifactID, err)
		}
	}},
	{name: "the delete's announcement", close: func(_ *testing.T, service *Service, artifactID string) {
		service.documentRemoved(store.WithTransactionTracking(context.Background()), artifactID)
	}},
	{name: "the pass after a LISTEN", close: func(_ *testing.T, service *Service, _ string) {
		service.recheckRemovedRooms(store.WithTransactionTracking(context.Background()))
	}},
}

// markDocumentDeleted commits what the delete of artifactID, a document of issueKey, writes of it
// in the order api.deleteArtifactAs takes its locks: the issue's owner lock, the room's lock
// (LockDocumentRoom), then the mark. It announces nothing and closes nothing, so every close the
// delete owes is the test's to make, as late as it likes.
func markDocumentDeleted(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delete of %s: %v", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("take %s's owner lock for the delete: %v", issueKey, err)
	}
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("take the room's lock of %s for the delete: %v", artifactID, err)
	}
	if _, err := tx.Exec(ctx, `update artifacts set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`,
		artifactID); err != nil {
		t.Fatalf("mark %s deleted: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the delete of %s: %v", artifactID, err)
	}
}

// restoreDocument commits the restore's clear of artifactID's mark in the order
// api.restoreArtifact takes its locks: the owner lock of issueKey, the document's issue, then the
// clear and the room's lock. It answers rather than failing the test, so a test runs it on a
// goroutine of its own.
func restoreDocument(ctx context.Context, database *store.Store, issueKey, artifactID string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the restore of %s: %w", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return fmt.Errorf("take %s's owner lock for the restore: %w", issueKey, err)
	}
	if _, err := tx.Exec(ctx, `update artifacts set deleted_at = null, deleted_by = null where id = $1`, artifactID); err != nil {
		return fmt.Errorf("clear the mark of %s: %w", artifactID, err)
	}
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		return fmt.Errorf("take the room's lock of %s for the restore: %w", artifactID, err)
	}
	return tx.Commit(ctx)
}

// documentOfIssue makes a document of issue DOC-number that holds text, seeded through service so
// a room of it loads inside the Proof schema, and leaves no room of it resident, so the row's own
// browser loads the first one.
func documentOfIssue(t *testing.T, database *store.Store, service *Service, number int) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, number, "# Notes\n")
	seedServiceText(t, service, artifactID, "Notes.\n")
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room the seed of %s loaded: %v", artifactID, err)
	}
	return artifactID
}

// requireRoomServes asks the room for its document over connection, a sync step 1 as a provider
// sends it, and fails the test, naming what, unless the room answers with its sync step 2: ygo
// sends a peer the document only in answer to that peer's own step 1, so the answer is proof that
// a room still serves the socket now, which a frame already on its way could not be.
func requireRoomServes(t *testing.T, connection *gws.Conn, artifactID, what string) {
	t.Helper()
	sendSyncStep1(t, connection, artifactID)
	_ = connection.SetReadDeadline(rowDeadline(t))
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("%s: the socket ended (%v) before its room answered the sync step 1, so no room serves it", what, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			t.Fatalf("%s: read the Hocuspocus document name: %v", what, err)
		}
		kind, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("%s: read the Hocuspocus message type: %v", what, err)
		}
		if kind != 0 { // Hocuspocus sync message.
			continue
		}
		if step, err := decoder.ReadVarUint(); err != nil {
			t.Fatalf("%s: read the sync message's type: %v", what, err)
		} else if step == ygsync.MsgSyncStep2 {
			return
		}
	}
}

// A delete's closes of its document's room all come after its commit (deleteCloses), and each
// can come after the document's restore has committed too and a browser has opened the live
// document again: the deleting process's own close after a slow commit, and the announcement on a
// process whose listener was redialing. That browser loaded a room of the restored document, or
// joined the one a browser kept open across the delete. Such a close reads the document live and
// closes nothing: the room the name holds stays, and it still serves every browser in it. A close
// that took whatever room the name held dropped those browsers, with every update their room had
// not stored yet.
//
// The pass after a LISTEN is not a row here: it reads the rows of the resident rooms first, and
// leaves out a document its read finds live (recheckRemovedRooms). A document it read deleted is
// closed through the same close as the announcement's, which reads the mark again under the
// owner's lock (CloseDeletedRoom).
func TestALateCloseForADeleteLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	number := 0
	for _, row := range deleteCloses[:2] {
		for _, held := range []bool{false, true} {
			number++
			issue := number
			issueKey := fmt.Sprintf("DOC-%d", issue)
			opened := "a browser loads the room after the restore"
			if held {
				opened = "a browser joins, after the restore, the room another held across the delete"
			}
			t.Run(row.name+", "+opened, func(t *testing.T) {
				service, server := newTestServiceInstance(t, database)
				artifactID := documentOfIssue(t, database, service, issue)
				var across *gws.Conn
				if held {
					across = admitSocket(t, server.URL, artifactID, "the browser that holds the room across the delete")
				}
				markDocumentDeleted(t, database, issueKey, artifactID)
				if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
					t.Fatal(err)
				}
				after := admitSocket(t, server.URL, artifactID, "the browser that opens the restored document")
				live := service.srv.GetDoc(artifactID)
				if live == nil {
					t.Fatalf("no room of %s is resident after a browser opened the restored document", artifactID)
				}

				row.close(t, service, artifactID)

				if got := service.srv.GetDoc(artifactID); got != live {
					t.Fatalf("after the late close for the delete the name holds the room %p, want %p, the room the restored document's browser is in", got, live)
				}
				requireRoomServes(t, after, artifactID, "the browser that opened the restored document")
				if across != nil {
					requireRoomServes(t, across, artifactID, "the browser that held the room across the delete and the restore")
				}
			})
		}
	}
}

// The control of the row above: each close for a delete (deleteCloses) of a document still
// deleted closes its room, and the browser that held it open has its socket ended, as every close
// for a delete did before it read the mark.
func TestACloseForADeleteClosesTheRoomOfADocumentStillDeleted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for number, row := range deleteCloses {
		t.Run(row.name, func(t *testing.T) {
			issueKey := fmt.Sprintf("DOC-%d", number+1)
			service, server := newTestServiceInstance(t, database)
			artifactID := documentOfIssue(t, database, service, number+1)
			connection := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
			markDocumentDeleted(t, database, issueKey, artifactID)

			row.close(t, service, artifactID)

			if service.srv.GetDoc(artifactID) != nil {
				t.Fatalf("%s left the room of %s, which is still deleted, resident", row.name, artifactID)
			}
			awaitServerClose(t, connection, "the browser of the deleted document's room")
		})
	}
}

// The close for a delete reads the mark and closes the room as one step against the restore
// (CloseDeletedRoom): it reads the mark under the document owner's lock and holds that lock until
// the room is closed, and the restore takes the same lock before it clears the mark. So a restore
// that comes while the close runs waits for the close and commits after it, and the mark stands
// until then: a browser that opens the document meanwhile is refused, so no room of the live
// document loads, and no browser of it joins the room, for the close to take. A close that let go
// of the lock between its read and the close would let the restore commit and that browser in,
// and then close the room under it.
func TestARestoreWaitsForTheCloseOfItsDeletedDocumentsRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	connection := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	// The close is held after it read the mark, at its first try at the room: roomServer.closeHeld
	// runs beforeClose holding the room's close gate, before ygo's close. The release is a cleanup
	// as well, registered after the service's shutdown and so run before it, so a row that fails
	// while the close is held leaves no shutdown waiting on its gate.
	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	var park sync.Once
	removeAwareness := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		park.Do(func() {
			close(parked)
			<-release
		})
		removeAwareness(room)
	}
	closed := make(chan error, 1)
	go func() {
		closed <- service.CloseDeletedRoom(store.WithTransactionTracking(context.Background()), artifactID)
	}()
	testwait.Receive(t, "the close for the delete to reach the room once it read the mark", parked)

	restored := make(chan error, 1)
	go func() { restored <- restoreDocument(context.Background(), database, "DOC-1", artifactID) }()
	owner := store.IssueOwner("DOC-1")
	testwait.Until(t, "the restore to wait on DOC-1's owner lock, which the close holds", func() (int, bool) {
		select {
		case err := <-restored:
			t.Fatalf("the restore returned (%v) while the close for the delete was still closing the room: the close let go of the owner's lock it read the mark under", err)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read the waiters on DOC-1's owner lock: %v", err)
		}
		return waiting, waiting > 0
	})
	refused, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err == nil {
		_ = refused.Close()
		t.Fatalf("a browser was admitted to %s while the close for its delete ran: the mark no longer stood", artifactID)
	}
	if response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("the browser that opened %s while the close for its delete ran was answered %v (%v), want 404: the mark stands", artifactID, response, err)
	}

	let()
	if err := testwait.Receive(t, "the close for the delete to return", closed); err != nil {
		t.Fatalf("close the room of %s for its delete: %v", artifactID, err)
	}
	if err := testwait.Receive(t, "the restore to commit once the close let go of the owner's lock", restored); err != nil {
		t.Fatal(err)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatalf("the room of %s is resident after the close for its delete returned", artifactID)
	}
	awaitServerClose(t, connection, "the browser of the deleted document's room")
	requireRoomServes(t, admitSocket(t, server.URL, artifactID, "the browser that opens the restored document"), artifactID,
		"the browser that opened the restored document")
}
