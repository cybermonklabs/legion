package docs

import (
	"context"
	"maps"
	"math/bits"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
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
	t.Logf("the closing room's first try ended %s after the deletion committed, behind %d retries of the %d held rooms", time.Since(committed), ahead, heldRooms)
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
