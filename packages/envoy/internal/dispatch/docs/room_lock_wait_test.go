package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestAnUnlockedRoomClosesWhileMoreThanEightRoomsWaitForLocks(t *testing.T) {
	t.Parallel()
	const heldRooms = 12
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	storetest.StandInLineAtOnce(service.store)
	places := service.store.Pool.TurnLimits().Places
	if places >= heldRooms {
		t.Fatalf("%d steps may wait at a lock in PostgreSQL, want fewer than the %d held rooms: this test proves nothing", places, heldRooms)
	}
	holdRoomsResident(t, service)
	closing := createIssueDocument(t, database, 1, "Room cap probe.\n")
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the deleted documents' issues: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatalf("let the transaction that holds the issues sit idle: %v", err)
	}
	held := make([]string, heldRooms)
	for index := range held {
		number := index + 2
		held[index] = createIssueDocument(t, database, number, "Held.\n")
		if err := service.warmLiveDocument(ctx, held[index]); err != nil {
			t.Fatalf("load the room of document %s: %v", held[index], err)
		}
		issue := fmt.Sprintf("DOC-%d", number)
		markDocumentDeleted(t, database, issue, held[index])
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
			t.Fatalf("hold %s: %v", issue, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.roomReread.work.Run(poolguard.WithTransactionTracking(ctx))
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the room work to stop after cancellation", done)
	})
	for _, room := range held {
		service.roomReread.put(roomWorkKey{room: room}, roomWork{removed: true})
	}
	storetest.WaitForLockWaiters(t, holder, places)

	markDocumentDeleted(t, database, "DOC-1", closing)
	service.roomReread.put(roomWorkKey{room: closing}, roomWork{removed: true})
	testwait.Receive(t, "the browser of the deleted document whose issue is free to be sent away", alice.Ended)
	for _, room := range held {
		if service.srv.GetDoc(room) == nil {
			t.Fatalf("the held room of %s closed before its issue lock was released", room)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the deleted documents' issues: %v", err)
	}
	testwait.Eventually(t, "every held room to close after its issue lock is released", func() bool {
		return !slices.ContainsFunc(held, func(room string) bool { return service.srv.GetDoc(room) != nil })
	})
}

func TestRetryingRoomsKeepLongTurnsUnderContention(t *testing.T) {
	t.Parallel()
	const rooms = 24
	setup := testwait.Context(t)
	database := storetest.Open(t)
	room := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	ctx, cancel := context.WithTimeout(setup, lostSignalBound)
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the room: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatalf("keep the transaction holding the room idle: %v", err)
	}
	if err := lockDocumentRoom(ctx, holder, room); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	var first atomic.Int64
	long := make(chan int, rooms)
	acquired := make(chan int, rooms)
	finished := make(chan error, rooms)
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	for index := range rooms {
		waiting.Go(func() {
			var wait int64
			finished <- service.roomReread.locks.underLock(ctx, func(tx pgx.Tx) error {
				if wait == 0 {
					first.Add(1)
				}
				var milliseconds int64
				if err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&milliseconds); err != nil {
					return err
				}
				wait = milliseconds
				if first.Load() == rooms && wait >= 2_000 {
					select {
					case long <- index:
					default:
					}
				}
				return lockDocumentRoom(ctx, tx, room)
			}, func(pgx.Tx) error {
				if wait >= 2_000 {
					acquired <- index
				}
				return nil
			})
		})
	}
	received := map[int]bool{}
	for len(received) < 3 {
		select {
		case index := <-long:
			received[index] = true
		case <-ctx.Done():
			t.Fatalf("only %d of %d retrying rooms received full lock waits: %v", len(received), rooms, ctx.Err())
		}
	}
	gap := time.NewTimer(time.Second)
	defer gap.Stop()
	select {
	case <-gap.C:
	case <-ctx.Done():
		t.Fatalf("the full lock wait ended before the writer's gap: %v", ctx.Err())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the writer's lock: %v", err)
	}
	testwait.Receive(t, "a full lock wait to catch the writer's gap", acquired)
	for range rooms {
		if err := testwait.Receive(t, "the waiting room to acquire the lock in the writer's gap", finished); err != nil {
			t.Fatalf("wait for the room lock: %v", err)
		}
	}
}

func TestEightRetryingRoomsLeaveALockPlaceForANewRoom(t *testing.T) {
	t.Parallel()
	const rooms = lockWaitPlaces
	database := storetest.Open(t)
	locks := newRoomLockWaits(database)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	retrying := make(chan struct{}, rooms)
	ended := make(chan error, rooms)
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	nothing := func(pgx.Tx) error { return nil }
	for range rooms {
		waiting.Go(func() {
			first := true
			ended <- locks.underLock(ctx, func(pgx.Tx) error {
				if first {
					first = false
					return &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
				}
				retrying <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}, nothing)
		})
	}
	for range lockRetryPlaces {
		testwait.Receive(t, "a room to hold its place for a retry", retrying)
	}
	testwait.Eventually(t, "every room to retry", func() bool {
		locks.mu.Lock()
		defer locks.mu.Unlock()
		return locks.retrying.Len() == rooms
	})
	free := make(chan error, 1)
	waiting.Go(func() { free <- locks.underLock(ctx, nothing, nothing) })
	if err := testwait.Receive(t, "a new room to take its free lock while eight rooms retry", free); err != nil {
		t.Fatalf("take a free lock: %v", err)
	}
	cancel()
	for range rooms {
		if err := testwait.Receive(t, "a retrying room to end with its context", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a retrying room ended with %v, want context.Canceled", err)
		}
	}
}
