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
	"github.com/jackc/pgx/v5/pgxpool"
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

func TestTheCloseOfADeletedDocumentsRoomWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	connection := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	var closes atomic.Int64
	counted := service.srv.afterClose
	service.srv.afterClose = func(room string) {
		closes.Add(1)
		counted(room)
	}
	storetest.RequireWaitWithoutConnection(t, database, store.IssueOwner("DOC-1"), "the close of the room", func(ctx context.Context) error {
		return service.CloseDeletedRoom(poolguard.WithTransactionTracking(ctx), artifactID)
	})
	awaitServerClose(t, connection, "the browser of the deleted document's room")
	if service.srv.GetDoc(artifactID) != nil {
		t.Errorf("the room of %s is resident after its close", artifactID)
	}
	if closed := closes.Load(); closed != 1 {
		t.Errorf("the room closed %d times, want once", closed)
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
				and objid = (hashtext($1)::bigint & 4294967295)::oid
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

func TestACloseThatOutlivesItsLockLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := documentOfIssue(t, database, service, 1)
	closing := admitSocket(t, server.URL, artifactID, "the browser that holds the room when the delete commits")
	markDocumentDeleted(t, database, "DOC-1", artifactID)

	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	var park sync.Once
	unload := service.srv.OnUnloadDocument
	service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
		park.Do(func() {
			close(parked)
			<-release
		})
		unload(ctx, room)
	}
	closed := make(chan error, 1)
	go func() { closed <- service.CloseDeletedRoom(context.Background(), artifactID) }()
	testwait.Receive(t, "the close for the delete to have taken the room", parked)
	awaitServerClose(t, closing, "the browser of the deleted document's room")
	var ended int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where pg_terminate_backend(pid)) from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = ($2::bigint & 4294967295)::oid
			and objid = (hashtext($1)::bigint & 4294967295)::oid
	`, store.IssueOwner("DOC-1").LockKey(), int64(store.OwnerLockNamespace)).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("end the session that holds DOC-1's owner lock for the close: %d ended, %v", ended, err)
	}
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatalf("restore the document while the close goes on without its lock: %v", err)
	}
	opened := admitSocketAt(t, currentPageURL(t, database, server.URL, artifactID), "the browser that opens the restored document")

	let()
	if err := testwait.Receive(t, "the close for the delete to return", closed); err != nil {
		t.Fatalf("the close that outlived its lock: %v", err)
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
