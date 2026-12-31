//go:build testhooks

package docs

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestARetryDueDuringWokeRunsBeforeQueuedWork(t *testing.T) {
	t.Parallel()
	firstStarted := make(chan struct{}, 1)
	secondDue := make(chan struct{})
	releaseFirst := make(chan struct{})
	turns := make(chan string, 3)
	retry := 0
	lane := newRoomSyncLane(roomSyncHandler{
		nextWake: func() time.Duration {
			switch retry {
			case 0:
				return -time.Nanosecond
			case 1:
				select {
				case <-secondDue:
					return -time.Nanosecond
				default:
					return time.Hour
				}
			default:
				return 0
			}
		},
		woke: func(ctx context.Context) {
			retry++
			if retry == 1 {
				turns <- "first retry"
				firstStarted <- struct{}{}
				select {
				case <-releaseFirst:
				case <-ctx.Done():
				}
				return
			}
			turns <- "second retry"
		},
	})
	lane.push(func(context.Context) { turns <- "queued work" })
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{}, 1)
	go func() {
		lane.run(ctx)
		stopped <- struct{}{}
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the lane to stop", stopped)
	}()

	testwait.Receive(t, "the first retry to enter woke", firstStarted)
	close(secondDue)
	close(releaseFirst)
	var got []string
	for range 3 {
		got = append(got, testwait.Receive(t, "the next lane turn", turns))
	}
	if want := []string{"first retry", "second retry", "queued work"}; !slices.Equal(got, want) {
		t.Fatalf("the second retry must run before the queued work: turns = %q, want %q", got, want)
	}
}

func TestRereadAsksLeaveOnePendingPassThatClosesEachRemovedRoomOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	const issue = "DOC-1"
	var rooms [3]string
	for i := range rooms {
		room := createIssueDocument(t, database, 1, "# Reread pass\n")
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load room %s: %v", room, err)
		}
		waitForLandedAppends(t, service, room)
		rooms[i] = room
	}
	if got := len(service.residentLoadedRooms()); got != len(rooms) {
		t.Fatalf("resident rooms before the asks = %d, want %d", got, len(rooms))
	}

	earlierOnly, inEveryAsk, laterOnly := rooms[0], rooms[1], rooms[2]
	markDocumentDeleted(t, database, issue, earlierOnly)
	markDocumentDeleted(t, database, issue, inEveryAsk)
	service.Reread()
	if got := len(service.roomReread.asked); got != 1 {
		t.Fatalf("pending passes after the first ask = %d, want 1", got)
	}
	if err := restoreDocument(ctx, database, issue, earlierOnly); err != nil {
		t.Fatalf("restore the room only the first ask sees as deleted: %v", err)
	}
	service.Reread()
	markDocumentDeleted(t, database, issue, laterOnly)
	service.Reread()
	markDocumentDeleted(t, database, issue, earlierOnly)
	if got := len(service.roomReread.asked); got != 1 {
		t.Fatalf("three asks must leave one pending pass, got %d", got)
	}
	<-service.roomReread.asked

	started := time.Now()
	current, err := service.readResidentRooms(ctx)
	if err != nil {
		t.Fatalf("read the resident rooms for the pending pass: %v", err)
	}
	due := make(map[string]int, len(rooms))
	for remaining := len(rooms) - 1; len(current) > 0; remaining-- {
		room := current[0]
		current = current[1:]
		work, owed := service.roomWorkOf(room, started)
		if !owed || !work.removed {
			t.Fatalf("the pass owes room %s %+v (due %v), want its removal", room.Room, work, owed)
		}
		due[room.Room]++
		service.roomReread.perform(ctx, roomWorkKey{room: room.Room}, work)
		if got := len(service.residentLoadedRooms()); got != remaining {
			t.Fatalf("resident rooms after a removal of the pass = %d, want %d", got, remaining)
		}
	}
	for _, room := range rooms {
		if due[room] != 1 {
			t.Errorf("the pass owed room %s's removal %d times, want once", room, due[room])
		}
		if service.srv.GetDoc(room) != nil {
			t.Errorf("the pass left room %s open", room)
		}
	}
	if got := len(service.roomReread.asked); got != 0 {
		t.Fatalf("the pass left %d further passes pending after it read all %d rooms", got, len(rooms))
	}
}

func TestRemovalWorkDoesNotWaitForAnIssuesDocuments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	const issue = "DOC-1"
	var rooms [50]string
	for i := range rooms {
		rooms[i] = createIssueDocument(t, database, 1, "# Issue state\n")
	}
	removed := createIssueDocument(t, database, 2, "# Removed\n")
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	if err := service.warmLiveDocument(ctx, removed); err != nil {
		t.Fatalf("load the room of the document to remove: %v", err)
	}
	waitForLandedAppends(t, service, removed)
	markDocumentDeleted(t, database, "DOC-2", removed)
	writeIssueClosed(t, database, issue, true)

	unloaded := make(chan struct{})
	var unloadOnce sync.Once
	unload := service.srv.OnUnloadDocument
	service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
		unload(ctx, room)
		if room == removed {
			unloadOnce.Do(func() { close(unloaded) })
		}
	}
	var mu sync.Mutex
	visits := make(map[string]int, len(rooms))
	firstVisit := make(chan struct{})
	removedDuringFirst := make(chan bool, 1)
	service.beforeWakeRecords = func(room string) {
		mu.Lock()
		visits[room]++
		first := len(visits) == 1 && visits[room] == 1
		mu.Unlock()
		if !first {
			return
		}
		close(firstVisit)
		select {
		case <-unloaded:
			removedDuringFirst <- true
		case <-time.After(10 * time.Second):
			removedDuringFirst <- false
		}
	}

	runRoomWork(t, service)
	service.roomReread.issueChanged(ctx, issue)
	testwait.Receive(t, "the issue's work to reach its first document", firstVisit)
	service.roomReread.roomRemoved(ctx, removed)
	if !testwait.Receive(t, "the issue's first document to end its wait", removedDuringFirst) {
		t.Fatal("the removal of another issue's room waited for the closed issue's documents")
	}
	testwait.Until(t, "the issue's work to visit each of its documents", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(visits), len(visits) == len(rooms)
	})
	mu.Lock()
	defer mu.Unlock()
	for _, room := range rooms {
		if got := visits[room]; got != 1 {
			t.Errorf("issue-state visits to %s = %d, want 1", room, got)
		}
	}
}
