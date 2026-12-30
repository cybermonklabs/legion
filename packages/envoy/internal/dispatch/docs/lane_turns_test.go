//go:build testhooks

package docs

import (
	"context"
	"slices"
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

func TestOnePendingSweepPerWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	const issue = "DOC-1"
	var rooms [3]string
	for i := range rooms {
		room := createIssueDocument(t, database, 1, "# Reconnect sweep\n")
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load room %s: %v", room, err)
		}
		waitForLandedAppends(t, service, room)
		rooms[i] = room
	}
	if got := len(service.residentLoadedRooms()); got != len(rooms) {
		t.Fatalf("resident rooms before the reconnects = %d, want %d", got, len(rooms))
	}

	earlierOnly, inEverySweep, laterOnly := rooms[0], rooms[1], rooms[2]
	lane, _ := roomRemovalTestLane(t, service)
	markDocumentDeleted(t, database, issue, earlierOnly)
	markDocumentDeleted(t, database, issue, inEverySweep)
	lane.handler.connected(ctx)
	if got := len(lane.queue); got != 1 {
		t.Fatalf("queued continuations after the first reconnect = %d, want 1", got)
	}
	if err := restoreDocument(ctx, database, issue, earlierOnly); err != nil {
		t.Fatalf("restore the room only the first reconnect sees as deleted: %v", err)
	}
	lane.handler.connected(ctx)
	markDocumentDeleted(t, database, issue, laterOnly)
	lane.handler.connected(ctx)
	markDocumentDeleted(t, database, issue, earlierOnly)
	if got := len(lane.queue); got != 1 {
		t.Fatalf("three reconnects must leave one queued continuation, got %d", got)
	}

	for remaining := len(rooms) - 1; remaining >= 0; remaining-- {
		work := lane.pop()
		if work == nil {
			t.Fatalf("the sweep ended with %d of its rooms still open", remaining+1)
		}
		work(ctx)
		if got := len(service.residentLoadedRooms()); got != remaining {
			t.Fatalf("resident rooms after a sweep turn = %d, want %d", got, remaining)
		}
	}
	for _, room := range rooms {
		if service.srv.GetDoc(room) != nil {
			t.Errorf("the reconnect sweep left room %s open", room)
		}
	}
	if got := len(lane.queue); got != 0 {
		t.Fatalf("the sweep left %d extra continuations after visiting all %d distinct rooms", got, len(rooms))
	}
}

func TestTheIssueStateWorkerHandlesOneDocumentPerTurn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	const issue = "DOC-1"
	var rooms [50]string
	for i := range rooms {
		rooms[i] = createIssueDocument(t, database, 1, "# Issue state\n")
	}
	writeIssueClosed(t, database, issue, true)

	var handler roomSyncHandler
	var notified func(context.Context, string)
	for _, candidate := range newRoomSync(service).handlers() {
		for _, channel := range candidate.channels {
			if channel.name == issueOpenChangedChannel {
				handler, notified = candidate, channel.notified
			}
		}
	}
	if notified == nil {
		t.Fatal("no callback is registered for issue state notifications")
	}

	visits := make(map[string]int, len(rooms))
	turnsWithDocuments := make(map[int]struct{}, len(rooms))
	turn, documents, retryAfter := 0, 0, -1
	service.beforeWakeRecords = func(room string) {
		visits[room]++
		turnsWithDocuments[turn] = struct{}{}
		documents++
	}
	handler.nextWake = func() time.Duration {
		turn++
		if documents != 0 && retryAfter == -1 {
			return -time.Nanosecond
		}
		return 0
	}
	handler.woke = func(context.Context) { retryAfter = documents }
	lane := newRoomSyncLane(handler)
	if handler.attach != nil {
		handler.attach(lane)
	}

	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(testwait.Context(t)))
	defer cancel()
	lane.push(func(ctx context.Context) { notified(ctx, issue) })
	var stopWhenDrained func(context.Context)
	checks, drained := 0, false
	stopWhenDrained = func(context.Context) {
		if len(lane.queue) == 0 {
			drained = true
			cancel()
			return
		}
		checks++
		if checks > len(rooms)+1 {
			t.Fatal("the issue-state worker kept queuing work after all document turns were due")
		}
		lane.push(stopWhenDrained)
	}
	lane.push(stopWhenDrained)
	lane.run(ctx)
	if !drained {
		t.Fatal("the issue-state lane stopped before its queued work was drained")
	}

	if retryAfter != 1 {
		t.Errorf("a retry must run between the first two documents; it ran after %d documents (-1 means it did not run)", retryAfter)
	}
	if documents != len(rooms) || len(turnsWithDocuments) != len(rooms) {
		t.Errorf("the issue-state worker handled %d documents in %d turns, want %d documents in %d turns",
			documents, len(turnsWithDocuments), len(rooms), len(rooms))
	}
	for _, room := range rooms {
		if got := visits[room]; got != 1 {
			t.Errorf("issue-state visits to %s = %d, want 1", room, got)
		}
	}
}
