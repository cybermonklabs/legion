package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// (LockDocumentRoom), then the mark and the one it adds to the document's count of deletes. It
// announces nothing and closes nothing, so every close the delete owes is the test's to make, as
// late as it likes.
func markDocumentDeleted(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	if err := deleteDocument(context.Background(), database, issueKey, artifactID); err != nil {
		t.Fatal(err)
	}
}

// deleteDocument is markDocumentDeleted's writes, answering rather than failing the test, so a
// hook that runs on a goroutine of the server's can commit a delete too.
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
	if err := restoreDocumentIn(ctx, tx, issueKey, artifactID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// restoreDocumentIn is restoreDocument's statements in tx, a transaction the caller commits: the
// restore's own writes follow them in it (api.restoreArtifact).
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
// process whose listener was redialing. That browser loaded a room of the restored document. Such
// a close reads the document live and closes nothing: the room the name holds stays, and it still
// serves every browser in it. A close that took whatever room the name held dropped those
// browsers, with every update their room had not stored yet. The room a browser kept open across
// the delete and its restore stays too, with the browser in it, though no browser joins it: its
// instance is behind the document's count of deletes, and the next socket to reach it closes it
// (admitDeleteFence).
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

// stateRefusal is one of the two refusals of a browser's append the gate makes for the state of
// its document, with what lifts it again: the delete's (ErrDocumentDeleted), which the restore
// lifts, and a closed issue's (ErrIssueClosed), which the reopen lifts. Each commits on the
// database alone and sends no notification, so a test that runs no room sync decides when the
// service hears of it.
type stateRefusal struct {
	name string
	// refuse commits what makes the gate refuse the room's next browser update, and lift what
	// makes it admit one again.
	refuse, lift func(t *testing.T, database *store.Store, artifactID string)
	// started is the mark the first refusal of an instance's update takes, the one that alone
	// starts the room's close (deleteCloseStarted, issueCloseStarted).
	started func(*roomInstance) *atomic.Bool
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
	// The issue closes far enough back that the gate judges the keystroke by its age alone:
	// inside the margin it stores a browser's update whatever its age (observedBeforeClose).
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

// refusedKeystrokeText is what alice's refused keystroke types over the document's text
// (parkRefusal).
const refusedKeystrokeText = "typed while refused"

// parkedRefusal is a room whose browser append the gate refused, with the close that refusal
// started parked (parkRefusal).
type parkedRefusal struct {
	refusal    stateRefusal
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	// alice is the browser that typed the keystroke whose append was refused, and refused the
	// room instance that took it.
	alice   *docstest.Peer
	refused *roomInstance
	// let lets the parked close go.
	let func()
	// begun is closed once the close the refusal started has begun: its goroutine is registered
	// with evictWG and has reached beforeRefusedAppendClose. The close of parkRefusal is parked in
	// that hook, so it has; the close of holdRefusal begins only once let has let the worker's
	// append return.
	begun <-chan struct{}
}

// parkRefusal opens a document of issue DOC-1 in alice's browser, commits refusal's refuse and
// types over the document's text there: the room takes the keystroke, and the gate refuses its
// append, so the room holds an edit its stored history does not. The close that refusal starts
// (refuseDeletedDocumentAppend, refuseClosedIssueAppend) is parked before it runs
// (parkRefusedAppendClose) until the test calls let, which a cleanup calls too, registered after
// the service's shutdown and so run before it, so a row that fails while the close is parked
// leaves no shutdown waiting on it. The service runs the test hooks, so a row can hold its room's
// appends (HoldRoomPersistence).
func parkRefusal(t *testing.T, refusal stateRefusal) parkedRefusal {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	parked, release := parkRefusedAppendClose(service)
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)

	refusal.refuse(t, database, artifactID)
	typeOver(t, alice, "before", refusedKeystrokeText)
	awaitRefusedAppendCloseParked(t, parked)
	if !refusal.started(refused).Load() {
		t.Fatalf("the close that parked is not the refusal's of %s: the instance alice typed into took no mark of it", refusal.name)
	}
	return parkedRefusal{refusal: refusal, database: database, service: service, serverURL: server.URL,
		artifactID: artifactID, alice: alice, refused: refused, let: let, begun: parked}
}

// lift commits what lifts the refusal (the restore, the reopen).
func (r parkedRefusal) lift(t *testing.T) {
	t.Helper()
	r.refusal.lift(t, r.database, r.artifactID)
}

// waitForClose waits, once let has been called, for the close the refusal started to have run
// (waitForRefusedAppendClose). It waits for the close to have begun first (begun): the service
// registers the close with evictWG on the goroutine that took the refusal, and sync.WaitGroup
// requires an Add that raises the group from zero to happen before a Wait. A Wait that begins
// while the worker's append is still returning from let races that Add, which the race detector
// reports, whichever of the two runs first.
func (r parkedRefusal) waitForClose(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the close the refusal started to begin", r.begun)
	waitForRefusedAppendClose(t, r.service)
}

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
	service.documentRemoved(store.WithTransactionTracking(context.Background()), artifactID)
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

// outlivedRoom is a room that stays open across the delete of its document: a browser of issue
// DOC-1's document holds it when the delete commits, the delete's closes have not run, and the
// browser types a keystroke the room's persistence holds before it appends it
// (HoldRoomPersistence), so the keystroke is in the room's queue when a restore commits. The
// room's instance was loaded before the delete, so the document's count of deletes is above the
// one it recorded (roomCursor.deletes), and the gate refuses every run of it whatever the
// document's mark reads.
type outlivedRoom struct {
	database   *store.Store
	service    *Service
	serverURL  string
	artifactID string
	// alice is the browser that holds the room and typed the keystroke the delete had not seen
	// stored; instance is the room instance she types into.
	alice    *docstest.Peer
	instance *roomInstance
	// text is the document's stored text when the delete committed.
	text string
	// begun is closed once the close the gate's refusal of the instance starts has begun
	// (beforeRefusedAppendClose).
	begun <-chan struct{}
}

// outlivedRoomHold is how long the room's appends are held: long enough for a restore to commit
// while alice's keystroke waits, which the rows check once it has.
const outlivedRoomHold = 3 * time.Second

// openRoomAcrossDelete opens a document of issue DOC-1 in alice's browser, commits the delete
// with none of its closes (markDocumentDeleted), holds the room's persistence and has alice type
// over the document's first paragraph, and returns once her keystroke is handed to the room's
// persistence and held there. asks seeds an ask block into the document, indexed and written
// into it with the fleet serving two builds, so a restore has an ask state to write
// (WriteDocumentAskStates).
func openRoomAcrossDelete(t *testing.T, asks bool) outlivedRoom {
	t.Helper()
	database := storetest.Open(t)
	seed, first := "before", "before"
	if asks {
		serveTwoBuilds(t, database)
		seed, first = "Context\n\n"+regionBlock, "Context"
	}
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, seed)
	if asks {
		settleCurrentGeneration(t, service, artifactID)
	}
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
	typeOver(t, alice, first, refusedKeystrokeText)
	testwait.Until(t, "alice's keystroke to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	return outlivedRoom{database: database, service: service, serverURL: server.URL, artifactID: artifactID,
		alice: alice, instance: instance, text: text, begun: begun}
}

// requireHeldAcrossTheRestore fails unless alice's keystroke is still held in the room's
// persistence, so a restore the row committed before this call was committed while the keystroke
// waited for its append.
func (r outlivedRoom) requireHeldAcrossTheRestore(t *testing.T) {
	t.Helper()
	if !r.service.hasDurableAppend(r.artifactID) {
		t.Fatalf("alice's held append finished before the restore committed, so the restore met no queued keystroke and nothing here is tested")
	}
}

// requireNothingStored waits for the room's held append to reach the gate and fails unless
// nothing alice typed is stored, in an update or in the document's text, then waits for the close
// the refusal starts to have run and fails unless the instance she typed into is closed, her
// socket is ended, and a browser that opens the document next loads the stored text.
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
	room := openRoomAcrossDelete(t, false)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)

	room.requireNothingStored(t)
}

// writeAskRowIn writes ask's state and resolution into its row in tx, as the restore route changes
// the rows of the asks its delete withdrew (api.restoreDocumentAsks) in the transaction that
// writes their blocks (WriteDocumentAskStates). A test that writes an ask's state into the
// document's block without it leaves the row and the block disagreeing, and the next settlement of
// the document, which keeps each block in step with its ask's row, writes the row's state back
// into the block: a settlement the departure of the room's last browser arms runs on its own
// schedule, so a row that read the document after the restore would read it before or after that
// write.
func writeAskRowIn(ctx context.Context, tx pgx.Tx, ask model.Ask) error {
	resolution, err := json.Marshal(ask.Resolution)
	if err != nil {
		return fmt.Errorf("encode the resolution of the ask %s: %w", ask.ID, err)
	}
	if _, err := tx.Exec(ctx, `update asks set state = $2, resolution = $3 where id = $1`, ask.ID, ask.State, resolution); err != nil {
		return fmt.Errorf("write the row of the ask %s: %w", ask.ID, err)
	}
	return nil
}

// restoreInRouteOrder commits the restore as api.restoreArtifact orders it, with the write into
// the document that route makes (WriteDocumentAskStates): the owner's lock, the clear of the mark
// queued on the transaction's write phase, so that it runs at the commit and the row still reads
// deleted until then, the ask's row, and then the ask's state written through the document's room.
// It answers rather than failing the test, as restoreDocument does.
func restoreInRouteOrder(service *Service, issueKey, artifactID string, ask model.Ask, restorer model.Actor) error {
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the restore of %s: %w", artifactID, err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return fmt.Errorf("take %s's owner lock for the restore: %w", issueKey, err)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`, artifactID)
		return nil
	}); err != nil {
		return fmt.Errorf("queue the clear of the mark of %s: %w", artifactID, err)
	}
	if err := writeAskRowIn(ctx, tx, ask); err != nil {
		return err
	}
	if err := service.WriteDocumentAskStates(joined, artifactID, []model.Ask{ask}, restorer); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// The restore of a document whose room stayed open across the delete writes the document's ask
// states through that room (WriteDocumentAskStates), and queues the clear of the mark on its
// write phase ahead of them, so the document still reads deleted when the write reads it
// (api.restoreArtifact). A write that forks the room warm stores the room's queued updates ahead
// of its own, and the gate refuses that flush for the room's keystroke, which would answer the
// restore 500. The room is behind the document's count of deletes, so the write forks the stored
// document instead and stores nothing of the room: the restore answers, writes the ask's state,
// and nothing alice typed after the delete is stored once the hold has passed.
func TestARestoreInItsOwnOrderDoesNotFailOnARoomOpenAcrossTheDelete(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t, true)
	region := blockAskOn(t, room.service, room.artifactID, "region")

	restorer := model.Actor{Kind: "user", ID: "alice"}
	if err := restoreInRouteOrder(room.service, "DOC-1", room.artifactID, withdrawnAsk(region, restorer), restorer); err != nil {
		t.Fatalf("restore the document, writing its ask states through a room that was open across the delete: %v", err)
	}
	room.requireHeldAcrossTheRestore(t)

	stored := storedMarkdown(t, room.database, room.artifactID)
	if !strings.Contains(stored, `state="resolved"`) {
		t.Fatalf("the store renders %q, without the withdrawn ask's state, so the restore wrote nothing and nothing here is tested", stored)
	}
	text, _, _ := strings.Cut(stored, ":::ask")
	want, _, _ := strings.Cut(room.text, ":::ask")
	if text != want {
		t.Fatalf("the store renders %q before the ask's block, want %q, the text at the delete", text, want)
	}
	room.requireNothingStored(t)
}
