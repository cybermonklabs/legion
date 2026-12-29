//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"
)

func TestAPersistenceHoldEndsAtTheDeadlinePostedLast(t *testing.T) {
	service := &Service{hooks: newTestHooks()}
	const room = "the-room-whose-appends-are-held"
	const other = "another-room-whose-appends-are-held"
	for _, id := range []string{room, other} {
		if err := service.HoldRoomPersistence(id, time.Hour); err != nil {
			t.Fatalf("hold the appends of %s: %v", id, err)
		}
	}
	released := make(chan struct{})
	go func() {
		service.hooks.awaitPersistenceHold(context.Background(), room)
		close(released)
	}()
	select {
	case <-released:
		t.Fatal("an append held for an hour was released with no later hold posted")
	case <-time.After(250 * time.Millisecond):
	}
	if err := service.HoldRoomPersistence(other, time.Millisecond); err != nil {
		t.Fatalf("hold the appends of %s again: %v", other, err)
	}
	select {
	case <-released:
		t.Fatal("a hold posted for another room released this room's append")
	case <-time.After(250 * time.Millisecond):
	}
	if err := service.HoldRoomPersistence(room, time.Millisecond); err != nil {
		t.Fatalf("hold the appends of %s again: %v", room, err)
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the append was not released by the shorter hold posted for its room")
	}
}

func TestAPersistenceHoldUntilFlushIsStillReleasedByTheFlush(t *testing.T) {
	service := &Service{hooks: newTestHooks()}
	const room = "the-room-held-until-a-flush"
	if err := service.HoldRoomPersistenceUntilFlush(room, time.Hour); err != nil {
		t.Fatalf("hold the appends of %s until a flush: %v", room, err)
	}
	released := make(chan struct{})
	go func() {
		service.hooks.awaitPersistenceHold(context.Background(), room)
		close(released)
	}()
	select {
	case <-released:
		t.Fatal("an append held until a flush was released before one arrived")
	case <-time.After(250 * time.Millisecond):
	}
	service.hooks.releaseFlushHold(room)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the flush did not release the append it was held for")
	}
}

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}
