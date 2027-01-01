//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFailedRoomRecordsItsFailureBeforePurgingAnOpenRepair(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the resident document room: %v", err)
	}
	instance := service.liveInstance(room)
	if instance == nil {
		t.Fatal("the resident document has no room instance")
	}
	repair := service.prepareSuppressedPersistence(room)
	service.listRepair(instance, 1, repair)
	requireSlotsQueued(t, service, room, 1)

	instance.unstoredMu.Lock()
	unlock := sync.OnceFunc(instance.unstoredMu.Unlock)
	defer unlock()
	failing, done := make(chan uint64, 1), make(chan struct{})
	cause := errors.New("test: failure while a repair is open")
	go func() {
		defer close(done)
		failing <- goroutinetest.ID()
		service.failRoom(room, cause)
	}()
	id := testwait.Receive(t, "the room failure to start", failing)
	testwait.Until(t, "the room failure to wait for the instance lock", func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.Contains(trace, "sync.Mutex.Lock") && strings.Contains(trace, "(*roomInstance).failDelivery")
	})
	select {
	case <-repair.ready:
		t.Error("the room purged its open repair before recording the failure on its instance")
	default:
	}
	unlock()
	testwait.Receive(t, "the room failure to finish", done)
	testwait.Receive(t, "the failed room to release its open repair", repair.ready)
	if got := instance.deliveryFailure(); !errors.Is(got, cause) {
		t.Fatalf("the instance recorded failure %v, want %v", got, cause)
	}
	requireSlotsQueued(t, service, room, 0)
}

func TestBackgroundRoomEvictionRetriesAtTheCloseGate(t *testing.T) {
	t.Parallel()
	t.Run("failed-room", func(t *testing.T) {
		t.Parallel()
		testBackgroundRoomEviction(t, func(_ *testing.T, service *Service, room string, _ *roomInstance) {
			service.failRoom(room, errors.New("test: fail the resident room"))
		})
	})
	t.Run("stale-after-delete-and-restore", func(t *testing.T) {
		t.Parallel()
		testBackgroundRoomEviction(t, func(t *testing.T, service *Service, room string, instance *roomInstance) {
			markDocumentDeleted(t, service.store, "DOC-1", room)
			if err := restoreDocument(t.Context(), service.store, "DOC-1", room); err != nil {
				t.Fatalf("restore the document while its old room is held open: %v", err)
			}
			if share, err := service.backgroundRoomShare(t.Context(), room); err != nil || share != nil {
				t.Fatalf("share from the stale room = %d bytes, %v; want no share and no error", len(share), err)
			}
			if got := instance.refusedAppendClose.Load(); got != appendCloseDelete {
				t.Fatalf("share did not start the delete-refused close of the captured room: close kind = %d", got)
			}
		})
	})
}

func TestARefusedRoomEvictionRearmsARestoredDocumentsSettlement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "Stored before the delete.\n")
	waitForLandedAppends(t, service, room)
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room before the delete: %v", err)
	}
	target := service.srv.LookupRoom(room)
	instance := service.instanceOf(target.Doc())
	if instance == nil {
		t.Fatal("the document has no room to refuse")
	}
	markDocumentDeleted(t, service.store, "DOC-1", room)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document restore: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := restoreDocumentIn(ctx, tx, "DOC-1", room); err != nil {
		t.Fatalf("clear the document's delete mark: %v", err)
	}
	documentCtx, ledger := service.Join(ctx, tx)
	if err := service.SettleRestoredDocument(documentCtx, room); err != nil {
		t.Fatalf("record the restored document's settlement: %v", err)
	}
	if err := ledger.Commit(documentCtx); err != nil {
		t.Fatalf("commit the document restore: %v", err)
	}
	var owed bool
	if err := service.store.Pool.QueryRow(ctx,
		`select exists (select from doc_settlements_pending where artifact_id = $1)`, room,
	).Scan(&owed); err != nil || !owed {
		t.Fatalf("the restored document owes a settlement = %v (%v), want true", owed, err)
	}
	state := service.lockExistingState(room)
	if state == nil {
		t.Fatal("the restored document has no settlement state before the eviction")
	}
	before := state.settle
	armed := service.isSettleTimerArmed(before)
	service.unlockState(room, state)
	if !armed {
		t.Fatal("the restore did not arm its initial settlement")
	}

	if share, err := service.backgroundRoomShare(ctx, room); err != nil || share != nil {
		t.Fatalf("share from the room that predates the restore = %d bytes, %v; want no share and no error", len(share), err)
	}
	if got := instance.refusedAppendClose.Load(); got != appendCloseDelete {
		t.Fatalf("the stale room did not begin a delete-refused close: close kind = %d", got)
	}
	evicted := make(chan struct{})
	go func() {
		service.evictions.Wait()
		close(evicted)
	}()
	if _, ok := testwait.Within(evicted, 5*time.Second); !ok {
		t.Fatal("the refused room did not evict within five seconds")
	}
	if service.srv.LookupRoom(room) == target || service.isSettleTimerArmed(before) {
		t.Fatal("the refused room or its old settlement survived eviction")
	}
	state = service.lockExistingState(room)
	rearmed := false
	if state != nil {
		rearmed = service.isSettleTimerArmed(state.settle)
		service.unlockState(room, state)
	}
	if !rearmed {
		t.Fatal("the refused room's eviction did not rearm the restored document's settlement")
	}
}

func testBackgroundRoomEviction(t *testing.T, start func(*testing.T, *Service, string, *roomInstance)) {
	t.Helper()
	service, room := newTestService(t)
	service.settle = time.Hour

	awaiting := make(chan time.Time, 2)
	service.srv.awaitingCloseGate = func(waitingRoom string) {
		if waitingRoom == room {
			select {
			case awaiting <- time.Now():
			default:
			}
		}
	}
	closing := make(chan *crdt.Doc, 1)
	beforeClose := service.srv.beforeClose
	service.srv.beforeClose = func(closingRoom string) {
		beforeClose(closingRoom)
		if closingRoom == room {
			select {
			case closing <- service.srv.GetDoc(room):
			default:
			}
		}
	}

	const text = "The resident room has text.\n"
	seedServiceText(t, service, room, text)
	waitForLandedAppends(t, service, room)
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the resident document room: %v", err)
	}
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("no resident document to evict")
	}
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatal("the resident document has no room instance")
	}
	tree, err := treeOf(live)
	if err != nil {
		t.Fatalf("read the resident document: %v", err)
	}
	if got, err := renderTree(tree); err != nil || got != text {
		t.Fatalf("resident document = %q, %v; want %q", got, err, text)
	}

	release, open := service.srv.holdOpen(room, live)
	if !open {
		t.Fatal("could not hold the captured room's close gate")
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	gateRefs := func() int {
		service.srv.gatesMu.Lock()
		defer service.srv.gatesMu.Unlock()
		if gate := service.srv.gates[room]; gate != nil {
			return gate.holders
		}
		return 0
	}

	start(t, service, room, instance)
	first := testwait.Receive(t, "the first background close attempt to wait at the held gate", awaiting)
	if refs := gateRefs(); refs != 2 {
		t.Fatalf("gate references at the first wait = %d; want the test's hold and one close attempt", refs)
	}

	const attemptBound, slack = 5 * time.Second, 500 * time.Millisecond
	if !testwait.Holds(time.Until(first.Add(attemptBound+slack)), testwait.Poll, func() bool { return gateRefs() == 1 }) {
		t.Errorf("first close attempt did not leave the held gate by the five-second bound plus %s: %d gate references, %d further attempts", slack, gateRefs(), len(awaiting))
	} else {
		if elapsed := time.Since(first); elapsed < attemptBound-slack {
			t.Errorf("first close attempt left the held gate after %s, before the five-second bound", elapsed)
		}
		if _, ok := testwait.Within(awaiting, 3*time.Second); !ok {
			t.Error("the first close attempt left the held gate, but no second attempt waited there")
		} else if refs := gateRefs(); refs != 2 {
			t.Errorf("gate references at the retry = %d; want the test's hold and one close attempt", refs)
		}
	}
	if got := service.srv.GetDoc(room); got != live {
		t.Errorf("room while the gate is still held = %p; want the captured room %p", got, live)
	}

	release()
	testwait.Returns(t, "background evictions to finish after the gate is released", service.evictions.Wait)
	select {
	case target := <-closing:
		if target != live {
			t.Errorf("background eviction went to close room %p; want the captured room %p", target, live)
		}
	default:
		t.Error("background eviction finished without trying to close the captured room after the gate was released")
	}
	if got := service.srv.GetDoc(room); got != nil {
		t.Errorf("room after background eviction = %p; want the captured room %p to have closed", got, live)
	}
}

func TestAColdSocketRetriesAfterItsRoomsBackgroundClose(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		name := "after-close"
		if timeout {
			name = "after-timeout"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, room, "The first room.")
			waitForLandedAppends(t, service, room)
			if err := service.warmLiveDocument(t.Context(), room); err != nil {
				t.Fatalf("load the room to be retired: %v", err)
			}
			live := service.srv.GetDoc(room)
			if live == nil {
				t.Fatal("the room to be retired is not resident")
			}
			server := newTestServer(t, service)

			closing, proceed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			selected := sync.OnceFunc(func() { close(closing) })
			defer release()
			deadline := time.Now().Add(5 * time.Second)
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			service.srv.beforeClose = func(current string) {
				if current == room {
					selected()
					select {
					case <-proceed:
					case <-ctx.Done():
					}
				}
			}
			done := make(chan error, 1)
			go func() {
				target := service.srv.LookupRoom(room)
				done <- service.srv.closeOwned(ctx, room, target, func() bool {
					return target.Doc() == live
				}, func(err error) error { return service.forgetEvicted(room, roomEvictionState{}, err) })
			}()
			testwait.Receive(t, "the close to select the original room", closing)
			if err := service.srv.Server.CloseRoomContext(ctx, room, true); err != nil {
				t.Fatalf("remove the selected provider room before the service closes it: %v", err)
			}
			conn, response, err := documentDialer(t).Dial(socketURL(server.URL, room), http.Header{"X-Dispatch-User": []string{"alice"}})
			if conn != nil {
				defer conn.Close()
			}
			if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
				t.Errorf("cold socket crossed its room's close: response=%v error=%v; want a retryable HTTP 503", response, err)
			}
			if service.srv.GetDoc(room) != nil {
				t.Error("a replacement room arrived between selecting the old room and closing it")
			}
			other := createIssueDocument(t, service.store, 2, "A different document.")
			nearby := admitSocket(t, server.URL, other, "another room while this close is held")
			_ = nearby.Close()

			if !timeout {
				release()
			}
			result, returned := testwait.Within(done, time.Until(deadline.Add(500*time.Millisecond)))
			if !returned {
				t.Fatal("the close did not release its gate by the bound")
			}
			if timeout && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("the timeout fixture returned before its deadline: %v", result)
			}
			if !timeout && result != nil {
				t.Fatalf("the close of a room already removed: %v", result)
			}
			reconnect := admitSocket(t, server.URL, room, "the retry of the first room's socket")
			_ = reconnect.Close()
		})
	}
}

func TestABackgroundCloseDoesNotAcquireTheDocumentLock(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "The room to close.")
	waitForLandedAppends(t, service, room)
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the room to close: %v", err)
	}
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("the room to close is not resident")
	}
	held, resume, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	go func() {
		defer close(released)
		live.Transact(func(*crdt.Transaction) {
			close(held)
			if _, released := testwait.Within(resume, 10*time.Second); !released {
				t.Error("the background close fixture did not release its document lock within 10 seconds")
			}
		}, nil)
	}()
	testwait.Receive(t, "the room's document lock to be held", held)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		target := service.srv.LookupRoom(room)
		done <- service.srv.closeOwned(ctx, room, target, func() bool { return target.Doc() == live }, func(err error) error { return err })
	}()
	err, returned := testwait.Within(done, time.Second+500*time.Millisecond)
	if !returned || err != nil {
		t.Errorf("the provider close must remove the selected room without its document lock: returned=%t, error=%v", returned, err)
	}
	release()
	testwait.Receive(t, "the fixture's document lock to be released", released)
	if !returned {
		testwait.Receive(t, "the caught close to finish once its document lock is free", done)
	}
}

func TestAColdSocketReconnectsWhileItsOldRoomFinalizes(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	unloading, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	var firstUnload sync.Once
	service.beforeUnloadEndsLoad = func(current string) {
		if current == room {
			park := false
			firstUnload.Do(func() { park = true })
			if park {
				close(unloading)
				if _, released := testwait.Within(proceed, 15*time.Second); !released {
					t.Error("the reconnect fixture did not release the old room unload within 15 seconds")
				}
			}
		}
	}

	const text = "The first room has durable text."
	seedServiceText(t, service, room, text)
	waitForLandedAppends(t, service, room)
	server := newTestServer(t, service)
	first := connectWithScope(t, server.URL, room, "alice", "read-write", text+"\n")
	old := service.srv.LookupRoom(room)
	oldDoc := old.Doc()
	if oldDoc == nil {
		t.Fatal("the first socket did not leave a resident document to close")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan struct{})
	var closeErr error
	defer func() {
		release()
		cancel()
		testwait.Receive(t, "the old room's close to return during cleanup", done)
	}()
	go func() {
		defer close(done)
		closeErr = service.srv.closeOwned(ctx, room, old, func() bool {
			_, owned := service.invalidateForEviction(room, old)
			return owned
		}, func(err error) error { return err })
	}()
	select {
	case <-unloading:
	case <-done:
		t.Fatalf("closing the old room returned before its unload hook: %v", closeErr)
	case <-ctx.Done():
		t.Fatalf("the old room did not reach its unload hook: %v", ctx.Err())
	}
	if current := service.srv.LookupRoom(room); current != (websocket.RoomHandle{}) {
		t.Fatalf("the cold reconnect needs an empty room slot before it dials; the original is still mapped: %t", current == old)
	}
	requireEnds(t, first, "the old room's close did not disconnect the first socket")
	connectWithScope(t, server.URL, room, "alice", "read-write", text+"\n")
	replacement := service.srv.LookupRoom(room)
	replacementDoc := replacement.Doc()
	if replacement == old || replacementDoc == nil || replacementDoc == oldDoc {
		t.Fatal("the reconnect did not load a distinct room and document")
	}
	select {
	case <-done:
		t.Fatalf("the old room's close returned while its unload was held: %v", closeErr)
	case <-ctx.Done():
		t.Fatalf("the old room's close context ended during reconnect: %v", ctx.Err())
	default:
	}

	release()
	testwait.Receive(t, "the old room's close to return after unload", done)
	if closeErr != nil {
		t.Fatalf("finish the old room's close: %v", closeErr)
	}
	if current := service.srv.LookupRoom(room); current != replacement || current.Doc() != replacementDoc {
		t.Fatalf("the old room's finalization changed the replacement document: got %p, want %p", current.Doc(), replacementDoc)
	}
}

func TestAnEarlierEvictionLeavesTheReplacementFailureForItsOwnClose(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	unloading, finishUnload := make(chan struct{}), make(chan struct{})
	letUnload := sync.OnceFunc(func() { close(finishUnload) })
	defer letUnload()
	var firstUnload sync.Once
	service.beforeUnloadEndsLoad = func(current string) {
		if current == room {
			firstUnload.Do(func() {
				close(unloading)
				if _, released := testwait.Within(finishUnload, 10*time.Second); !released {
					t.Error("the earlier eviction fixture did not release the old room unload within 10 seconds")
				}
			})
		}
	}
	failing, finishFailure := make(chan struct{}), make(chan struct{})
	letFailure := sync.OnceFunc(func() { close(finishFailure) })
	defer letFailure()
	service.beforeFailedEviction = func(current string) {
		if current == room {
			close(failing)
			if _, released := testwait.Within(finishFailure, 10*time.Second); !released {
				t.Error("the earlier eviction fixture did not release the replacement failure within 10 seconds")
			}
		}
	}

	seedServiceText(t, service, room, "before")
	waitForLandedAppends(t, service, room)
	server := newTestServer(t, service)
	first := connectWithScope(t, server.URL, room, "alice", "read-write", "before\n")
	head := storedHead(t, service.store, room)
	typeOver(t, first, "before", "unsettled edit")
	waitFor(t, roomWait(t), "the original room to store its edit", func() bool {
		return storedHead(t, service.store, room) > head
	})
	waitForLandedAppends(t, service, room)
	old := service.srv.LookupRoom(room)
	oldState := service.lockExistingState(room)
	if oldState == nil {
		t.Fatal("the old room has no service state")
	}
	service.unlockState(room, oldState)
	unsettled, _, err := readOwedSettlement(testwait.Context(t), service.store.Pool, room)
	if err != nil {
		t.Fatalf("read the old room's owed settlement: %v", err)
	}
	if !unsettled || old.Doc() == nil {
		t.Fatal("the fixture must keep the old room's unsettled state across removal")
	}

	oldClosed := make(chan struct{})
	ctx := testwait.Context(t)
	go func() {
		defer close(oldClosed)
		service.evictRefusedInstance(ctx, room, old)
	}()
	defer func() {
		letUnload()
		testwait.Receive(t, "the original room's eviction to finish during cleanup", oldClosed)
	}()
	testwait.Receive(t, "the original room's provider unload to start", unloading)
	requireEnds(t, first, "the original room's eviction did not disconnect the first socket")
	connectWithScope(t, server.URL, room, "alice", "read-write", "unsettled edit\n")
	replacement := service.srv.LookupRoom(room)
	if replacement == old || replacement.Doc() == nil {
		t.Fatal("the second socket did not load a replacement")
	}
	state := service.lockExistingState(room)
	if state == nil {
		t.Fatal("the replacement has no service state")
	}
	service.unlockState(room, state)
	if state != oldState {
		t.Fatal("the replacement did not reuse the original room's unsettled state")
	}

	cause := errors.New("test: the replacement room cannot store an update")
	service.failInstance(room, service.instanceOf(replacement.Doc()), cause)
	testwait.Receive(t, "the replacement's own eviction to start", failing)
	state.mu.Lock()
	failure, failedDone := state.failed, state.failedDone
	state.mu.Unlock()
	if !errors.Is(failure, cause) || failedDone == nil {
		t.Fatalf("the shared record does not hold the replacement's failure: %v", failure)
	}
	select {
	case <-oldClosed:
		t.Fatal("the original eviction had already returned before the replacement failed")
	default:
	}

	letUnload()
	testwait.Receive(t, "the original room's eviction to finish before its replacement's", oldClosed)
	letFailure()
	testwait.Receive(t, "the replacement's own failed-room eviction to finish", failedDone)
	if service.srv.LookupRoom(room) == replacement {
		t.Fatal("the original eviction cleared the replacement's failure without evicting its room")
	}
}
