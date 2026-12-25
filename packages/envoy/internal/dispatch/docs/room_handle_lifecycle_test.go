package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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
				<-publishReady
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
				<-closeRoom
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
	server := websocket.NewServer()
	service := &Service{srv: newRoomServer(server)}
	defer func() {
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down the provider: %v", err)
		}
	}()
	const room = "deleted-room"
	if err := service.warmLiveDocument(testwait.Context(t), room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	live := server.GetDoc(room)
	if live == nil {
		t.Fatal("the room is not resident before eviction")
	}

	locked, unlock, writerDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letWrite := sync.OnceFunc(func() { close(unlock) })
	go func() {
		defer close(writerDone)
		live.Transact(func(*crdt.Transaction) {
			close(locked)
			<-unlock
		})
	}()
	defer func() {
		letWrite()
		testwait.Receive(t, "the document writer to finish", writerDone)
	}()
	testwait.Receive(t, "the writer to hold the document write lock", locked)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	closed := make(chan struct{})
	var closeErr error
	go func() {
		defer close(closed)
		closeErr = service.evictDeletedRoom(ctx, room, live)
	}()
	defer func() {
		letWrite()
		testwait.Receive(t, "the deleted-room eviction to finish after the writer is released", closed)
	}()
	select {
	case <-closed:
		if closeErr != nil {
			t.Fatalf("evict the deleted room while the document write lock is held: %v", closeErr)
		}
	case <-ctx.Done():
		t.Fatal("the deleted-room eviction did not return by its context deadline while the document write lock was held")
	}
	if server.GetDoc(room) != nil {
		t.Fatal("the provider still serves the deleted room after eviction returned")
	}
}
