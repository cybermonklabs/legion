package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type heldDeletedRoomPersistence struct {
	t        *testing.T
	started  chan struct{}
	release  chan struct{}
	onUnload bool
}

func (*heldDeletedRoomPersistence) LoadDoc(string) ([]byte, error) { return nil, nil }

func (p *heldDeletedRoomPersistence) StoreUpdate(string, []byte) error {
	if !p.onUnload {
		p.wait()
	}
	return nil
}

func (p *heldDeletedRoomPersistence) Compact(context.Context, string) error {
	if p.onUnload {
		p.wait()
	}
	return nil
}

func (p *heldDeletedRoomPersistence) wait() {
	close(p.started)
	if _, released := testwait.Within(p.release, 5*time.Second); !released {
		p.t.Error("the canceled-close fixture did not release the persistence worker within 5 seconds")
	}
}

func testCancelledDeletedRoomDrain(t *testing.T) {
	t.Run("before removal", func(t *testing.T) { checkCancelledDeletedRoomDrain(t, false) })
	t.Run("after removal", func(t *testing.T) { checkCancelledDeletedRoomDrain(t, true) })
}

func checkCancelledDeletedRoomDrain(t *testing.T, onUnload bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		adapter := &heldDeletedRoomPersistence{t: t, started: make(chan struct{}), release: make(chan struct{}), onUnload: onUnload}
		server := websocket.NewServerWithPersistence(adapter)
		service := &Service{srv: newRoomServer(server)}
		release := sync.OnceFunc(func() { close(adapter.release) })
		unloaded := make(chan string, 1)
		server.OnUnloadDocument = func(_ context.Context, name string) { unloaded <- name }
		defer func() {
			release()
			if err := server.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		const room = "deleting"
		err := server.Apply(t.Context(), room, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
			transact(func(tx *crdt.Transaction) { tx.GetMap("main").Set(tx, "entry", "typed") })
		})
		if err != nil {
			t.Fatalf("queue a room update for the provider: %v", err)
		}
		if !onUnload {
			if _, released := testwait.Within(adapter.started, 5*time.Second); !released {
				t.Fatal("the canceled-close fixture did not reach its persistence worker within 5 seconds")
			}
		}
		live := server.GetDoc(room)
		if live == nil {
			t.Fatal("the room is not resident")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		returned := make(chan error, 1)
		go func() { returned <- service.evictDeletedRoom(ctx, room, live) }()
		synctest.Wait()
		if onUnload {
			select {
			case <-adapter.started:
			default:
				t.Fatal("teardown did not reach the held compact on unload")
			}
		}
		if removed := server.GetDoc(room) == nil; removed != onUnload {
			t.Fatalf("room removed = %t, want %t at the blocked stage", removed, onUnload)
		}
		select {
		case err := <-returned:
			t.Fatalf("teardown did not wait for the held persistence worker: %v", err)
		default:
		}
		cancel()
		requireCancelledRoomTeardown(t, returned)
		if onUnload {
			release()
			synctest.Wait()
			select {
			case got := <-unloaded:
				if got != room {
					t.Errorf("unloaded %q, want %q", got, room)
				}
			default:
				t.Error("retired room did not unload after its persistence worker returned")
			}
		}
	})
}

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
	{name: "the pass after a LISTEN", close: func(t *testing.T, service *Service, _ string) {
		rereadRooms(t, service)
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
	for _, row := range deleteCloses {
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
					after = admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document")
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

func runRoomWork(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(context.Background()))
	stopped := make(chan struct{})
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the room work queue to stop", stopped)
	})
	go func() {
		defer close(stopped)
		service.roomReread.work.Run(ctx)
	}()
}

func runRoomReread(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(context.Background()))
	stopped := make(chan struct{})
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the reread loop to stop", stopped)
	})
	run := service.roomReread.start()
	go func() {
		defer close(stopped)
		run(ctx)
	}()
}

func requireCloseCode(t *testing.T, connection *gws.Conn, code int, within time.Duration, what string) {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("%s: set the socket's read deadline: %v", what, err)
	}
	for {
		_, _, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		if !gws.IsCloseError(err, code) {
			t.Fatalf("%s: the socket did not receive close code %d within %s: %v", what, code, within, err)
		}
		return
	}
}

func TestARemovalBlockedOnItsOwnerLockClosesTheSocketWhileOtherWorkQueues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	connection := admitSocketAt(t, countedSocketURL(server.URL, artifactID, "0"), "the browser that opens before the delete")
	requireRoomServes(t, connection, artifactID, "the browser that opens before the delete")
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock holder: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatalf("keep the owner lock holder idle: %v", err)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the deleted document's owner lock: %v", err)
	}
	runRoomWork(t, service)
	service.roomReread.roomRemoved(ctx, artifactID)
	testwait.Until(t, "the removal to wait on DOC-1's owner lock", func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatalf("read the close waiting behind the held owner lock: %v", err)
		}
		return waiting, waiting > 0
	})

	flood, stopFlood := context.WithCancel(ctx)
	flooding := make(chan struct{})
	go func() {
		defer close(flooding)
		pace := time.NewTicker(time.Millisecond)
		defer pace.Stop()
		for notice := 0; flood.Err() == nil; notice++ {
			service.roomReread.roomRemoved(flood, fmt.Sprintf("unrelated-room-%d", notice%64))
			select {
			case <-pace.C:
			case <-flood.Done():
			}
		}
	}()
	defer func() {
		stopFlood()
		testwait.Receive(t, "the flood of other removal notices to stop", flooding)
	}()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	requireCloseCode(t, connection, 4410, time.Second, "the removal freed from its owner lock while other notices queued")
}

func TestAPassOverLockedRemovalsLetsAFreedRoomCloseItsSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	openDeleted := func(number int) (*gws.Conn, store.Owner, string) {
		t.Helper()
		issue := fmt.Sprintf("DOC-%d", number)
		room := documentOfIssue(t, database, service, number)
		browser := "the browser of " + issue
		socket := admitSocketAt(t, countedSocketURL(server.URL, room, "0"), browser)
		requireRoomServes(t, socket, room, browser)
		markDocumentDeleted(t, database, issue, room)
		return socket, store.IssueOwner(issue), room
	}
	socket, freedOwner, _ := openDeleted(1)
	var lockedOwners [3]store.Owner
	var lockedRooms [3]string
	for i := range lockedOwners {
		_, lockedOwners[i], lockedRooms[i] = openDeleted(i + 2)
	}
	if rooms := service.residentLoadedRooms(); len(rooms) != 1+len(lockedOwners) {
		t.Fatalf("resident rooms before the pass = %v, want the freed room and %d locked rooms", rooms, len(lockedOwners))
	}

	ctx := testwait.Context(t)
	freedHolder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the freed room's owner lock holder: %v", err)
	}
	defer freedHolder.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, freedHolder); err != nil {
		t.Fatalf("keep the freed room's owner lock holder idle: %v", err)
	}
	if err := store.LockOwner(ctx, freedHolder, freedOwner); err != nil {
		t.Fatalf("hold the freed room's owner lock: %v", err)
	}
	lockedHolder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the locked rooms' owner lock holder: %v", err)
	}
	defer lockedHolder.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, lockedHolder); err != nil {
		t.Fatalf("keep the locked rooms' owner lock holder idle: %v", err)
	}
	if err := store.LockOwners(ctx, lockedHolder, lockedOwners[:]...); err != nil {
		t.Fatalf("hold every locked room's owner lock: %v", err)
	}

	runRoomWork(t, service)
	service.roomReread.pass(poolguard.ForConcurrentWorker(ctx))
	lockWaiters := func(holder pgx.Tx) func() (int, bool) {
		return func() (int, bool) {
			waiting, err := storetest.LockWaiters(ctx, holder)
			if err != nil {
				t.Fatalf("read the closes waiting behind the held owner locks: %v", err)
			}
			return waiting, waiting > 0
		}
	}
	testwait.Until(t, "the pass's close of the freed room to wait on its owner lock", lockWaiters(freedHolder))
	testwait.Until(t, "the pass's closes of the locked rooms to wait on their owner locks", lockWaiters(lockedHolder))
	if err := freedHolder.Rollback(ctx); err != nil {
		t.Fatalf("release the freed room's owner lock: %v", err)
	}
	requireCloseCode(t, socket, 4410, store.ServerTransactionBound+time.Second,
		"the freed room's socket while the other removed rooms stayed locked")
	for _, room := range lockedRooms {
		if service.srv.GetDoc(room) == nil {
			t.Fatalf("the room %s closed while its owner lock was held, so the freed room did not close on its own", room)
		}
	}
}

func TestATimedOutRereadRetriesWithoutAnotherNotice(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	room := documentOfIssue(t, database, service, 1)
	socket := admitSocketAt(t, countedSocketURL(server.URL, room, "0"), "the browser open over the missed delete notice")
	requireRoomServes(t, socket, room, "the browser open over the missed delete notice")
	markDocumentDeleted(t, database, "DOC-1", room)

	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the artifacts table lock holder: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatalf("keep the artifacts table lock holder idle: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table artifacts in access exclusive mode`); err != nil {
		t.Fatalf("hold the lock across the reread's read: %v", err)
	}
	runRoomReread(t, service)
	started := time.Now()
	service.Reread()
	rereadWaiting := func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where $1 = any(pg_blocking_pids(pid)) and wait_event_type = 'Lock' and position($2 in query) > 0
		`, holder.Conn().PgConn().PID(), currentRoomsStatement).Scan(&waiting); err != nil {
			t.Fatalf("read the reread waiting on the table lock: %v", err)
		}
		return waiting, waiting > 0
	}
	testwait.Until(t, "the reread's read to wait on the artifacts table", rereadWaiting)
	testwait.Until(t, "the reread's read to end at its bound while the table stays locked", func() (int, bool) {
		waiting, _ := rereadWaiting()
		return waiting, waiting == 0
	})
	if took := time.Since(started); took > store.ServerTransactionBound+1500*time.Millisecond {
		t.Fatalf("the reread's read held its transaction for %s behind the table lock, want at most %s", took, store.ServerTransactionBound)
	}
	if service.srv.GetDoc(room) == nil {
		t.Fatal("the room closed while its reread could not read, so this test proves nothing")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the artifacts table lock after the first reread timed out: %v", err)
	}
	requireCloseCode(t, socket, 4410, roomRereadInterval+3*time.Second,
		"without another notice or reconnect, the next reread of the timed-out one")
}

func TestACutDeleteCloseDoesNotOutliveARestore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for number, row := range []struct {
		name   string
		reread func(t *testing.T, service *Service)
	}{
		{name: "the next pass heals the room of a process that did not restore", reread: func(t *testing.T, service *Service) {
			rereadRooms(t, service)
		}},
		{name: "the restoring process heals its own room at once", reread: func(t *testing.T, service *Service) {
			runRoomReread(t, service)
			service.Reread()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := number + 1
			issueKey := fmt.Sprintf("DOC-%d", issue)
			service, server := newTestServiceInstance(t, database)
			artifactID := documentOfIssue(t, database, service, issue)
			across := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
			requireRoomServes(t, across, artifactID, "the browser that holds the room when the delete commits")
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatalf("no room of %s is resident", artifactID)
			}
			instance := service.instanceOf(live)
			if instance == nil {
				t.Fatalf("the room of %s has no instance", artifactID)
			}
			markDocumentDeleted(t, database, issueKey, artifactID)
			instance.closeSocketsForDelete(false)
			awaitServerClose(t, across, "the browser of the room whose close was cut before its eviction")
			if !instance.markedDeleted() {
				t.Fatal("the cut close did not mark its room instance, so this test proves nothing")
			}
			if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
				t.Fatal(err)
			}
			if service.srv.GetDoc(artifactID) != live {
				t.Fatal("the cut close's room left before the restore, so this test proves nothing")
			}
			refused := admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document before a reread")
			awaitServerClose(t, refused, "the browser that joined the marked room of the restored document")

			started := time.Now()
			row.reread(t, service)
			testwait.Until(t, "the marked room of the restored document to leave", func() (bool, bool) {
				gone := service.srv.GetDoc(artifactID) != live
				return gone, gone
			})
			if took := time.Since(started); took >= roomRereadInterval {
				t.Fatalf("the marked room left %s after the reread began, want well inside one %s interval", took, roomRereadInterval)
			}
			opened := admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document after the reread")
			requireRoomServes(t, opened, artifactID, "the browser that opened the restored document after the reread")
		})
	}
}

func TestARestoreWaitsForTheCloseOfItsDeletedDocumentsRoom(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	}))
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
	waiters := func() int {
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (pg_catalog.hashtext($1::pg_catalog.text)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read the waiters on DOC-1's owner lock: %v", err)
		}
		return waiting
	}
	testwait.Until(t, "the restore to wait on DOC-1's owner lock, which the close holds", func() (int, bool) {
		select {
		case err := <-restored:
			t.Fatalf("the restore returned (%v) while the close for the delete was still closing the room: the close let go of the owner's lock it read the mark under", err)
		default:
		}
		waiting := waiters()
		return waiting, waiting > 0
	})
	testwait.Quiet(t, "the restore", restored, 3*bound, "the close sits idle for that long with the owner's lock, past the limit of its session")
	if waiting := waiters(); waiting != 1 {
		t.Fatalf("%d transactions wait on DOC-1's owner lock after the close sat idle past the limit of its session, want the restore alone", waiting)
	}
	refused, response, err := documentDialer(t).Dial(countedSocketURL(server.URL, artifactID, "1"), http.Header{"X-Dispatch-User": []string{"alice"}})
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
	requireRoomServes(t, admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document"), artifactID,
		"the browser that opened the restored document")
}

func TestAnExpiredDeleteCloseCannotEvictTheRoomLoadedAfterRestore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	oldPeer := admitSocketAt(t, countedSocketURL(server.URL, artifactID, "0"), "the browser that opens before the delete")
	requireRoomServes(t, oldPeer, artifactID, "the browser that opens before the delete")
	oldDoc := service.srv.GetDoc(artifactID)
	if oldDoc == nil {
		t.Fatalf("the browser opened %s but no room is resident", artifactID)
	}
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var park sync.Once
	removeAwareness := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		removeAwareness(room)
		if room == artifactID {
			park.Do(func() {
				close(parked)
				if _, released := testwait.Within(release, 10*time.Second); !released {
					t.Error("the expired-close fixture did not release its old room within 10 seconds")
				}
			})
		}
	}
	ctx := testwait.Context(t)
	closeCtx, cancel := context.WithCancel(poolguard.WithTransactionTracking(ctx))
	defer cancel()
	closed := make(chan struct{})
	var closeErr error
	testcleanup.Add(t, func() {
		let()
		testwait.Receive(t, "the close for the delete to return", closed)
	})
	started := time.Now()
	go func() {
		defer close(closed)
		closeErr = service.CloseDeletedRoom(closeCtx, artifactID)
	}()
	select {
	case <-parked:
	case <-closed:
		t.Fatalf("the delete close returned before reaching the room close: %v", closeErr)
	case <-ctx.Done():
		t.Fatalf("the delete close did not reach the room close: %v", ctx.Err())
	}
	if err := awaitServerClose(t, oldPeer, "the browser that opened before the delete"); !gws.IsCloseError(err, 4410) {
		t.Fatalf("the old socket ended with %v, want the document deleted close code 4410", err)
	}
	owner := store.IssueOwner("DOC-1")
	var ended bool
	if err := database.Pool.QueryRow(ctx, `
		select pg_terminate_backend(l.pid, 1000)
		from pg_locks l join pg_stat_activity a using (pid)
		where a.datname = current_database() and a.xact_start is not null and l.locktype = 'advisory'
		  and l.classid::bigint = $1 and l.objid::bigint = (hashtext($2::text)::bigint & 4294967295)
		  and l.objsubid = 2 and l.granted and l.mode = 'ExclusiveLock'
	`, store.OwnerLockNamespace, owner.LockKey()).Scan(&ended); err != nil || !ended {
		t.Fatalf("expire the parked close's owner transaction without canceling the close call: ended=%v err=%v", ended, err)
	}
	if err := restoreDocument(ctx, database, "DOC-1", artifactID); err != nil {
		t.Fatalf("restore %s while the expired close is parked: %v", artifactID, err)
	}

	ygo := service.srv.Server
	if err := ygo.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if doc != oldDoc {
			t.Fatalf("before replacement, the room holds %p, want the old document %p", doc, oldDoc)
		}
		if err := ygo.CloseRoomWithin(artifactID, oldDoc, true); err != nil {
			t.Fatalf("remove the old room of %s: %v", artifactID, err)
		}
	}); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("access the old room of %s to remove it: %v", artifactID, err)
	}
	freshPeer := admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens after the restore")
	freshDoc := service.srv.GetDoc(artifactID)
	if freshDoc == nil || freshDoc == oldDoc {
		t.Fatalf("the restored socket opened room %p, want a new room distinct from %p", freshDoc, oldDoc)
	}

	if elapsed := time.Since(started); elapsed >= 4500*time.Millisecond {
		t.Fatalf("setup took %s; the parked close must still be within its five-second limit", elapsed)
	}
	let()
	testwait.Receive(t, "the expired delete close to return", closed)
	if got := service.srv.GetDoc(artifactID); got != freshDoc {
		t.Errorf("the expired delete close evicted the restored room: got %p, want %p", got, freshDoc)
	}
	requireRoomServes(t, freshPeer, artifactID, "the browser that opened after the restore and the expired delete close returned")
}

func TestACloseThatOutlivesItsLockLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	closing := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
	oldDoc := service.srv.GetDoc(artifactID)
	if oldDoc == nil {
		t.Fatalf("the browser opened %s but no room is resident", artifactID)
	}
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	ctx := testwait.Context(t)
	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var park sync.Once
	unload := service.srv.OnUnloadDocument
	service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
		if room == artifactID {
			park.Do(func() {
				close(parked)
				if _, released := testwait.Within(release, 10*time.Second); !released {
					t.Error("the unload fixture did not release its old room within 10 seconds")
				}
			})
		}
		unload(ctx, room)
	}
	closed := make(chan error, 1)
	testcleanup.Add(t, func() {
		let()
		testwait.ReceiveInCleanup(t, "the close for the delete to return", closed)
	})
	go func() {
		defer close(closed)
		closed <- service.CloseDeletedRoom(poolguard.WithTransactionTracking(ctx), artifactID)
	}()
	testwait.Receive(t, "the close for the delete to have taken the room", parked)
	if got := service.srv.GetDoc(artifactID); got != nil {
		t.Fatalf("the old unload is parked but room %p is still resident", got)
	}
	awaitServerClose(t, closing, "the browser of the deleted document's room")
	var ended int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where pg_terminate_backend(pid, 1000)) from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2 and mode = 'ExclusiveLock'
			and database = (select oid from pg_database where datname = current_database())
			and classid = ($2::bigint & 4294967295)::oid
			and objid = (hashtext($1)::bigint & 4294967295)::oid
	`, store.IssueOwner("DOC-1").LockKey(), int64(store.OwnerLockNamespace)).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("end the session that holds DOC-1's owner lock for the close: %d ended, %v", ended, err)
	}
	if err := restoreDocument(ctx, database, "DOC-1", artifactID); err != nil {
		t.Fatalf("restore the document while the close goes on without its lock: %v", err)
	}
	opened := admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document")
	freshDoc := service.srv.GetDoc(artifactID)
	if freshDoc == nil || freshDoc == oldDoc {
		t.Fatalf("the restored socket opened room %p, want a room distinct from %p", freshDoc, oldDoc)
	}

	let()
	if err := testwait.Receive(t, "the close for the delete to return", closed); err != nil {
		t.Errorf("the close that outlived its lock: %v", err)
	}
	if got := service.srv.GetDoc(artifactID); got != freshDoc {
		t.Errorf("after the old unload, the resident room is %p, want %p", got, freshDoc)
	}
	requireRoomServes(t, opened, artifactID, "the browser that opened the restored document")
}

type stateRefusal struct {
	name         string
	refuse, lift func(t *testing.T, database *store.Store, artifactID string)
	closeKind    uint32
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
		closeKind: appendCloseDelete,
	}
	closedIssueRefusal = stateRefusal{
		name: "a closed issue, reopened",
		refuse: func(t *testing.T, database *store.Store, _ string) {
			writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
		},
		lift: func(t *testing.T, database *store.Store, _ string) {
			writeIssueClosed(t, database, "DOC-1", false)
		},
		closeKind: appendCloseIssue,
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
