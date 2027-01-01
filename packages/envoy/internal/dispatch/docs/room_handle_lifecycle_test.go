package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestRoomFailedBeforeReadyIsRetiredAfterItBecomesReady(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	closeDocumentRoom(t, service, artifactID)
	ctx := testwait.Context(t)
	srv := service.srv

	failed := make(chan *crdt.Doc, 1)
	publishReady := make(chan struct{})
	letReady := sync.OnceFunc(func() { close(publishReady) })
	cause := errors.New("injected failure before the provider publishes readiness")
	var failFirst sync.Once
	onRoomReady := srv.OnRoomReady
	srv.OnRoomReady = func(room string, doc *crdt.Doc) {
		onRoomReady(room, doc)
		if room == artifactID {
			failFirst.Do(func() {
				service.failRoom(room, cause)
				failed <- doc
				if _, released := testwait.Within(publishReady, 10*time.Second); !released {
					t.Error("the room-failure fixture did not release the readiness callback within 10 seconds")
				}
			})
		}
	}

	closing, closeRoom := make(chan struct{}), make(chan struct{})
	letClose := sync.OnceFunc(func() { close(closeRoom) })
	var parkFirst sync.Once
	beforeClose := srv.beforeClose
	srv.beforeClose = func(room string) {
		if room == artifactID {
			parkFirst.Do(func() {
				close(closing)
				if _, released := testwait.Within(closeRoom, 10*time.Second); !released {
					t.Error("the room-failure fixture did not release the original room close within 10 seconds")
				}
			})
		}
		beforeClose(room)
	}

	loaded := make(chan struct{})
	var loadErr error
	go func() {
		defer close(loaded)
		loadErr = service.warmLiveDocument(ctx, artifactID)
	}()
	defer func() {
		letReady()
		letClose()
		testwait.Receive(t, "the original load to finish", loaded)
	}()

	original := testwait.Receive(t, "OnRoomReady to fail the original document", failed)
	testwait.Receive(t, "the failed room eviction to reach its close", closing)
	if srv.GetDoc(artifactID) != nil {
		t.Fatal("the provider published the original document before its ready callback returned")
	}
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the original room's failure was lost before eviction")
	}
	done := state.failedDone
	service.unlockState(artifactID, state)
	if done == nil {
		t.Fatal("the original room's failure did not start eviction")
	}

	letReady()
	testwait.Receive(t, "the original load to publish readiness", loaded)
	if loadErr != nil && !errors.Is(loadErr, ErrServiceUnavailable) {
		t.Fatalf("load the original document: %v", loadErr)
	}
	if srv.GetDoc(artifactID) != original {
		t.Fatal("the provider did not publish the original document while its close was parked")
	}
	letClose()
	testwait.Receive(t, "the failed room eviction to finish", done)
	if srv.GetDoc(artifactID) == original {
		t.Fatal("the failed room's eviction left the original document resident after readiness")
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the original room's failure survived its eviction: %v", err)
	}

	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load a replacement document: %v", err)
	}
	if replacement := srv.GetDoc(artifactID); replacement == nil || replacement == original {
		t.Fatal("the provider did not load a new document after retiring the original")
	}
	if _, err := joinedReplaceText(service, artifactID, "after recovery", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("edit the replacement document: %v", err)
	}
	if got := storedMarkdown(t, service.store, artifactID); got != "after recovery\n" {
		t.Fatalf("stored document = %q, want %q", got, "after recovery\n")
	}
}

func TestDeletedRoomEvictionReturnsWhileDocumentWriteLockIsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	room := documentOfIssue(t, database, service, 1)
	ctx := testwait.Context(t)
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("the room is not resident before eviction")
	}
	markDocumentDeleted(t, database, "DOC-1", room)

	locked, unlock, writerDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letWrite := sync.OnceFunc(func() { close(unlock) })
	go func() {
		defer close(writerDone)
		live.Transact(func(*crdt.Transaction) {
			close(locked)
			if _, released := testwait.Within(unlock, 10*time.Second); !released {
				t.Error("the deleted-room fixture did not release the document writer within 10 seconds")
			}
		})
	}()
	defer func() {
		letWrite()
		testwait.Receive(t, "the document writer to finish", writerDone)
	}()
	testwait.Receive(t, "the writer to hold the document write lock", locked)

	owner := store.IssueOwner("DOC-1")
	tryOwner := func() bool {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the owner lock probe: %v", err)
		}
		defer tx.Rollback(ctx)
		taken, err := store.TryLockOwners(ctx, tx, owner)
		if err != nil {
			t.Fatalf("probe the deleted document's owner lock: %v", err)
		}
		return len(taken) == 1 && taken[0] == owner
	}
	if !tryOwner() {
		t.Fatal("the owner lock was busy before starting the deleted-room close")
	}

	atClose, resumeClose := make(chan struct{}), make(chan struct{})
	letClose := sync.OnceFunc(func() { close(resumeClose) })
	var parkFirst sync.Once
	beforeClose := service.srv.beforeClose
	service.srv.beforeClose = func(current string) {
		if current == room {
			parkFirst.Do(func() {
				close(atClose)
				if _, released := testwait.Within(resumeClose, 10*time.Second); !released {
					t.Error("the deleted-room fixture did not release provider eviction within 10 seconds")
				}
			})
		}
		beforeClose(current)
	}
	closeCtx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(ctx), 2*time.Second)
	defer cancel()
	closed := make(chan struct{})
	var closeErr error
	go func() {
		defer close(closed)
		closeErr = service.CloseDeletedRoom(closeCtx, room)
	}()
	defer func() {
		letClose()
		letWrite()
		testwait.Receive(t, "the deleted-room eviction to finish after the writer is released", closed)
	}()
	select {
	case <-atClose:
	case <-closed:
		t.Fatalf("the deleted-room close returned before reaching provider eviction: %v", closeErr)
	case <-closeCtx.Done():
		t.Fatal("the deleted-room close did not reach provider eviction")
	}
	if tryOwner() {
		t.Fatal("the deleted-room close reached provider eviction without holding the document's owner lock")
	}
	letClose()
	deadline, _ := closeCtx.Deadline()
	wait := time.Until(deadline) + 100*time.Millisecond
	if giveUp, bounded := testwait.GiveUpAt(t); bounded {
		wait = min(wait, time.Until(giveUp))
	}
	if _, returned := testwait.Within(closed, wait); !returned {
		t.Fatal("the deleted-room eviction did not return by its bounded deadline while the document write lock was held")
	}
	if closeErr != nil && !errors.Is(closeErr, context.DeadlineExceeded) {
		t.Fatalf("evict the deleted room while the document write lock is held: %v", closeErr)
	}
	if !tryOwner() {
		t.Fatal("the deleted-room close returned but another transaction could not acquire its owner lock")
	}
	if service.srv.GetDoc(room) != nil {
		t.Fatal("the provider still serves the deleted room after eviction returned")
	}
}

func TestDeletedRoomEvictionRespectsARebuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	room := documentOfIssue(t, database, service, 1)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	target := service.srv.LookupRoom(room)
	if target.Doc() == nil {
		t.Fatal("no ready room to test")
	}
	markDocumentDeleted(t, database, "DOC-1", room)
	service.rebuilding.Store(room, struct{}{})
	defer service.rebuilding.Delete(room)
	if err := service.CloseDeletedRoom(ctx, room); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("deleted-room close while a rebuild holds the room: got %v, want a retryable refusal", err)
	}
	if service.srv.LookupRoom(room) != target {
		t.Fatal("the deleted-room close removed the room while a rebuild held it")
	}
	service.rebuilding.Delete(room)
	if err := service.CloseDeletedRoom(ctx, room); err != nil {
		t.Fatalf("retry the deleted-room close after the rebuild releases it: %v", err)
	}
	if service.srv.LookupRoom(room) == target {
		t.Fatal("the deleted-room close did not remove the room after the rebuild released it")
	}
}

type heldResidentRoomLoad struct {
	*servicePersistenceAdapter
	started chan<- struct{}
	resume  <-chan struct{}
	loads   atomic.Int32
}

func (a *heldResidentRoomLoad) LoadDocContext(ctx context.Context, room string) ([]byte, error) {
	a.loads.Add(1)
	if residentOnly, _ := ctx.Value(residentRoomContextKey{}).(bool); residentOnly {
		close(a.started)
		if _, released := testwait.Within(a.resume, 10*time.Second); !released {
			return nil, errors.New("NORESULT: the resident-load fixture did not release the load within 10 seconds")
		}
	}
	return a.servicePersistenceAdapter.LoadDocContext(ctx, room)
}

func TestSocketJoiningAResidentOnlyLoadUnderAFenceGetsHTTP503(t *testing.T) {
	t.Parallel()
	const room = "fenced-room"
	service := &Service{}
	started, resume := make(chan struct{}), make(chan struct{})
	letLoad := sync.OnceFunc(func() { close(resume) })
	adapter := &heldResidentRoomLoad{
		servicePersistenceAdapter: &servicePersistenceAdapter{service: service},
		started:                   started,
		resume:                    resume,
	}
	server := websocket.NewServerWithPersistence(adapter)
	service.srv = newRoomServer(server)
	defer func() {
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down the provider: %v", err)
		}
	}()

	joining := make(chan struct{})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.ServeHTTP(w, r.WithContext(&doneAsked{Context: r.Context(), asked: joining}))
	}))
	defer endpoint.Close()

	ctx := testwait.Context(t)
	loadDone := make(chan struct{})
	var loadErr error
	go func() {
		defer close(loadDone)
		loadErr = server.Apply(withResidentRoom(ctx), room, func(*crdt.Doc, func(func(*crdt.Transaction))) {})
	}()
	defer func() {
		letLoad()
		testwait.Receive(t, "the resident-only load to finish", loadDone)
	}()
	testwait.Receive(t, "the resident-only caller to own the loading provider room", started)

	gate := service.srv.acquireGate(room)
	defer service.srv.releaseGate(room, gate)
	if err := gate.acquire(ctx); err != nil {
		t.Fatalf("take the close gate: %v", err)
	}
	defer gate.Release(wholeCloseGate)
	service.srv.fenceRoomLoad(room, true)
	defer service.srv.fenceRoomLoad(room, false)

	type handshake struct {
		status int
		err    error
	}
	answered := make(chan handshake, 1)
	dialer := documentDialer(t)
	go func() {
		conn, response, err := dialer.DialContext(ctx, socketURL(endpoint.URL, room), nil)
		if conn != nil {
			_ = conn.Close()
		}
		status := 0
		if response != nil {
			status = response.StatusCode
			_ = response.Body.Close()
		}
		answered <- handshake{status: status, err: err}
	}()
	select {
	case <-joining:
	case result := <-answered:
		t.Fatalf("the socket answered before joining the loading room: HTTP %d (%v)", result.status, result.err)
	case <-ctx.Done():
		t.Fatal("the socket did not join the resident-only caller's loading room")
	}

	letLoad()
	result := testwait.Receive(t, "the socket's response once the provider load returned", answered)
	testwait.Receive(t, "the resident-only caller to return", loadDone)
	if calls := adapter.loads.Load(); calls != 1 {
		t.Fatalf("provider loaded %d placeholders, want one shared by the worker and socket", calls)
	}
	if result.status != http.StatusServiceUnavailable || result.err == nil {
		t.Fatalf("socket joining a resident-only load under the close fence got HTTP %d (%v), want HTTP 503", result.status, result.err)
	}
	if loadErr == nil || errors.Is(loadErr, websocket.ErrNoChanges) || server.GetDoc(room) != nil {
		t.Fatalf("the resident-only caller loaded the fenced room: %v", loadErr)
	}
	if !errors.Is(loadErr, errLoadDuringRoomClose) {
		t.Fatalf("the background loader's error does not distinguish a room close from the room cap: %v", loadErr)
	}
}

type doneAsked struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func (c *doneAsked) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}
