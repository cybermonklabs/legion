//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roomsPoolRequests struct {
	storetest.StatementCounter
	rooms atomic.Pointer[pgxpool.Pool]
	asked chan struct{}
}

func (r *roomsPoolRequests) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if pool == r.rooms.Load() {
		select {
		case r.asked <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (*roomsPoolRequests) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func TestASettlementFinishesWhileItsRoomsCatchUpWaitsForAConnection(t *testing.T) {
	t.Parallel()
	for _, waiter := range []struct {
		name    string
		catchUp func(service *Service, room string) error
	}{
		{"a background catch-up", func(service *Service, room string) error {
			service.catchUps.catchUp(context.Background(), room)
			return nil
		}},
		{"a published write's loss check", func(service *Service, room string) error {
			write := &liveWrite{
				artifactID: room,
				generation: service.cursorOf(service.srv.GetDoc(room)).historyGeneration(),
				loss:       &lossCheck{},
			}
			service.recordPublishedLoss(write, nil)
			if !write.lostVerdict || len(write.lost) != 0 {
				return fmt.Errorf("the loss check = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
			}
			return nil
		}},
	} {
		t.Run(waiter.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			room := createDocument(t, database, "First.\n")
			requests := &roomsPoolRequests{asked: make(chan struct{}, 1)}
			service, _ := newTestServiceInstanceOnClock(t, storetest.TracedStore(t, database, requests), nil, clocktest.New(time.Now()))
			holdRoomsResident(t, service)
			other, _ := newTestServiceInstance(t, database)
			seedServiceText(t, service, room, "First.\n")
			if err := service.warmLiveDocument(context.Background(), room); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			editAsBrowserPeer(t, other, room, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
			waitForLandedAppends(t, other, room)
			if !roomBehind(t, service, room) {
				t.Fatal("the room already holds the other process's write, so nothing here is tested")
			}

			rooms, err := service.store.Pool.Rooms()
			if err != nil {
				t.Fatalf("open the rooms pool: %v", err)
			}
			var workers sync.WaitGroup
			release := holdRoomsPool(t, service.persistence.pgVersioned())
			testcleanup.Add(t, func() {
				release()
				workers.Wait()
			})
			requests.rooms.Store(rooms.PgxPoolForTest())
			caughtUp := make(chan error, 1)
			workers.Go(func() { caughtUp <- waiter.catchUp(service, room) })
			testwait.Receive(t, waiter.name+" to ask for a connection of the rooms pool", requests.asked)

			state := service.lockState(room)
			generation := state.roomGeneration
			service.unlockState(room, state)
			settled := make(chan settleOutcome, 1)
			workers.Go(func() { settled <- service.settleRoomWithin(context.Background(), room, generation, false) })
			if outcome := testwait.Receive(t, "the settlement to finish while every rooms connection is held", settled); outcome.err != nil {
				t.Fatalf("settle the room: %v", outcome.err)
			}
			if roomBehind(t, service, room) {
				t.Fatal("the settlement left the room behind its stored head")
			}
			select {
			case err := <-caughtUp:
				t.Fatalf("%s ended (%v) before a rooms connection was free, so nothing here is tested", waiter.name, err)
			default:
			}

			release()
			if err := testwait.Receive(t, waiter.name+" to finish once a rooms connection is free", caughtUp); err != nil {
				t.Fatal(err)
			}
		})
	}
}
