package docs

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

var deleteCloses = []struct {
	name  string
	close func(t *testing.T, service *Service, artifactID string)
}{
	{name: "the deleting process's own close", close: func(t *testing.T, service *Service, artifactID string) {
		if err := service.CloseDeletedRoom(poolguard.WithTransactionTracking(context.Background()), artifactID); err != nil {
			t.Fatalf("close the room of %s for its delete: %v", artifactID, err)
		}
	}},
	{name: "the delete's announcement", close: func(_ *testing.T, service *Service, artifactID string) {
		service.documentRemoved(poolguard.WithTransactionTracking(context.Background()), artifactID)
	}},
	{name: "the pass after a LISTEN", close: func(_ *testing.T, service *Service, _ string) {
		service.recheckRemovedRooms(poolguard.WithTransactionTracking(context.Background()))
	}},
}

func markDocumentDeleted(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	if err := deleteDocument(context.Background(), database, issueKey, artifactID); err != nil {
		t.Fatal(err)
	}
}

func deleteDocument(ctx context.Context, database *store.Store, issueKey, artifactID string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the delete of %s: %w", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return fmt.Errorf("take %s's owner lock for the delete: %w", issueKey, err)
	}
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		return fmt.Errorf("take the room's lock of %s for the delete: %w", artifactID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)
		on conflict (artifact_id) do update
			set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = artifact_deletions.delete_count + 1`,
		artifactID); err != nil {
		return fmt.Errorf("mark %s deleted: %w", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the delete of %s: %w", artifactID, err)
	}
	return nil
}

func restoreDocument(ctx context.Context, database *store.Store, issueKey, artifactID string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the restore of %s: %w", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := restoreDocumentIn(ctx, tx, issueKey, artifactID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func restoreDocumentIn(ctx context.Context, tx pgx.Tx, issueKey, artifactID string) error {
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return fmt.Errorf("take %s's owner lock for the restore: %w", issueKey, err)
	}
	if _, err := tx.Exec(ctx, `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`, artifactID); err != nil {
		return fmt.Errorf("clear the mark of %s: %w", artifactID, err)
	}
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		return fmt.Errorf("take the room's lock of %s for the restore: %w", artifactID, err)
	}
	return nil
}

func documentOfIssue(t *testing.T, database *store.Store, service *Service, number int) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, number, "# Notes\n")
	seedServiceText(t, service, artifactID, "Notes.\n")
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room the seed of %s loaded: %v", artifactID, err)
	}
	return artifactID
}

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
		if kind != 0 {
			continue
		}
		if step, err := decoder.ReadVarUint(); err != nil {
			t.Fatalf("%s: read the sync message's type: %v", what, err)
		} else if step == ygsync.MsgSyncStep2 {
			return
		}
	}
}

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
				opened = "the room a browser held open across the delete stays open"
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
				var after *gws.Conn
				if !held {
					after = admitSocket(t, server.URL, artifactID, "the browser that opens the restored document")
				}
				live := service.srv.GetDoc(artifactID)
				if live == nil {
					t.Fatalf("no room of %s is resident after the restore and the opening of the document", artifactID)
				}

				row.close(t, service, artifactID)

				if got := service.srv.GetDoc(artifactID); got != live {
					t.Fatalf("after the late close for the delete the name holds the room %p, want %p, the room the restored document's browser is in", got, live)
				}
				if after != nil {
					requireRoomServes(t, after, artifactID, "the browser that opened the restored document")
				}
				if across != nil {
					requireRoomServes(t, across, artifactID, "the browser that held the room across the delete and the restore")
				}
			})
		}
	}
}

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

func TestARestoreWaitsForTheCloseOfItsDeletedDocumentsRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	connection := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
	markDocumentDeleted(t, database, "DOC-1", artifactID)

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
		closed <- service.CloseDeletedRoom(poolguard.WithTransactionTracking(context.Background()), artifactID)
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

type stateRefusal struct {
	name         string
	refuse, lift func(t *testing.T, database *store.Store, artifactID string)
	started      func(*roomInstance) *atomic.Bool
}

var (
	deletedDocumentRefusal = stateRefusal{
		name: "a deleted document, restored",
		refuse: func(t *testing.T, database *store.Store, artifactID string) {
			markDocumentDeleted(t, database, "DOC-1", artifactID)
		},
		lift: func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
				t.Fatal(err)
			}
		},
		started: func(instance *roomInstance) *atomic.Bool { return &instance.deleteCloseStarted },
	}
	closedIssueRefusal = stateRefusal{
		name: "a closed issue, reopened",
		refuse: func(t *testing.T, database *store.Store, _ string) {
			writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
		},
		lift: func(t *testing.T, database *store.Store, _ string) {
			writeIssueClosed(t, database, "DOC-1", false)
		},
		started: func(instance *roomInstance) *atomic.Bool { return &instance.issueCloseStarted },
	}
)

const refusedKeystrokeText = "typed while refused"

type parkedRefusal struct {
	refusal    stateRefusal
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	alice      *docstest.Peer
	refused    *roomInstance
	let        func()
	begun      <-chan struct{}
}

func (r parkedRefusal) lift(t *testing.T) {
	t.Helper()
	r.refusal.lift(t, r.database, r.artifactID)
}

func (r parkedRefusal) waitForClose(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the close the refusal started to begin", r.begun)
	waitForRefusedAppendClose(t, r.service)
}
<<<<<<< ours
||||||| base

// The close a refused append starts for the delete can run after the document's restore has
// committed, and it closes the room whose append was refused all the same. ygo applied alice's
// keystroke to that room in memory and the append stored none of it, so the room holds an edit
// the store does not: left open, it hands the edit to every browser that syncs from it, while a
// process that loads the document from the store never sees it. Here the close parks before it
// runs (beforeRefusedAppendClose), the restore commits, and the close is let go: the instance
// whose append was refused must be gone and alice's socket ended, and bob's browser, which opens
// the restored document next, loads a room of its own from the store, without the refused edit.
// A close that reads the mark at that point finds the document live and leaves alice's room open,
// and bob joins it and syncs the edit the store never took: the row fails on such a close.
func TestTheCloseOfARefusedAppendTakesItsRoomWhenTheRestoreCommitsFirst(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	refusal.lift(t)

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("the room of %s still holds the instance whose append was refused for the delete, after the restore committed: it serves an edit its stored history does not hold", artifactID)
	}
	requireEnds(t, refusal.alice, "the close of the refused append left alice's browser on the room that took the edit the store refused")
	connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("bob's browser joined the room of %s whose append was refused, rather than a room loaded from the store", artifactID)
	}
}

// The control of the row above: the close of a refused append takes the instance whose append
// was refused and no other room. Here the delete's announcement closes alice's room while the
// refusal's close is parked (documentRemoved), the restore commits, and bob's browser loads a room
// of the restored document, a new instance under the same name (instanceOf, GetDoc). That room
// loaded from the store after the restore and holds nothing the store does not, so when the
// parked close is let go, bob's room stands and still answers him: the close checks, under the
// room's close gate, that the room still holds the refused instance (roomServer.closeOwned).
func TestTheCloseOfARefusedAppendLeavesTheRoomLoadedAfterTheRestoreOpen(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	service.documentRemoved(poolguard.WithTransactionTracking(context.Background()), artifactID)
	requireEnds(t, refusal.alice, "the delete's announcement left alice's browser on the deleted document's room")
	refusal.lift(t)
	bob := connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refusal.refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if held := service.instanceOf(service.srv.GetDoc(artifactID)); held != reloaded {
		t.Fatalf("the close of the refused append took the room of %s that bob loaded after the restore", artifactID)
	}
	requireRoomAnswers(t, bob, "the close of the refused append left bob on the room he loaded after the restore")
}

type outlivedRoom struct {
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	alice      *docstest.Peer
	instance   *roomInstance
	text       string
	begun      <-chan struct{}
}

const outlivedRoomHold = 3 * time.Second

func openRoomAcrossDelete(t *testing.T) outlivedRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	text := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", text)
	instance := service.instanceOf(service.srv.GetDoc(artifactID))
	if instance == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	begun := make(chan struct{})
	var begin sync.Once
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			begin.Do(func() { close(begun) })
		}
	}

	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := service.HoldRoomPersistence(artifactID, outlivedRoomHold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, alice, "before", refusedKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	return outlivedRoom{database: database, service: service, serverURL: server.URL, artifactID: artifactID,
		alice: alice, instance: instance, text: text, begun: begun}
}

func (r outlivedRoom) requireHeldAcrossTheRestore(t *testing.T) {
	t.Helper()
	if !r.service.hasDurableAppend(r.artifactID) {
		t.Fatalf("alice's held append finished before the restore committed, so the restore met no queued keystroke and nothing here is tested")
	}
}

func (r outlivedRoom) requireNothingStored(t *testing.T) {
	t.Helper()
	waitForLandedAppends(t, r.service, r.artifactID)
	if rows := storedRowsOf(t, r.database, r.artifactID, r.alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into a room that was open when the document was deleted, after the restore had committed", rows, r.artifactID)
	}
	testwait.Receive(t, "the close of the room that outlived the delete to begin", r.begun)
	waitForRefusedAppendClose(t, r.service)
	stored := storedMarkdown(t, r.database, r.artifactID)
	if strings.Contains(stored, refusedKeystrokeText) {
		t.Fatalf("the store renders %q, which holds the keystroke alice typed into a room that was open when the document was deleted", stored)
	}
	if !r.instance.deleteCloseStarted.Load() {
		t.Fatalf("the room instance that outlived the delete took no mark of the delete's refusal, so it started no close")
	}
	if r.service.instanceOf(r.service.srv.GetDoc(r.artifactID)) == r.instance {
		t.Fatalf("the room of %s still holds the instance that was open when the document was deleted: it serves an edit its stored history does not hold", r.artifactID)
	}
	requireEnds(t, r.alice, "the close of the room that outlived the delete left alice's browser on the room that took her keystroke")
	connectWithScope(t, r.serverURL, r.artifactID, "bob", "read-write", stored)
}

// A room instance that is open when its document is deleted stores nothing after the delete,
// whether or not the room has been closed for it by the time the document is restored. The room
// is closed after the delete commits, by the process that deleted the document once it has
// committed and by every process on the delete's announcement, and each close reads the mark
// again, so a restore that commits first leaves the room open (deleteCloses). Such a room can hold
// a keystroke its persistence has not appended yet, and the restore clears the mark the gate
// refuses it by: without a record of the delete the room's append, which reaches the gate after
// the restore committed, finds a live document and stores the keystroke a person typed into the
// document while it was deleted. Here alice's keystroke is held in the room's persistence
// (openRoomAcrossDelete), the restore commits, and the hold passes: nothing she typed is stored,
// and the instance closes, as it does when the gate refuses its append for the mark.
func TestARoomOpenAcrossADeleteStoresNothingAfterTheRestoreCommits(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	room.requireNothingStored(t)
}
=======

func TestTheCloseOfARefusedAppendTakesItsRoomWhenTheRestoreCommitsFirst(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	refusal.lift(t)

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("the room of %s still holds the instance whose append was refused for the delete, after the restore committed: it serves an edit its stored history does not hold", artifactID)
	}
	requireEnds(t, refusal.alice, "the close of the refused append left alice's browser on the room that took the edit the store refused")
	connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	if service.instanceOf(service.srv.GetDoc(artifactID)) == refusal.refused {
		t.Fatalf("bob's browser joined the room of %s whose append was refused, rather than a room loaded from the store", artifactID)
	}
}

func TestTheCloseOfARefusedAppendLeavesTheRoomLoadedAfterTheRestoreOpen(t *testing.T) {
	t.Parallel()
	refusal := parkRefusal(t, deletedDocumentRefusal)
	service, artifactID := refusal.service, refusal.artifactID
	service.documentRemoved(poolguard.WithTransactionTracking(context.Background()), artifactID)
	requireEnds(t, refusal.alice, "the delete's announcement left alice's browser on the deleted document's room")
	refusal.lift(t)
	bob := connectWithScope(t, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refusal.refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}

	refusal.let()
	waitForRefusedAppendClose(t, service)
	if held := service.instanceOf(service.srv.GetDoc(artifactID)); held != reloaded {
		t.Fatalf("the close of the refused append took the room of %s that bob loaded after the restore", artifactID)
	}
	requireRoomAnswers(t, bob, "the close of the refused append left bob on the room he loaded after the restore")
}

type outlivedRoom struct {
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	alice      *docstest.Peer
	instance   *roomInstance
	text       string
	begun      <-chan struct{}
}

const outlivedRoomHold = 3 * time.Second

func openRoomAcrossDelete(t *testing.T) outlivedRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	text := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", text)
	instance := service.instanceOf(service.srv.GetDoc(artifactID))
	if instance == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	begun := make(chan struct{})
	var begin sync.Once
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			begin.Do(func() { close(begun) })
		}
	}

	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := service.HoldRoomPersistence(artifactID, outlivedRoomHold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	typeOver(t, alice, "before", refusedKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	return outlivedRoom{database: database, service: service, serverURL: server.URL, artifactID: artifactID,
		alice: alice, instance: instance, text: text, begun: begun}
}

func (r outlivedRoom) requireHeldAcrossTheRestore(t *testing.T) {
	t.Helper()
	if !r.service.hasDurableAppend(r.artifactID) {
		t.Fatalf("alice's held append finished before the restore committed, so the restore met no queued keystroke and nothing here is tested")
	}
}

func (r outlivedRoom) requireNothingStored(t *testing.T) {
	t.Helper()
	waitForLandedAppends(t, r.service, r.artifactID)
	if rows := storedRowsOf(t, r.database, r.artifactID, r.alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into a room that was open when the document was deleted, after the restore had committed", rows, r.artifactID)
	}
	testwait.Receive(t, "the close of the room that outlived the delete to begin", r.begun)
	waitForRefusedAppendClose(t, r.service)
	stored := storedMarkdown(t, r.database, r.artifactID)
	if strings.Contains(stored, refusedKeystrokeText) {
		t.Fatalf("the store renders %q, which holds the keystroke alice typed into a room that was open when the document was deleted", stored)
	}
	if !r.instance.deleteCloseStarted.Load() {
		t.Fatalf("the room instance that outlived the delete took no mark of the delete's refusal, so it started no close")
	}
	if r.service.instanceOf(r.service.srv.GetDoc(r.artifactID)) == r.instance {
		t.Fatalf("the room of %s still holds the instance that was open when the document was deleted: it serves an edit its stored history does not hold", r.artifactID)
	}
	requireEnds(t, r.alice, "the close of the room that outlived the delete left alice's browser on the room that took her keystroke")
	connectWithScope(t, r.serverURL, r.artifactID, "bob", "read-write", stored)
}

func TestARoomOpenAcrossADeleteStoresNothingAfterTheRestoreCommits(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	room.requireNothingStored(t)
}
>>>>>>> theirs
