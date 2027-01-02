//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACancelledEvictionLeavesTheFailedRoomForItsOwnEviction(t *testing.T) {
	t.Parallel()
	server := websocket.NewServer()
	server.RoomIdleTimeout = stagedAhead
	service := &Service{srv: newRoomServer(server)}
	tried := make(chan struct{})
	var triedOnce sync.Once
	service.srv.beforeClose = func(room string) {
		if room == "room" {
			triedOnce.Do(func() { close(tried) })
		}
	}
	entered, release, applied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	evicting, evict := make(chan struct{}), make(chan struct{})
	var released, evicted sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	recoverRoom := func() { evicted.Do(func() { close(evict) }) }
	service.beforeFailedEviction = func(string) {
		close(evicting)
		<-evict
	}
	testcleanup.Add(t, func() {
		letGo()
		recoverRoom()
		testwait.Receive(t, "server.Apply to return once it was released", applied)
		testwait.Returns(t, "the failed room's eviction goroutine to return", service.evictions.Wait)
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	go func() {
		defer close(applied)
		if err := server.Apply(context.Background(), "room", func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(entered)
			<-release
		}); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			t.Errorf("hold the room open: %v", err)
		}
	}()
	testwait.Receive(t, "server.Apply to run its body", entered)
	service.failRoom("room", errors.New("failed room"))
	testwait.Receive(t, "failRoom's eviction to reach its hook", evicting)
	state := service.lockExistingState("room")
	done := state.failedDone
	service.unlockState("room", state)

	evictClock := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	ctx, cancel := evictClock.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	eviction := make(chan error, 1)
	go func() { eviction <- service.Evict(ctx, "room") }()
	testwait.Receive(t, "the eviction to try the close of the room the Apply is inside", tried)
	evictClock.Advance(10 * time.Millisecond)
	if err := testwait.Receive(t, "the eviction to return once its deadline passed", eviction); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled eviction = %v, want %v", err, context.DeadlineExceeded)
	}
	if !service.roomFailed("room") || server.GetDoc("room") == nil {
		t.Fatal("cancelled eviction must keep the resident room's failure until its own eviction closes it")
	}
	letGo()
	testwait.Receive(t, "server.Apply to return once it was released", applied)
	recoverRoom()
	testwait.Receive(t, "the failed room's eviction to finish", done)
	if server.GetDoc("room") != nil || service.roomFailed("room") {
		t.Fatal("the failed room's eviction must close the room and clear its failure")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEvictionHandsOverFailureOnlyAfterTheRoomCloses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		err    error
		closed bool
	}{
		{"closed", nil, true},
		{"already gone", websocket.ErrRoomNotFound, true},
		{"cancelled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"still in use", websocket.ErrRoomInUse, false},
		{"shutdown", websocket.ErrServerShutdown, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			state := newRoomState()
			state.failed = errors.New("failed room")
			state.failedDone = make(chan struct{})
			service.rooms.Store("room", state)
			var closed bool
			service.afterRoomClosed = func(string) { closed = true }
			err := service.forgetEvicted("room", roomEvictionState{state: state, failedDone: state.failedDone}, test.err)
			if test.closed && err != nil || !test.closed && !errors.Is(err, test.err) {
				t.Fatalf("eviction error = %v, close error = %v", err, test.err)
			}
			if state.released != test.closed || closed != test.closed || service.roomFailed("room") == test.closed {
				t.Fatalf("released=%v afterRoomClosed=%v failure=%v, want closed=%v", state.released, closed, service.roomFailed("room"), test.closed)
			}
		})
	}
}
