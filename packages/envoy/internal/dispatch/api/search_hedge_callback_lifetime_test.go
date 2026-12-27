package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldSearchHedgeClock struct {
	clock.Clock
	registered, entered, release, completed, stopping chan struct{}
	registrations, calls, completions                 atomic.Int32
	held                                              atomic.Bool
	stop                                              sync.Once
	deadline                                          sync.Once
}

func newHeldSearchHedgeClock() *heldSearchHedgeClock {
	return &heldSearchHedgeClock{
		Clock: clocktest.New(time.Now()), registered: make(chan struct{}),
		entered: make(chan struct{}), release: make(chan struct{}),
		completed: make(chan struct{}), stopping: make(chan struct{}),
	}
}

func (c *heldSearchHedgeClock) AfterFunc(after time.Duration, callback func()) clock.Timer {
	c.registrations.Add(1)
	timer := c.Clock.AfterFunc(after, func() {
		c.held.Store(true)
		c.calls.Add(1)
		callback()
		c.completions.Add(1)
		c.held.Store(false)
		close(c.completed)
	})
	close(c.registered)
	return searchHedgeStopTimer{Timer: timer, clock: c}
}

func (c *heldSearchHedgeClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if c.held.Load() {
		c.deadline.Do(func() { close(c.entered) })
		<-c.release
	}
	return c.Clock.WithDeadline(ctx, at)
}

type searchHedgeStopTimer struct {
	clock.Timer
	clock *heldSearchHedgeClock
}

func (t searchHedgeStopTimer) Stop() bool {
	stopped := t.Timer.Stop()
	t.clock.stop.Do(func() { close(t.clock.stopping) })
	return stopped
}

func TestSearchHedgeCallbackOwnerJoinsAcrossMeaningCompletionAndCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelRequest := range []bool{false, true} {
		name := "meaning answer completes"
		if cancelRequest {
			name = "request is cancelled"
		}
		t.Run(name, func(t *testing.T) {
			const hedge = 100 * time.Millisecond
			serverClock := newHeldSearchHedgeClock()
			release := sync.OnceFunc(func() { close(serverClock.release) })
			defer release()
			world := newHedgeWorldOn(t, hedge, serverClock)
			endSearchStatementsAt(t, world.served, time.Hour)
			meaning, _ := hedgeStatements()
			answerHeld := world.trace.holdRollbackAfter(t, meaning)
			defer answerHeld.release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := aliceSearch(ctx, "/api/v1/search", "q="+hedgeQuery)
			response := httptest.NewRecorder()
			ids, returned := make(chan uint64, 1), make(chan struct{})
			go func() {
				defer close(returned)
				ids <- goroutinetest.ID()
				world.handler.ServeHTTP(response, request)
			}()
			id := testwait.Receive(t, "the real search handler to start", ids)
			testwait.Receive(t, "the meaning answer to be held after rollback", answerHeld.reached())
			testwait.Receive(t, "the real hedge callback registration", serverClock.registered)
			advanced := make(chan struct{})
			go func() {
				defer close(advanced)
				serverClock.Clock.(*clocktest.Fake).Advance(hedge)
			}()
			testwait.Receive(t, "the hedge callback to enter its deadline operation", serverClock.entered)
			if cancelRequest {
				cancel()
			}
			answerHeld.release()
			testwait.Receive(t, "the search owner to stop the already running timer", serverClock.stopping)
			awaitParked(t, "the search's actual callback-owner join", id, workWaitState, "duty.(*Work).Wait", func() string {
				select {
				case <-returned:
					return "the search owner returned while its hedge callback was held"
				default:
					trace := goroutineTrace(id)
					if strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, "runHedgedMeaningSearch") {
						return "the search owner relied on startKeyword's Once lock instead of joining its hedge duty.Work"
					}
					return ""
				}
			})
			release()
			testwait.Receive(t, "the released hedge callback to complete", serverClock.completed)
			testwait.Receive(t, "the fake clock's hedge firing to return", advanced)
			testwait.Receive(t, "the actual search owner to return after its callback", returned)
			if !cancelRequest {
				requireSearchAnswered(t, response, "", world.issue)
			}
			world.served.readWork.Wait()
			if calls, completions := serverClock.calls.Load(), serverClock.completions.Load(); calls != 1 || completions != 1 {
				t.Fatalf("the search hedge ran %d callbacks and completed %d, want one of each", calls, completions)
			}
		})
	}
}

func TestSearchHedgeCallbackOwnerPreventsPendingInvocation(t *testing.T) {
	t.Parallel()
	const hedge = time.Second
	serverClock := newHeldSearchHedgeClock()
	close(serverClock.release)
	world := newHedgeWorldOn(t, hedge, serverClock)
	mark := len(world.trace.recorded())
	response := searchBeforeTheBinaryDeadline(t, world.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
	requireSearchAnswered(t, response, "", world.issue)
	testwait.Receive(t, "the returning search to stop its pending hedge", serverClock.stopping)
	serverClock.Clock.(*clocktest.Fake).Advance(hedge)
	world.served.readWork.Wait()
	if got := serverClock.calls.Load(); got != 0 {
		t.Fatalf("the search's stopped pending hedge ran %d times after its owner returned", got)
	}
	requireMeaningStatementAlone(t, world.trace.recorded()[mark:], "the search after its pending hedge was stopped")
}

func TestSearchHedgeNonPositiveDelayBypassesRegistration(t *testing.T) {
	t.Parallel()
	for _, after := range []time.Duration{0, -time.Second} {
		t.Run(after.String(), func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				serverClock := newHeldSearchHedgeClock()
				close(serverClock.release)
				served := &server{deps: Deps{Clock: serverClock, SearchHedgeAfter: after}}
				_, err := served.runMeaningSearchWithFallback(t.Context(), searchParameters{}, readyEmbedding(nil))
				if !errors.Is(err, errSearchWithoutViewer) {
					t.Fatalf("search with no viewer returned %v, want its validation error", err)
				}
				if got := serverClock.registrations.Load(); got != 0 {
					t.Fatalf("SearchHedgeAfter=%s registered %d hedge callbacks, want none", after, got)
				}
			})
		})
	}
}

func TestSearchHedgeStoppedReadOwnerRejectsKeywordWorkerWithoutHanging(t *testing.T) {
	t.Parallel()
	const hedge = time.Millisecond
	fake := clocktest.New(time.Now())
	world := newHedgeWorldOn(t, hedge, fake)
	meaning, _ := hedgeStatements()
	answerHeld := world.trace.holdRollbackAfter(t, meaning)
	defer answerHeld.release()
	mark := len(world.trace.recorded())
	answered := world.search(t.Context())
	testwait.Receive(t, "the meaning answer to be held before closing keyword-worker admission", answerHeld.reached())
	world.served.readWork.Stop()
	fake.Advance(hedge)
	if workRunning(&world.served.readWork) {
		t.Fatal("the stopped keyword-read owner admitted hedge work")
	}
	answerHeld.release()
	response := testwait.Receive(t, "the search to return after the keyword worker was refused", answered)
	requireSearchAnswered(t, response, "", world.issue)
	requireMeaningStatementAlone(t, world.trace.recorded()[mark:], "the search with a stopped keyword-read owner")
}
