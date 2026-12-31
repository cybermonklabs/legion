package roomwork_test

import (
	"context"
	"errors"
	"fmt"
	"math"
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

func TestAQueueWithTheLargestLimitRunsEachKeyItTakes(t *testing.T) {
	t.Parallel()
	const keys = 12
	queue := runHeldQueue(t, math.MaxInt)
	for i := range keys {
		queue.requireKept(t, fmt.Sprint(i), i)
	}
	queue.endRuns(t, keys)
	ran := map[string]bool{}
	for range keys {
		run := testwait.Receive(t, "each key of the queue to run", queue.started)
		if want := "[" + run.key + "]"; ran[run.key] || fmt.Sprint(run.work) != want {
			t.Fatalf("%s ran with %v, want one run with %s", run.key, run.work, want)
		}
		ran[run.key] = true
	}
	queue.requireKept(t, "later", keys)
	if run := testwait.Receive(t, "a key put once the others have run", queue.started); run.key != "later" || !slices.Equal(run.work, []int{keys}) {
		t.Fatalf("the run after the others is %s with %v, want later with [%d]", run.key, run.work, keys)
	}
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

func TestTheQueueStopsOnlyOnceASuspendedRunHasReturned(t *testing.T) {
	t.Parallel()
	suspended, acquire := make(chan struct{}), make(chan struct{})
	waited := make(chan error, 1)
	queue := roomwork.New(1, func(_, next int) int { return next }, func(ctx context.Context, _, _ int) {
		waited <- roomwork.Wait(ctx, func() error {
			close(suspended)
			<-acquire
			return nil
		})
	})
	ctx, cancel := context.WithCancel(t.Context())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		queue.Run(ctx)
	}()
	if !queue.Put(1, 1) {
		t.Fatal("the empty queue refused a key")
	}
	testwait.Receive(t, "the run to be suspended", suspended)
	cancel()
	close(acquire)
	testwait.Receive(t, "the queue to return once its context ended", returned)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("a wait that got what it waited for as the queue stopped = %v, want nil", err)
		}
	default:
		t.Fatal("the queue returned while its suspended run still ran")
	}
}

func TestSuspendedRoomsLeaveWorkersForAReadPastCapacity(t *testing.T) {
	t.Parallel()
	const limit, held, total = 1_024, 8, 1_100
	waiting := make(chan struct{}, held)
	performed := make(chan int, total)
	release := make(chan struct{})
	queue := roomwork.New(limit, func(_, next int) int { return next },
		func(ctx context.Context, key, _ int) {
			if key < held {
				_ = roomwork.Wait(ctx, func() error {
					waiting <- struct{}{}
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}
			performed <- key
		})
	ctx, cancel := context.WithCancel(t.Context())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		queue.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the queue to end with suspended rooms", returned)
	})
	for key := range held {
		if !queue.Put(key, key) {
			t.Fatal("the queue refused one of its first rooms")
		}
	}
	for range held {
		testwait.Receive(t, "each held room to suspend its worker", waiting)
	}
	enqueued := make(chan error, 1)
	go func() {
		for key := held; key < total; key++ {
			if err := queue.PutWait(ctx, key, key); err != nil {
				enqueued <- err
				return
			}
		}
		enqueued <- nil
	}()
	seen := make(map[int]bool, total)
	for range total - held {
		key := testwait.Receive(t, "a room past the held rooms and the queue's capacity to run", performed)
		if key < held || seen[key] {
			t.Fatalf("room %d ran early or twice", key)
		}
		seen[key] = true
	}
	if err := testwait.Receive(t, "the one read to enqueue every room", enqueued); err != nil {
		t.Fatalf("enqueue the rooms from one read: %v", err)
	}
	close(release)
	for range held {
		key := testwait.Receive(t, "a suspended room to finish", performed)
		if key >= held || seen[key] {
			t.Fatalf("room %d ran twice or instead of a suspended room", key)
		}
		seen[key] = true
	}
}

func TestRunsThatQueueForAWaitPlaceHoldNoWorker(t *testing.T) {
	t.Parallel()
	const group = 8
	for _, end := range []string{"released", "cancelled"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			waitPlaces, release := make(chan struct{}, group), make(chan struct{})
			asked, finished := make(chan int, 2*group), make(chan int, 2*group+1)
			queue := roomwork.New(2*group+1, func(_, next int) int { return next }, func(ctx context.Context, key, _ int) {
				if key < 2*group {
					_ = roomwork.Wait(ctx, func() error {
						asked <- key
						select {
						case waitPlaces <- struct{}{}:
						case <-ctx.Done():
							return ctx.Err()
						}
						defer func() { <-waitPlaces }()
						select {
						case <-release:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					})
				}
				finished <- key
			})
			ctx, cancel := context.WithCancel(t.Context())
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				queue.Run(ctx)
			}()
			testcleanup.Add(t, func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the queue to end", returned)
			})
			put := func(key int) {
				t.Helper()
				if !queue.Put(key, key) {
					t.Fatalf("the queue refused key %d below its limit", key)
				}
			}
			for key := range group {
				put(key)
			}
			testwait.Eventually(t, "the first eight runs to take every wait place", func() bool { return len(waitPlaces) == group })
			for key := group; key < 2*group; key++ {
				put(key)
			}
			for range 2 * group {
				testwait.Receive(t, "all sixteen runs to ask for a wait place", asked)
			}
			put(2 * group)
			if key := testwait.Receive(t, "a key that waits for nothing to run beside them", finished); key != 2*group {
				t.Fatalf("key %d finished while every wait was still held", key)
			}

			if end == "released" {
				close(release)
			} else {
				cancel()
			}
			for range 2 * group {
				testwait.Receive(t, "each of the sixteen runs to finish", finished)
			}
		})
	}
}

func TestAPutWaitingForSpaceEndsWithItsContext(t *testing.T) {
	t.Parallel()
	queue := runHeldQueue(t, 1)
	queue.requireKept(t, "held", 1)
	testwait.Receive(t, "the queue's one room to start", queue.started)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := queue.PutWait(ctx, "past the limit", []int{2}); !errors.Is(err, context.Canceled) {
		t.Fatalf("put with a canceled context = %v, want %v", err, context.Canceled)
	}
}

func TestWorkThatOutlivesItsRunTakesNoPlaceOfTheQueue(t *testing.T) {
	t.Parallel()
	const places = 8
	finish, ended := make(chan struct{}), make(chan struct{}, places)
	ran := make(chan int, places+1)
	queue := roomwork.New(places+1,
		func(_, next int) int { return next },
		func(ctx context.Context, key int, _ int) {
			defer func() { ran <- key }()
			if key == places {
				return
			}
			waiting := make(chan struct{})
			go func() {
				_ = roomwork.Wait(roomwork.Outside(ctx), func() error {
					close(waiting)
					<-finish
					return nil
				})
				ended <- struct{}{}
			}()
			<-waiting
		})
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		queue.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the queue's workers to return", returned)
	})
	for key := range places {
		queue.Put(key, 0)
	}
	for range places {
		testwait.Receive(t, "a run to return before the work that it started", ran)
	}
	close(finish)
	for range places {
		testwait.Receive(t, "the work that outlived its run to end", ended)
	}
	queue.Put(places, 0)
	if key := testwait.Receive(t, "a run after them to get a place", ran); key != places {
		t.Fatalf("the run of key %d returned, want key %d", key, places)
	}
}
