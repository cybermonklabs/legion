//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARemovedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	removingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	wire := docstest.NewSignalWire()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: removingClock, Rooms: wire})
	removing, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	apitest.RunDocumentRoomSync(t, database, removing)
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Identity: apitest.HeaderIdentity(secondStore), Clock: holdingClock, Rooms: wire})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	apitest.RunDocumentRoomSync(t, secondStore, holding)
	wire.AwaitReceiver(t, holding.ProcessID())

	issue := apitest.CreateInteractionIssue(t, handler, "ROOM", "A document two processes hold", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Room notes")

	var versions int
	var written string
	if err := database.Pool.QueryRow(ctx, `
		select count(*)::int, coalesce(string_agg(coalesce(markdown, ''), ''), '')
		from artifact_versions where artifact_id = $1::uuid
	`, document.ID).Scan(&versions, &written); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 1 || written != "" {
		t.Fatalf("the document holds %d versions carrying %q; want the one empty version typing a title makes", versions, written)
	}

	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := apitest.DialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the removing process", service: removing, clock: removingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if text, err := process.service.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("%s reads the live document as %q, %v; want the empty document it was made as", process.what, text, err)
		}
		apitest.AwaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the removal must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}

	apitest.RemovedDocument(t, handler, document.ID)

	testwait.Until(t, fmt.Sprintf("the second process to close its room of the removed document %s, whose next append "+
		"meets a foreign key that no longer resolves (the rooms it holds)", document.ID), func() ([]string, bool) {
		rooms := holding.ResidentRooms()
		return rooms, !slices.Contains(rooms, document.ID)
	})
	if rooms := removing.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the removing process still holds the room of %s: %v", document.ID, rooms)
	}
	apitest.WaitForDocumentConnectionClose(t, connection)
	apitest.SettleArmed(t, "the settlements the two processes had armed at the removal to run", removingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) > 0 ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(removing.ResidentRooms(), document.ID) {
		t.Fatalf("after the removal of %s the store holds %d appends of it, the second process the rooms %v and the removing process %v",
			document.ID, documentAppendCount(t, database, document.ID), holding.ResidentRooms(), removing.ResidentRooms())
	}
	assertNoRowNamesTheDocument(t, database, document.ID)

	untouched := apitest.EmptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Identity: apitest.HeaderIdentity(thirdStore), Settle: apitest.PastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	through := make(chan struct{})
	var dials atomic.Int32
	dial := apitest.DocumentListenerDial(thirdStore, third)
	listening := apitest.RunDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := apitest.DialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+untouched.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if text, err := third.Text(ctx, untouched.ID); err != nil || text != "" {
		t.Fatalf("the third process reads the live document as %q, %v; want the empty document it was made as", text, err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the removal must close (the rooms it holds)", untouched.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, untouched.ID)
		})

	apitest.RemovedDocument(t, handler, untouched.ID)

	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was removed, to close "+
		"its room of it once its LISTEN stood again (the rooms it holds)", untouched.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, untouched.ID)
	})
	assertNoRowNamesTheDocument(t, database, untouched.ID)
}

func openMarkedDeletePeer(t *testing.T, handler http.Handler, document, count string, capable bool) *docstest.Peer {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document +
		"?schema_version=" + version + "&schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable()) + "&delete_count=" + count
	if capable {
		url += "&web_capabilities=document-delete"
	}
	peer := docstest.Dial(t, url, http.Header{"X-Dispatch-User": {"alice"}}, document, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, version); err != nil || scope != "read-write" {
		t.Fatalf("admit the socket at count %s: scope=%q err=%v, want read-write", count, scope, err)
	}
	requireMarkedDeletePeerAnswers(t, peer)
	return peer
}

func requireMarkedDeletePeerAnswers(t *testing.T, peer *docstest.Peer) {
	t.Helper()
	drain := time.NewTimer(5 * time.Second)
	defer drain.Stop()
	for len(peer.Answers) != 0 {
		select {
		case <-peer.Answers:
		case <-drain.C:
			t.Fatal("the document room's queued sync answers did not drain within 5 seconds")
		}
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Until(t, "the document room to answer a new sync request", func() (string, bool) {
		select {
		case <-peer.Answers:
			return "answered", true
		case <-peer.Ended:
			t.Fatalf("the socket ended before its room answered: %s", peer.Ending())
		default:
		}
		return "pending", false
	})
}

func TestADeletedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	flag := apitest.DocumentDeleteOn(t)
	localClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock:        localClock,
		DocsTestOptions:      apitest.DocsTestOptions{DocumentSocket: true},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	local := deps.Docs.(*docs.Service)
	apitest.RunDocumentRoomSync(t, database, local)
	second := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: second, Identity: apitest.HeaderIdentity(second), DocumentDeleteFile: flag,
		Clock: holdingClock, RoomIdleTimeout: apitest.RepairRoomsNeverIdleOut})
	apitest.ShutDownAtEnd(t, holding)
	apitest.RunDocumentRoomSync(t, second, holding)

	issue := apitest.CreateInteractionIssue(t, handler, "ROOM", "A written document two processes hold", "# Spec\n").Key
	owner := "/api/v1/issues/" + issue
	doc := apitest.UploadDocument(t, handler, owner, "shared.md", "# Shared\n\nWritten in.\n").Artifact.ID
	ownPeer := openMarkedDeletePeer(t, handler, doc, "0", true)
	otherPeer := openMarkedDeletePeer(t, http.HandlerFunc(holding.ServeHTTP), doc, "0", false)
	before := documentAppendCount(t, database, doc)

	apitest.RemovedDocument(t, handler, doc)

	for _, socket := range []struct {
		peer *docstest.Peer
		code int
	}{{ownPeer, 4410}, {otherPeer, 4412}} {
		testwait.Receive(t, "the delete to close the open document socket", socket.peer.Ended)
		if got := socket.peer.CloseFrame(); got != socket.code {
			t.Fatalf("close frame = %d (%s), want %d", got, socket.peer.Ending(), socket.code)
		}
	}
	testwait.Eventually(t, "both processes to evict the deleted room", func() bool {
		return !slices.Contains(local.ResidentRooms(), doc) && !slices.Contains(holding.ResidentRooms(), doc)
	})
	requireDeletedBy(t, database, doc, "user", "alice")
	apitest.SettleArmed(t, "the settlements armed before delete to finish", localClock, holdingClock)
	if after := documentAppendCount(t, database, doc); after != before {
		t.Fatalf("the deleted document holds %d appends, want %d", after, before)
	}

	offlineDoc := apitest.UploadDocument(t, handler, owner, "offline.md", "# Offline\n\nWritten in.\n").Artifact.ID
	third := storetest.SecondProcess(t, database)
	disconnected := docs.New(docs.Deps{Store: third, Identity: apitest.HeaderIdentity(third), DocumentDeleteFile: flag,
		Settle: time.Hour, RoomIdleTimeout: apitest.RepairRoomsNeverIdleOut})
	apitest.ShutDownAtEnd(t, disconnected)
	offline := openMarkedDeletePeer(t, http.HandlerFunc(disconnected.ServeHTTP), offlineDoc, "0", true)

	apitest.RemovedDocument(t, handler, offlineDoc)
	requireMarkedDeletePeerAnswers(t, offline)
	apitest.RunDocumentRoomSync(t, third, disconnected)

	testwait.Receive(t, "the reconnect sweep to close the socket of the deleted document", offline.Ended)
	if got := offline.CloseFrame(); got != 4410 {
		t.Fatalf("close frame after LISTEN = %d (%s), want 4410", got, offline.Ending())
	}
	testwait.Eventually(t, "the third process to evict the deleted room", func() bool {
		return !slices.Contains(disconnected.ResidentRooms(), offlineDoc)
	})
	requireDeletedBy(t, database, offlineDoc, "user", "alice")
}

type markedDeleteCommitKey struct{}

type markedDeleteCommitGate struct {
	t         *testing.T
	once      sync.Once
	committed chan struct{}
	release   chan struct{}
}

func (*markedDeleteCommitGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (gate *markedDeleteCommitGate) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(markedDeleteCommitKey{}) != gate || data.Err != nil || data.CommandTag.String() != "COMMIT" {
		return
	}
	gate.once.Do(func() {
		close(gate.committed)
		if _, released := testwait.Within(gate.release, 10*time.Second); !released {
			gate.t.Error("the marked-delete fixture did not release its COMMIT within 10 seconds")
		}
	})
}

func TestAMarkedDeleteAnswersWhileTheRoomCloseWaitsForTheOwnerLock(t *testing.T) {
	t.Parallel()
	gate := &markedDeleteCommitGate{t: t, committed: make(chan struct{}), release: make(chan struct{})}
	database := storetest.Open(t)
	proxy := apitest.NewPostgresProxy(t, core.Deps{Store: database})
	closingStore := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.TLSConfig = nil
		config.ConnConfig.Fallbacks = nil
		config.ConnConfig.DialFunc = proxy.Dial
	})
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: closingStore, Settle: time.Hour, Tracer: gate,
		DocsTestOptions:      apitest.DocsTestOptions{DocumentSocket: true},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	service := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "ROOM", "A deleted document whose room close must wait", "# Spec\n").Key
	doc := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nWritten in.\n").Artifact.ID
	sockets := []struct {
		peer *docstest.Peer
		code int
	}{
		{openMarkedDeletePeer(t, handler, doc, "0", true), 4410},
		{openMarkedDeletePeer(t, handler, doc, "0", false), 4412},
	}

	request := apitest.NewDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+doc, nil, "alice")
	request = request.WithContext(context.WithValue(request.Context(), markedDeleteCommitKey{}, gate))
	resume := sync.OnceFunc(func() { close(gate.release) })
	const limit = 5*time.Second + 500*time.Millisecond
	started := time.Now()
	by := started.Add(limit)
	var answeredAt time.Time
	deleted := apitest.StartRequest(func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answeredAt = time.Now()
		return response
	})
	defer func() {
		resume()
		testwait.ReceiveInCleanup(t, "the DELETE to return after releasing the fixture", deleted.Done)
	}()
	if _, ok := testwait.Within(gate.committed, time.Until(by)); !ok {
		t.Fatalf("DELETE did not reach its mark's COMMIT within %s: %s", limit, deleted)
	}
	requireDeletedBy(t, database, doc, "user", "alice")

	ctx, cancel := context.WithDeadline(t.Context(), by)
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the issue's owner lock after the mark committed: %v", err)
	}

	var listenerDials atomic.Int32
	dial := apitest.DocumentListenerDial(database, service)
	listening := apitest.RunDocumentRoomSyncDialing(t, service, func(ctx context.Context) (*pgx.Conn, error) {
		listenerDials.Add(1)
		return dial(ctx)
	})
	testwait.Receive(t, "the document service's listener hub to listen", listening)
	holderPID := holder.Conn().PgConn().PID()
	type waitingClose struct {
		pid   int
		began time.Time
	}
	waiting := testwait.Until(t, "the listener's first sweep to queue on the held owner lock", func() (waitingClose, bool) {
		rows, err := database.Pool.Query(ctx, `
			select activity.pid, activity.xact_start
			from pg_locks waiting
			join pg_locks held using (locktype, database, classid, objid, objsubid)
			join pg_stat_activity activity on activity.pid = waiting.pid
			where waiting.locktype = 'advisory' and not waiting.granted
			  and held.pid = $1 and held.granted and held.mode = 'ExclusiveLock'
		`, holderPID)
		if err != nil {
			t.Fatalf("query the close waiting behind PostgreSQL backend %d: %v", holderPID, err)
		}
		close, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (waitingClose, error) {
			var close waitingClose
			err := row.Scan(&close.pid, &close.began)
			return close, err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return close, false
		}
		if err != nil {
			t.Fatalf("read exactly one close waiting behind PostgreSQL backend %d: %v", holderPID, err)
		}
		return close, true
	})

	resume()
	if _, ok := testwait.Within(deleted.Done, time.Until(by)); !ok {
		waiters, err := storetest.LockWaiters(t.Context(), holder)
		t.Fatalf("DELETE did not answer within %s while the owner lock was held: sweep backend %d, blocked backends=%d (read error: %v)",
			limit, waiting.pid, waiters, err)
	}
	if took := answeredAt.Sub(started); took > limit {
		t.Fatalf("DELETE answered after %s while the owner lock was held, want within %s", took, limit)
	}
	if deleted.Response.Code != http.StatusNoContent || deleted.Response.Body.Len() != 0 {
		t.Fatalf("delete %s returned %s, want 204 and no body", doc, deleted)
	}
	testwait.Until(t, "PostgreSQL to end the background close while its owner lock is still held", func() (string, bool) {
		var inTransaction, hasLocks bool
		var ageMS float64
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_stat_activity where pid = $1 and xact_start = $2),
			       exists (select from pg_locks where pid = $1 and locktype = 'advisory'),
			       extract(epoch from clock_timestamp() - $2::timestamptz)::double precision * 1000
		`, waiting.pid, waiting.began).Scan(&inTransaction, &hasLocks, &ageMS); err != nil {
			t.Fatalf("read background-close backend %d: %v", waiting.pid, err)
		}
		state := fmt.Sprintf("backend=%d, transaction=%t, advisory_locks=%t, age=%.0f ms", waiting.pid, inTransaction, hasLocks, ageMS)
		if ageMS > float64(limit.Milliseconds()) && (inTransaction || hasLocks) {
			t.Fatalf("the background close outlived its 5 s transaction bound while the issue lock stayed held: %s", state)
		}
		return state, ageMS >= 5000 && !inTransaction && !hasLocks
	})
	if !slices.Contains(service.ResidentRooms(), doc) {
		t.Fatal("the deleted room should remain resident until a close can take the issue lock")
	}
	for _, socket := range sockets {
		select {
		case <-socket.peer.Ended:
			t.Fatalf("the socket expecting close frame %d ended while the owner lock was held: %s", socket.code, socket.peer.Ending())
		default:
		}
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let the issue's owner lock go: %v", err)
	}
	const retryWindow = 2 * time.Second
	retryBy := time.Now().Add(retryWindow)
	for _, socket := range sockets {
		if _, ok := testwait.Within(socket.peer.Ended, time.Until(retryBy)); !ok || socket.peer.EndedAt().After(retryBy) {
			t.Fatalf("automatic retry did not close the socket expecting frame %d within %s after releasing the owner lock", socket.code, retryWindow)
		}
		if got := socket.peer.CloseFrame(); got != socket.code {
			t.Fatalf("close frame after retry = %d (%s), want %d", got, socket.peer.Ending(), socket.code)
		}
	}
	if got := listenerDials.Load(); got != 1 {
		t.Fatalf("the listener dialed %d times, want only the initial connection", got)
	}
	testwait.Eventually(t, "the automatic retry to evict the deleted room", func() bool {
		return !slices.Contains(service.ResidentRooms(), doc)
	})
}

func TestADeletesLateCloseLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle:               time.Hour,
		DocsTestOptions:      apitest.DocsTestOptions{DocumentSocket: true},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "LATE", "A document restored before its delete closes the room", "# Spec\n").Key
	doc := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "late.md", "# Late\n\nWritten in.\n").Artifact.ID

	apitest.RemovedDocument(t, handler, doc)
	requireDeletedBy(t, database, doc, "user", "alice")
	apitest.RestoredDocument(t, handler, doc)
	peer := openMarkedDeletePeer(t, handler, doc, "1", true)

	if err := deps.Docs.CloseDeletedRoom(t.Context(), doc); err != nil {
		t.Fatalf("late close for the delete of %s: %v", doc, err)
	}
	requireMarkedDeletePeerAnswers(t, peer)
}

type gateDeleteTestAppend struct {
	docs.VersionedStore
	armed   atomic.Bool
	after   bool
	reached chan error
	release chan struct{}
}

func (gate *gateDeleteTestAppend) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	if !gate.armed.CompareAndSwap(true, false) {
		return gate.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
	}
	var version persistence.Version
	var err error
	if gate.after {
		version, err = gate.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
	}
	gate.reached <- err
	select {
	case <-gate.release:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if gate.after {
		return version, err
	}
	return gate.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func TestARestoreInItsOwnOrderDoesNotFailOnARoomOpenAcrossTheDelete(t *testing.T) {
	t.Parallel()
	restoreWithStaleAppend(t, false)
}

func TestARefusedAppendsMarkIsTakenBeforeItsLockIsGivenBack(t *testing.T) {
	t.Parallel()
	restoreWithStaleAppend(t, true)
}

func restoreWithStaleAppend(t *testing.T, afterRefusal bool) {
	t.Helper()
	flag := apitest.DocumentDeleteOn(t)
	deleting, database, original := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle:               time.Hour,
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	issue := apitest.CreateInteractionIssue(t, deleting, "FORK", "Restore a document with a stale room", "# Spec\n").Key
	document := apitest.UploadDocument(t, deleting, "/api/v1/issues/"+issue, "fork.md", documentOf("Notes", "The text before delete.",
		askBlockText("fork_q", "Which store keeps the records?"))).Artifact.ID
	if err := original.Docs.SettleIssueDocuments(t.Context(), issue); err != nil {
		t.Fatalf("settle the document before delete: %v", err)
	}
	ask := apitest.RequireBlockAsk(t, deleting, issue, document, "fork_q")
	gate := &gateDeleteTestAppend{after: afterRefusal, reached: make(chan error, 1), release: make(chan struct{})}
	restoring, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: storetest.SecondProcess(t, database), Settle: time.Hour,
		DocsTestOptions: apitest.DocsTestOptions{BrowserPeers: true, Persistence: func(database *store.Store) docs.VersionedStore {
			gate.VersionedStore = docs.NewPgVersioned(database)
			return gate
		}},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	let := sync.OnceFunc(func() { close(gate.release) })
	testcleanup.Add(t, let)
	peer := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), document)
	requireAskReads(t, restoring, ask, "the open ask before delete", "open", "")

	apitest.RemovedDocument(t, deleting, document)
	requireDeleteWithdrawn(t, deleting, ask, "the deleted document's ask", "fork.md")
	apitest.CloseArtifactIssue(t, deleting, issue)
	const stale = "Typed into a room that outlived its delete."
	gate.armed.Store(true)
	peer.AppendParagraph(t, stale)
	if err := testwait.Receive(t, "the stale edit to reach the durable append", gate.reached); afterRefusal && !errors.Is(err, docs.ErrDocumentDeleted) {
		t.Fatalf("the append still awaiting return to the room failed with %v, want a delete refusal", err)
	}

	apitest.RestoredDocument(t, restoring, document)
	requireAskReads(t, restoring, ask, "the restored document's ask on the closed issue", "resolved", "withdrawn")
	let()
	testwait.Receive(t, "the stale socket to close after its append reaches the store", peer.Connection().Ended)
	if code := peer.Connection().CloseFrame(); code != 4412 {
		t.Fatalf("the earlier page closed with code %d, want 4412", code)
	}
	rows, err := database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("read stored updates of the restored document: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatalf("read a stored update: %v", err)
		}
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			t.Fatalf("read stored update's inserts: %v", err)
		}
		if len(ids.Inserts.Ranges(peer.Doc.ClientID())) != 0 {
			t.Fatal("the restored document's history contains an insert from the stale socket")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read stored updates: %v", err)
	}
	requireLiveTree(t, original.Docs.(*docs.Service), document, `#fork_q urgency="med" multiple="false" state="resolved"`)
	text := apitest.ReadDocumentPrecondition(t, deleting, document).Markdown
	if !strings.Contains(text, "The text before delete.") || strings.Contains(text, stale) {
		t.Fatalf("restored text = %q, want the stored text without %q", text, stale)
	}
}
