package docs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const lostSignalBound = 15 * time.Second

func duringTheNextLoad(t *testing.T, service *Service, artifactID string, change func()) (changed *atomic.Bool) {
	t.Helper()
	if err := service.Evict(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("close the room: %v", err)
	}
	changed = &atomic.Bool{}
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && !changed.Swap(true) {
			change()
		}
	}
	return changed
}

func TestARoomsLoadRecordsAnIssueThatClosedDuringIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstanceOnClock(t, database, nil, clocktest.New(time.Now()))
	seedServiceText(t, service, artifactID, "before\n")
	closed := duringTheNextLoad(t, service, artifactID, func() { writeIssueClosed(t, database, "DOC-1", true) })
	state := service.lockState(artifactID)
	state.recordIssueLocked(issueRead{open: true, at: time.Now()})
	service.unlockState(artifactID, state)
	service.roomReread.start()

	if err := service.warmLiveDocument(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if !closed.Load() {
		t.Fatal("the load never passed its own read of the issue, so nothing here is tested")
	}
	requireRecordClosed(t, service, artifactID)
}

func TestARoomLockWaitGrowsAfterTimeoutsAndKeepsABound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	room := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the room: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := lockDocumentRoom(ctx, holder, room); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	func() {
		const roomsThatGiveUp = 40
		gaveUp, giveUp := context.WithCancel(ctx)
		var waiting sync.WaitGroup
		var retried atomic.Int64
		defer waiting.Wait()
		defer giveUp()
		for range roomsThatGiveUp {
			waiting.Go(func() {
				tries := 0
				_ = service.roomReread.locks.underLock(gaveUp, func(tx pgx.Tx) error {
					if tries++; tries == 2 {
						retried.Add(1)
					}
					return lockDocumentRoom(gaveUp, tx, room)
				}, func(pgx.Tx) error { return nil })
			})
		}
		testwait.Eventually(t, "every room that gives up to retry the held lock first", func() bool {
			return retried.Load() == roomsThatGiveUp
		})
	}()
	waits, finished := make(chan time.Duration, 1), make(chan error, 1)
	done := make(chan struct{})
	held := false
	go func() {
		defer close(done)
		finished <- service.roomReread.locks.underLock(ctx, func(tx pgx.Tx) error {
			var milliseconds int64
			if err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&milliseconds); err != nil {
				return err
			}
			select {
			case waits <- time.Duration(milliseconds) * time.Millisecond:
			case <-ctx.Done():
				return ctx.Err()
			}
			return lockDocumentRoom(ctx, tx, room)
		}, func(pgx.Tx) error {
			held = true
			return nil
		})
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
	var previous time.Duration
	for attempt := 0; ; attempt++ {
		wait := testwait.Receive(t, "the next lock attempt after the previous one timed out", waits)
		if wait <= 0 || wait > 3*time.Second {
			t.Fatalf("lock attempt %d waits %s, want a positive wait bounded by a few seconds", attempt+1, wait)
		}
		if previous == wait {
			if wait < time.Second {
				t.Fatalf("lock attempts still give up after %s; repeated timeouts must allow a longer turn", wait)
			}
			break
		}
		if wait < previous {
			t.Fatalf("a lock timeout shortened the next turn from %s to %s", previous, wait)
		}
		previous = wait
		if attempt == 9 {
			t.Fatal("the lock wait kept growing rather than reaching a bound")
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the transaction holding the room: %v", err)
	}
	if err := testwait.Receive(t, "the room work to acquire its lock after the holder ends", finished); err != nil {
		t.Fatalf("wait for the room lock: %v", err)
	}
	if !held {
		t.Fatal("the room work returned without running while it held the lock")
	}
}

func rereadRooms(t *testing.T, service *Service) {
	t.Helper()
	ctx, started := poolguard.WithTransactionTracking(context.Background()), time.Now()
	rooms, err := service.readCurrentRooms(ctx, service.store.Pool, service.currentRoomNames())
	if err != nil {
		t.Errorf("reread the process's rooms: %v", err)
	}
	for _, room := range rooms {
		if work, due := service.roomWorkOf(room, started); due {
			service.roomReread.perform(ctx, roomWorkKey{room: room.Room}, work)
		}
	}
}
