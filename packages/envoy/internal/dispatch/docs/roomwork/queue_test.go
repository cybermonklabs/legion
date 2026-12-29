package roomwork_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type performed struct {
	key  string
	work []int
}

type heldQueue struct {
	*roomwork.Queue[string, []int]
	started  chan performed
	release  chan struct{}
	returned chan struct{}
	stop     context.CancelFunc
}

func runHeldQueue(t *testing.T, limit int) *heldQueue {
	t.Helper()
	held := &heldQueue{started: make(chan performed, 64), release: make(chan struct{}), returned: make(chan struct{})}
	held.Queue = roomwork.New(limit,
		func(waiting, next []int) []int { return slices.Concat(waiting, next) },
		func(ctx context.Context, key string, work []int) {
			held.started <- performed{key: key, work: work}
			select {
			case <-held.release:
			case <-ctx.Done():
			}
		})
	ctx, cancel := context.WithCancel(context.Background())
	held.stop = cancel
	go func() {
		defer close(held.returned)
		held.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the queue's workers to return", held.returned)
	})
	return held
}

func (h *heldQueue) endRuns(t *testing.T, runs int) {
	t.Helper()
	testwait.Returns(t, fmt.Sprintf("%d runs of the queue's work to end", runs), func() {
		for range runs {
			h.release <- struct{}{}
		}
	})
}

func (h *heldQueue) requireKept(t *testing.T, key string, work int) {
	t.Helper()
	if !h.Put(key, []int{work}) {
		t.Fatalf("the queue refused work %d for %s", work, key)
	}
}

func TestWorkPutWhileItsKeyRunsRunsOnceAfterItWithAllOfIt(t *testing.T) {
	t.Parallel()
	queue := runHeldQueue(t, 4)
	queue.requireKept(t, "a", 1)
	if first := testwait.Receive(t, "a's first work to start", queue.started); !slices.Equal(first.work, []int{1}) {
		t.Fatalf("a's first run took %v, want [1]", first.work)
	}
	queue.requireKept(t, "a", 2)
	queue.requireKept(t, "a", 3)
	queue.requireKept(t, "b", 4)
	if other := testwait.Receive(t, "b's work to start while a's runs", queue.started); other.key != "b" {
		t.Fatalf("%s ran beside a's running work with %v, want b: one key ran twice at once", other.key, other.work)
	}
	queue.endRuns(t, 2)
	if again := testwait.Receive(t, "a's second run", queue.started); again.key != "a" || !slices.Equal(again.work, []int{2, 3}) {
		t.Fatalf("the run after a's first is %s with %v, want a with [2 3]", again.key, again.work)
	}
}

func TestAKeyPastTheLimitIsRefusedAndAHeldKeyIsNot(t *testing.T) {
	t.Parallel()
	const limit, workers = 12, 8
	queue := runHeldQueue(t, limit)
	for i := range limit {
		queue.requireKept(t, fmt.Sprint(i), i)
	}
	for range workers {
		testwait.Receive(t, "each worker to take a key", queue.started)
	}
	if queue.Put("one more", []int{0}) {
		t.Fatalf("the queue took a key past its limit of %d", limit)
	}
	queue.requireKept(t, "0", limit)
	queue.endRuns(t, limit+1)
	testwait.Until(t, "the queue to take a new key once its keys have run", func() (bool, bool) {
		kept := queue.Put("one more", []int{0})
		return kept, kept
	})
}

func TestTheQueueStopsWithWorkStillHeld(t *testing.T) {
	t.Parallel()
	queue := runHeldQueue(t, 4)
	queue.requireKept(t, "a", 1)
	testwait.Receive(t, "a's work to start", queue.started)
	queue.requireKept(t, "a", 2)
	queue.stop()
	testwait.Receive(t, "the queue's workers to return once their context ended", queue.returned)
}
