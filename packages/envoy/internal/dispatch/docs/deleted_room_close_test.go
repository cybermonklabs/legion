package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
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
	<-p.release
}

func testCancelledDeletedRoomDrain(t *testing.T) {
	t.Run("before removal", func(t *testing.T) { checkCancelledDeletedRoomDrain(t, false) })
	t.Run("after removal", func(t *testing.T) { checkCancelledDeletedRoomDrain(t, true) })
}

func checkCancelledDeletedRoomDrain(t *testing.T, onUnload bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		adapter := &heldDeletedRoomPersistence{started: make(chan struct{}), release: make(chan struct{}), onUnload: onUnload}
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
			<-adapter.started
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
		runRemovalSweepForTest(t, service, poolguard.WithTransactionTracking(context.Background()))
	}},
}

func roomRemovalTestLane(t *testing.T, service *Service) (*roomSyncLane, func(context.Context, string)) {
	t.Helper()
	for _, handler := range newRoomSync(service).handlers() {
		for _, channel := range handler.channels {
			if channel.name == documentRemovedChannel {
				if channel.notified == nil || handler.connected == nil || handler.nextWake == nil || handler.woke == nil {
					t.Fatal("the document removal handler is missing a notice, reconnect, or retry callback")
				}
				lane := newRoomSyncLane(handler)
				if handler.attach != nil {
					handler.attach(lane)
				}
				return lane, channel.notified
			}
		}
	}
	t.Fatal("no handler is registered for document removals")
	return nil, nil
}

func runRemovalSweepForTest(t *testing.T, service *Service, ctx context.Context) {
	t.Helper()
	lane, _ := roomRemovalTestLane(t, service)
	lane.handler.connected(ctx)
	for work := lane.pop(); work != nil; work = lane.pop() {
		work(ctx)
	}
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

func TestADueRemovalRetryClosesTheSocketWhileNoticesStayQueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	connection := admitSocketAt(t, countedSocketURL(server.URL, artifactID, "0"), "the browser that opens before the delete")
	requireRoomServes(t, connection, artifactID, "the browser that opens before the delete")
	live := service.srv.GetDoc(artifactID)
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the deleted document's owner lock: %v", err)
	}

	removals := removedRoomCloser{service: service}
	removals.notified(poolguard.ForConcurrentWorker(ctx), artifactID)
	retry, ok := removals.pending[artifactID]
	if !ok || live == nil || retry.doc.Value() != live {
		t.Fatal("the blocked removal did not schedule a retry for the live room")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock before the retry: %v", err)
	}

	lane := newRoomSyncLane(roomSyncHandler{nextWake: removals.wakeIn, woke: removals.woke})
	due := make(chan time.Time, 1)
	lane.push(func(context.Context) {
		// Skip the capped backoff while other notices are already queued.
		retry.delay = 30 * time.Second
		retry.due = time.Now()
		removals.pending[artifactID] = retry
		due <- retry.due
	})
	pace := time.NewTicker(time.Millisecond)
	defer pace.Stop()
	var notice func(context.Context)
	notice = func(ctx context.Context) {
		lane.push(notice)
		removals.notified(ctx, "unrelated-room")
		select {
		case <-pace.C:
		case <-ctx.Done():
		}
	}
	lane.push(notice)
	lane.push(notice)

	laneCtx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	stopped := make(chan struct{})
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the removal lane to stop", stopped)
	})
	go func() {
		defer close(stopped)
		lane.run(laneCtx)
	}()

	const slack = time.Second
	deadline := testwait.Receive(t, "the removal retry to become due", due).Add(slack)
	if err := connection.SetReadDeadline(deadline); err != nil {
		t.Fatalf("set the socket's deadline for the removal retry: %v", err)
	}
	for {
		_, _, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		if !gws.IsCloseError(err, 4410) {
			t.Fatalf("the due removal retry did not send close code 4410 within %s while notices stayed queued: %v", slack, err)
		}
		break
	}
}

func TestAReconnectRemovalSweepLetsADueRetryCloseItsSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	openDeleted := func(number int) (string, *gws.Conn, store.Owner) {
		t.Helper()
		issue := fmt.Sprintf("DOC-%d", number)
		room := documentOfIssue(t, database, service, number)
		browser := "the browser of " + issue
		socket := admitSocketAt(t, countedSocketURL(server.URL, room, "0"), browser)
		requireRoomServes(t, socket, room, browser)
		markDocumentDeleted(t, database, issue, room)
		return room, socket, store.IssueOwner(issue)
	}
	retryRoom, socket, retryOwner := openDeleted(1)
	var sweepOwners [3]store.Owner
	for i := range sweepOwners {
		_, _, sweepOwners[i] = openDeleted(i + 2)
	}
	if rooms := service.residentLoadedRooms(); len(rooms) != 1+len(sweepOwners) {
		t.Fatalf("resident rooms before the reconnect = %v, want the retry room and %d sweep rooms", rooms, len(sweepOwners))
	}

	ctx := testwait.Context(t)
	retryHolder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retry room's owner lock holder: %v", err)
	}
	defer retryHolder.Rollback(context.Background())
	if err := store.LockOwner(ctx, retryHolder, retryOwner); err != nil {
		t.Fatalf("hold the retry room's owner lock: %v", err)
	}
	sweepHolder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the sweep rooms' owner lock holder: %v", err)
	}
	defer sweepHolder.Rollback(context.Background())
	if err := store.LockOwners(ctx, sweepHolder, sweepOwners[:]...); err != nil {
		t.Fatalf("hold every sweep room's owner lock: %v", err)
	}

	lane, notify := roomRemovalTestLane(t, service)
	handler := lane.handler
	// Put the reconnect behind the initial notice before the retry is scheduled.
	retryDue := make(chan time.Time, 1)
	lane.push(func(ctx context.Context) {
		notify(ctx, retryRoom)
		var due time.Time
		now := time.Now()
		if wait := handler.nextWake(); wait > 0 {
			due = now.Add(wait)
		}
		retryDue <- due
	})
	lane.push(handler.connected)

	laneCtx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	stopped := make(chan struct{})
	testcleanup.Add(t, func() {
		testwait.ReceiveInCleanup(t, "the removal lane to stop", stopped)
	})
	go func() {
		defer close(stopped)
		lane.run(laneCtx)
	}()

	lockWaiters := func(ctx context.Context, holder pgx.Tx) (int, bool) {
		t.Helper()
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatalf("read the close attempts waiting behind the held owner locks: %v", err)
		}
		return waiting, waiting > 0
	}
	testwait.UntilBeforeAnswer(t, "the removal notice to wait on DOC-1's owner lock", "the removal notice", retryDue,
		func() (int, bool) { return lockWaiters(ctx, retryHolder) })
	due := testwait.Receive(t, "the blocked notice to schedule its retry", retryDue)
	if due.IsZero() {
		t.Fatal("the blocked removal notice did not schedule a future retry")
	}

	const slack = time.Second
	sweepWait, stopWaiting := context.WithDeadline(ctx, due.Add(slack))
	defer stopWaiting()
	testwait.Until(t, "the reconnect sweep to block on its first held owner lock",
		func() (int, bool) { return lockWaiters(sweepWait, sweepHolder) })
	lane.push(func(ctx context.Context) { notify(ctx, "unrelated-room") })
	// Only the retry's owner becomes available. The blocked sweep has to yield
	// between room closes, regardless of the order in which it found them.
	if err := retryHolder.Rollback(ctx); err != nil {
		t.Fatalf("release the retry room's owner lock: %v", err)
	}

	budget := store.ServerTransactionBound + slack
	if err := socket.SetReadDeadline(due.Add(budget)); err != nil {
		t.Fatalf("set the retry socket's read deadline: %v", err)
	}
	for {
		_, _, err := socket.ReadMessage()
		if err == nil {
			continue
		}
		if !gws.IsCloseError(err, 4410) {
			t.Fatalf("the retry socket did not receive close code 4410 within %s of the retry becoming due while the sweep owners stayed locked: %v", budget, err)
		}
		break
	}
}

func TestATimedOutReconnectReadRetriesWithoutAnotherNotice(t *testing.T) {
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
	if _, err := holder.Exec(ctx, `lock table artifacts in access exclusive mode`); err != nil {
		t.Fatalf("hold the lock across the reconnect's census: %v", err)
	}
	lane, _ := roomRemovalTestLane(t, service)
	later := make(chan struct{})
	lane.push(lane.handler.connected)
	lane.push(func(context.Context) { close(later) })
	laneCtx, cancel := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	stopped := make(chan struct{})
	testcleanup.Add(t, func() { testwait.ReceiveInCleanup(t, "the removal lane to stop", stopped) })
	started := time.Now()
	go func() {
		defer close(stopped)
		lane.run(laneCtx)
	}()

	testwait.UntilBeforeAnswer(t, "the reconnect census to wait on the artifacts table", "the queued callback", later, func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where $1 = any(pg_blocking_pids(pid)) and wait_event_type = 'Lock'
			  and query like '%a.id = any%' and query like '%artifact_retirements%'
		`, holder.Conn().PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatalf("read the reconnect census waiting on the table lock: %v", err)
		}
		return waiting, waiting > 0
	})
	if _, ok := testwait.Within(later, time.Until(started.Add(6500*time.Millisecond))); !ok {
		t.Fatal("the queued callback could not run while the census was blocked past its bound")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the artifacts table lock after the first census timed out: %v", err)
	}
	const retryWindow = 3 * time.Second
	if err := socket.SetReadDeadline(time.Now().Add(retryWindow)); err != nil {
		t.Fatalf("set the reconnect retry's socket deadline: %v", err)
	}
	for {
		_, _, err := socket.ReadMessage()
		if err == nil {
			continue
		}
		if !gws.IsCloseError(err, 4410) {
			t.Fatalf("without another notice or reconnect, the timed-out census did not retry and close the room within %s: %v", retryWindow, err)
		}
		break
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
				<-release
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

	// Bypass the parked Dispatch close gate. CloseRoomWithin requires its own Apply.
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
	if refused.refusedAppendClose.Load() != refusal.closeKind {
		t.Fatalf("the close that parked is not the refusal's of %s: the instance alice typed into took no mark of it", refusal.name)
	}
	return parkedRefusal{refusal: refusal, database: database, service: service, serverURL: server.URL,
		artifactID: artifactID, alice: alice, refused: refused, let: let, begun: parked}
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
	connectCurrentPage(t, refusal.database, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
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
	bob := connectCurrentPage(t, refusal.database, refusal.serverURL, artifactID, "bob", "read-write", "before\n")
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
	if r.instance.refusedAppendClose.Load() != appendCloseDelete {
		t.Fatalf("the room instance that outlived the delete took no mark of the delete's refusal, so it started no close")
	}
	if r.service.instanceOf(r.service.srv.GetDoc(r.artifactID)) == r.instance {
		t.Fatalf("the room of %s still holds the instance that was open when the document was deleted: it serves an edit its stored history does not hold", r.artifactID)
	}
	requireEnds(t, r.alice, "the close of the room that outlived the delete left alice's browser on the room that took her keystroke")
	connectCurrentPage(t, r.database, r.serverURL, r.artifactID, "bob", "read-write", stored)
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
