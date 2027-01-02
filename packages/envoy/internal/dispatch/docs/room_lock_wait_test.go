package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"golang.org/x/sync/semaphore"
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
			finished <- service.roomReread.locks.underLock(ctx, "the test's wait for the room lock", func(tx pgx.Tx) error {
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
			}, func(context.Context, pgx.Tx) error {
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
	locks := newRoomLockWaits(database, slog.Default)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	retrying := make(chan struct{}, rooms)
	ended := make(chan error, rooms)
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	nothing := func(pgx.Tx) error { return nil }
	held := func(context.Context, pgx.Tx) error { return nil }
	for range rooms {
		waiting.Go(func() {
			first := true
			ended <- locks.underLock(ctx, "a retrying room's test work", func(pgx.Tx) error {
				if first {
					first = false
					return &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
				}
				retrying <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}, held)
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
	waiting.Go(func() { free <- locks.underLock(ctx, "a new room's test work", nothing, held) })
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

func TestHeldRoomWorkEndsFiveSecondsAfterItsTransactionBegan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	for _, row := range []struct {
		name     string
		heldFor  time.Duration
		minDelay time.Duration
	}{
		{name: "a free lock"},
		{name: "a lock released just before its wait ends", heldFor: lockWaitSliceMax - 200*time.Millisecond, minDelay: lockWaitSliceMax / 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			room := createDocument(t, database, "# Bound\n")
			released := make(chan struct{})
			if row.heldFor == 0 {
				close(released)
			} else {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the room lock holder: %v", err)
				}
				if err := lockDocumentRoom(ctx, holder, room); err != nil {
					_ = holder.Rollback(context.Background())
					t.Fatalf("hold the room lock: %v", err)
				}
				go func() {
					defer close(released)
					time.Sleep(row.heldFor)
					_ = holder.Rollback(context.Background())
				}()
				defer testwait.Receive(t, "the room lock holder to let go", released)
			}

			var delay, ended time.Duration
			err := service.roomReread.locks.underLock(poolguard.WithTransactionTracking(ctx), "the test's held work", func(tx pgx.Tx) error {
				return lockDocumentRoom(ctx, tx, room)
			}, func(ctx context.Context, tx pgx.Tx) error {
				var age float64
				if err := tx.QueryRow(ctx, `select extract(epoch from clock_timestamp() - now())::float8`).Scan(&age); err != nil {
					return fmt.Errorf("read how long the held work's transaction has run: %w", err)
				}
				delay = time.Duration(age * float64(time.Second))
				began := time.Now()
				select {
				case <-ctx.Done():
				case <-time.After(store.ServerTransactionBound + 3*time.Second):
				}
				ended = delay + time.Since(began)
				return ctx.Err()
			})
			if delay < row.minDelay {
				t.Fatalf("the held work began %s into its transaction, want at least %s, so the lock wait did not count and this case proves nothing", delay, row.minDelay)
			}
			if ended < store.ServerTransactionBound-250*time.Millisecond || ended > store.ServerTransactionBound+500*time.Millisecond {
				t.Fatalf("the held work ended %s after its transaction began (%s of it waiting for the lock), want %s", ended, delay, store.ServerTransactionBound)
			}
			if !errors.Is(err, store.ErrLimitReached) {
				t.Fatalf("the held work that its bound ended answered %v, want store.ErrLimitReached", err)
			}

			probe, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the probe of the room lock: %v", err)
			}
			defer probe.Rollback(context.Background())
			var free bool
			if err := probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, room).Scan(&free); err != nil {
				t.Fatalf("probe the room lock: %v", err)
			}
			if !free {
				t.Fatal("the room lock was still held after its held work ended at its bound")
			}
		})
	}
}

func TestARoomLockWaitBeginsItsTransactionInsideTheBound(t *testing.T) {
	t.Parallel()
	refused := errors.New("the begin is refused")
	var deadline time.Time
	var bounded bool
	locks := &roomLockWaits{
		begin: func(ctx context.Context) (pgx.Tx, error) {
			deadline, bounded = ctx.Deadline()
			return nil, refused
		},
		logger:    slog.Default,
		lockWaits: semaphore.NewWeighted(lockWaitPlaces),
		retries:   semaphore.NewWeighted(lockRetryPlaces),
	}
	before := time.Now()
	_, err := locks.tryUnderLock(context.Background(), lockWaitSlice, "the test's room work", nil, nil)
	after := time.Now()
	if !errors.Is(err, refused) {
		t.Fatalf("tryUnderLock = %v, want the begin's refusal", err)
	}
	if !bounded || deadline.Before(before.Add(store.ServerTransactionBound)) || deadline.After(after.Add(store.ServerTransactionBound)) {
		t.Errorf("BEGIN ran with deadline %v (set %v), want %s after the attempt started", deadline, bounded, store.ServerTransactionBound)
	}
}

func TestARetryingRoomDoublesItsLockWaitUpToTheLongest(t *testing.T) {
	t.Parallel()
	locks := newRoomLockWaits(storetest.Open(t), slog.Default)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	refused := &pgconn.PgError{Code: pgerrcode.LockNotAvailable}
	nothingHeld := func(context.Context, pgx.Tx) error { return nil }
	front := make(chan struct{})
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	waiting.Go(func() {
		first := true
		_ = locks.underLock(ctx, "another room's test work", func(pgx.Tx) error {
			if first {
				first = false
				return refused
			}
			close(front)
			<-ctx.Done()
			return ctx.Err()
		}, nothingHeld)
	})
	testwait.Receive(t, "another room to retry at the front of the queue", front)
	want := []time.Duration{
		10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, 160 * time.Millisecond,
		320 * time.Millisecond, 640 * time.Millisecond, 1280 * time.Millisecond, 2 * time.Second, 2 * time.Second,
	}
	var waits []time.Duration
	if err := locks.underLock(ctx, "the retrying room's test work", func(tx pgx.Tx) error {
		wait, err := lockTimeout(ctx, tx)
		if err != nil {
			return err
		}
		if waits = append(waits, wait); len(waits) < len(want) {
			return refused
		}
		return nil
	}, nothingHeld); err != nil {
		t.Fatalf("take the lock after %d refused tries: %v", len(want)-1, err)
	}
	if !slices.Equal(waits, want) {
		t.Errorf("the room's tries waited %v for the lock, want %v", waits, want)
	}
}

func TestHeldRoomWorkWaitsOnATableLockPastTheRoomLockSlice(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	ctx := testwait.Context(t)
	room := createDocument(t, database, "# Held past the slice\n")
	holder := holdBackgroundPGLock(t, database, "lock table doc_updates in access exclusive mode")
	holderPID := store.BackendPID(holder)
	answered := make(chan error, 1)
	go func() {
		answered <- service.roomReread.locks.underLock(poolguard.WithTransactionTracking(ctx), "the test's held read", func(tx pgx.Tx) error {
			return lockDocumentRoom(ctx, tx, room)
		}, func(ctx context.Context, tx pgx.Tx) error {
			var updates int
			return tx.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, room).Scan(&updates)
		})
	}()
	observing := poolguard.ForConcurrentWorker(ctx)
	testwait.Until(t, "the held read to wait behind the table lock", func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the held read ended while another transaction held doc_updates: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(observing, `
			select exists (select 1 from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))
		`, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the backends that wait on the table lock: %v", err)
		}
		return waiting, waiting
	})
	const held = 20 * lockWaitSlice
	if err, ended := testwait.Within(answered, held); ended {
		t.Fatalf("the held read ended within %s while another transaction held doc_updates: %v", held, err)
	}
	releaseBackgroundPGLock(t, holder)
	if err := testwait.Receive(t, "the held read to end once the table lock is free", answered); err != nil {
		t.Fatalf("the held read answered %v once the table lock was free, want nil", err)
	}
}

func lockTimeout(ctx context.Context, tx pgx.Tx) (time.Duration, error) {
	var milliseconds int64
	err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&milliseconds)
	return time.Duration(milliseconds) * time.Millisecond, err
}
