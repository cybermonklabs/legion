//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnIssueWakeClosesTheRoomWhenTheSettlementWaitFails(t *testing.T) {
	t.Parallel()
	setup := settlementFixtureWithin(t, 20*time.Second)
	ctx := testwait.Context(setup)
	database := storetest.Open(setup)
	room := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the issue's room: %v", err)
	}
	if service.currentLoad(room) == nil || service.srv.GetDoc(room) == nil {
		t.Fatal("the test loaded no resident room")
	}
	state := service.lockState(room)
	state.settling++
	service.unlockState(room, state)
	t.Cleanup(func() {
		state.mu.Lock()
		state.settling--
		service.unlockState(room, state)
	})
	holder := holdBackgroundPGLock(t, database, documentRoomLockSQL, room)
	handled := closeIssueOnItsOwnGoroutine(t, service, "DOC-1")
	waiter := settlementFixtureWithin(t, 4*time.Second)
	storetest.WaitForLockWaiters(waiter, holder, 1)
	var canceled bool
	if err := holder.QueryRow(testwait.Context(settlementFixtureWithin(t, 2*time.Second)), `
		select coalesce(bool_or(pg_cancel_backend(pid)), false)
		from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))
	`).Scan(&canceled); err != nil || !canceled {
		t.Fatalf("cancel the wake's settlement wait: canceled %t, error %v", canceled, err)
	}
	if _, closed := testwait.Within(handled, testwait.Bounded(t, 8*time.Second, testwait.Margin())); !closed {
		t.Fatal("the issue wake did not return within its settlement and room-close budget")
	}
	if service.srv.GetDoc(room) != nil {
		t.Fatal("the issue wake left its room open after the settlement wait failed")
	}
}
