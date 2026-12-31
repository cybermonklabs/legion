//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestAnUnlockedRoomClosesWhileMoreThanEightRoomsWaitForTheirLock(t *testing.T) {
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
	service, server := newTestServiceInstance(t, database)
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
	waits := func(what string, line, memory int) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			inLine, inMemory := database.Pool.WritersWaitingForTest()
			return fmt.Sprintf("%d in line, %d in memory", inLine, inMemory), inLine == line && inMemory == memory
		})
	}
	waits("one held room to stand in Postgres's line for all of them", 1, heldRooms-1)

	markDocumentDeleted(t, database, "DOC-2", closing)
	committed := time.Now()
	deadline := time.NewTimer(lostSignalBound)
	defer deadline.Stop()
	closingIssue := hold("DOC-2")
	service.roomReread.put(roomWorkKey{room: closing}, roomWork{removed: true})
	waits("the closing room to stand in line while its issue is held", 2, heldRooms-1)
	if err := closingIssue.Rollback(ctx); err != nil {
		t.Fatalf("release the closing document's issue: %v", err)
	}
	select {
	case <-alice.Ended:
		t.Logf("the unlocked room's browser socket ended %s after its deletion committed", time.Since(committed))
	case <-deadline.C:
		t.Fatalf("the unlocked room's browser socket stayed open for %s after its deletion committed, behind %d waiting rooms", lostSignalBound, heldRooms)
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
