package docs

import (
	"context"
	"errors"
	"maps"
	"math/bits"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type roomLockTries struct {
	mu     sync.Mutex
	trying map[*pgx.Conn]string
	ended  map[string]int
}

func (r *roomLockTries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch room, trying := r.trying[conn]; {
	case data.SQL == `select set_config('lock_timeout', $1, true)`:
		r.trying[conn] = ""
	case trying && storetest.IsRollback(data):
		r.ended[room]++
		delete(r.trying, conn)
	case trying && room == "" && len(data.Args) == 1:
		r.trying[conn], _ = data.Args[0].(string)
	}
	return ctx
}

func (r *roomLockTries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roomLockTries) counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.ended)
}

func TestAnUnlockedRoomClosesWhileMoreThanEightRoomsRetryLocks(t *testing.T) {
	t.Parallel()
	const heldRooms = 80
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	ids := createDocuments(t, database, heldRooms+1)
	held, closing := ids[:heldRooms], ids[heldRooms]
	createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = 'DOC-2' where id = $1`, closing); err != nil {
		t.Fatalf("move the closing document to an issue of its own: %v", err)
	}
	tries := &roomLockTries{trying: map[*pgx.Conn]string{}, ended: map[string]int{}}
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, tries))
	holdRoomsResident(t, service)
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	for _, room := range held {
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load the room of document %s: %v", room, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from unnest($1::uuid[]) id
	`, held); err != nil {
		t.Fatalf("mark the held documents deleted: %v", err)
	}
	hold := func(issue string) pgx.Tx {
		t.Helper()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding %s: %v", issue, err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if err := storetest.LetSitIdle(ctx, holder); err != nil {
			t.Fatalf("keep the transaction holding %s idle: %v", issue, err)
		}
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
			t.Fatalf("hold %s: %v", issue, err)
		}
		return holder
	}
	heldIssue := hold("DOC-1")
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
	triesToLongestWait := bits.Len(uint(lockWaitSliceMax / lockWaitSlice))
	testwait.Until(t, "every held room to end enough tries for its wait to reach the maximum", func() (map[string]int, bool) {
		ended := tries.counts()
		return ended, !slices.ContainsFunc(held, func(room string) bool { return ended[room] < triesToLongestWait })
	})

	markDocumentDeleted(t, database, "DOC-2", closing)
	committed := time.Now()
	deadline := time.NewTimer(lostSignalBound)
	defer deadline.Stop()
	closingIssue := hold("DOC-2")
	before := tries.counts()
	service.roomReread.put(roomWorkKey{room: closing}, roomWork{removed: true})
	after := testwait.Until(t, "the closing room's first try to end while its issue is held", func() (map[string]int, bool) {
		ended := tries.counts()
		return ended, ended[closing] > before[closing]
	})
	ahead := 0
	for _, room := range held {
		ahead += after[room] - before[room]
	}
	if ahead >= heldRooms/2 {
		t.Fatalf("the closing room's first try waited behind %d retries of the %d held rooms, want it to skip their queue", ahead, heldRooms)
	}
	if err := closingIssue.Rollback(ctx); err != nil {
		t.Fatalf("release the closing document's issue: %v", err)
	}
	select {
	case <-alice.Ended:
		t.Logf("the unlocked room's browser socket ended %s after its deletion committed", time.Since(committed))
	case <-deadline.C:
		t.Fatalf("the unlocked room's browser socket stayed open for %s after its deletion committed, behind %d retrying rooms", lostSignalBound, heldRooms)
	case <-ctx.Done():
		t.Fatalf("the unlocked room's close ended with the test context: %v", ctx.Err())
	}
	for _, room := range held {
		if service.srv.GetDoc(room) == nil {
			t.Fatalf("the held room of %s closed before its issue lock was released", room)
		}
	}
	if err := heldIssue.Rollback(ctx); err != nil {
		t.Fatalf("release the deleted documents' issue: %v", err)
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
			var wait time.Duration
			finished <- service.roomReread.locks.underLock(ctx, func(tx pgx.Tx) error {
				if wait == 0 {
					first.Add(1)
				}
				var err error
				if wait, err = lockTimeout(ctx, tx); err != nil {
					return err
				}
				if first.Load() == rooms && wait >= 2*time.Second {
					select {
					case long <- index:
					default:
					}
				}
				return lockDocumentRoom(ctx, tx, room)
			}, func(pgx.Tx) error {
				if wait >= 2*time.Second {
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
	testwait.Span(t, time.Second, "the writer's gap falls inside a full lock wait, past the length of a short one")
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

func TestARetryingRoomDoublesItsLockWaitUpToTheLongest(t *testing.T) {
	t.Parallel()
	locks := newRoomLockWaits(storetest.Open(t))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	refused := &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
	nothing := func(pgx.Tx) error { return nil }
	front := make(chan struct{})
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	waiting.Go(func() {
		first := true
		_ = locks.underLock(ctx, func(pgx.Tx) error {
			if first {
				first = false
				return refused
			}
			close(front)
			<-ctx.Done()
			return ctx.Err()
		}, nothing)
	})
	testwait.Receive(t, "another room to retry at the front of the queue", front)
	want := []time.Duration{
		10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, 160 * time.Millisecond,
		320 * time.Millisecond, 640 * time.Millisecond, 1280 * time.Millisecond, 2 * time.Second, 2 * time.Second,
	}
	var waits []time.Duration
	if err := locks.underLock(ctx, func(tx pgx.Tx) error {
		wait, err := lockTimeout(ctx, tx)
		if err != nil {
			return err
		}
		if waits = append(waits, wait); len(waits) < len(want) {
			return refused
		}
		return nil
	}, nothing); err != nil {
		t.Fatalf("take the lock after %d refused tries: %v", len(want)-1, err)
	}
	if !slices.Equal(waits, want) {
		t.Errorf("the room's tries waited %v for the lock, want %v", waits, want)
	}
}

func lockTimeout(ctx context.Context, tx pgx.Tx) (time.Duration, error) {
	var milliseconds int64
	err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&milliseconds)
	return time.Duration(milliseconds) * time.Millisecond, err
}
