//go:build testhooks

package readahead_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/events/relaytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	readAheadBound = 500 * time.Millisecond
	timeoutsMetric = "envoy_dispatch_list_read_ahead_timeouts_total"
)

var preparedOrNot = []struct {
	name     string
	prepared bool
}{
	{"on a connection that has not prepared it", false},
	{"on a connection that has prepared it", true},
}

type askedLifetime struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (l *askedLifetime) Done() <-chan struct{} {
	l.once.Do(func() { close(l.asked) })
	return l.Context.Done()
}

func lockEvents(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that locks the event log: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), `lock table events in access exclusive mode`); err != nil {
		t.Fatalf("lock the event log: %v", err)
	}
	return holder
}

func waitingFor(t *testing.T, holder pgx.Tx) int {
	t.Helper()
	waiting, err := storetest.LockWaiters(t.Context(), holder)
	if err != nil {
		t.Fatal(err)
	}
	return waiting
}

type timedOutRead struct {
	served   *store.Store
	proxy    *aborttest.CancelProxy
	held     aborttest.HeldCancel
	holder   pgx.Tx
	stop     context.CancelFunc
	answered chan error
}

// The read stands behind a lock on the event log, its bound has passed, and the cancel that the
// driver sent for it waits in the proxy. A read that answers before it asks for the end of its
// lifetime has not waited for its statement.
func startTimedOutRead(t *testing.T, prepared bool) timedOutRead {
	t.Helper()
	database := storetest.Open(t)
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, store.AbortedStatementBound)
	served := storetest.Reopened(t, database, proxy.Carries(1))
	server := &core.Server{Deps: core.Deps{Store: served}}
	if prepared {
		if _, _, err := core.ServerReadEventsAheadForTest(server, t.Context(), t.Context(), 0, nil, 10); err != nil {
			t.Fatalf("read ahead once: %v", err)
		}
	}
	read := timedOutRead{served: served, proxy: proxy, holder: lockEvents(t, database), answered: make(chan error, 1)}
	fake := clocktest.New(time.Now())
	ctx, cancel := fake.WithTimeout(t.Context(), readAheadBound)
	testcleanup.Add(t, cancel)
	relayLifetime, stop := context.WithCancel(t.Context())
	testcleanup.Add(t, stop)
	read.stop = stop
	lifetime := &askedLifetime{Context: relayLifetime, asked: make(chan struct{})}
	go func() {
		_, _, err := core.ServerReadEventsAheadForTest(server, ctx, lifetime, 0, nil, 10)
		read.answered <- err
	}()
	storetest.WaitForLockWaiters(t, read.holder, 1)
	fake.Advance(readAheadBound)
	read.held = testwait.Receive(t, "the cancel of the late read ahead at the proxy", proxy.Held)
	testwait.UntilBeforeAnswer(t, "it waits for its statement to end", "the late read ahead", read.answered, func() (bool, bool) {
		select {
		case <-lifetime.asked:
			return true, true
		default:
			return false, false
		}
	})
	return read
}

func TestALateReadAheadReturnsOnceItsStatementHasEnded(t *testing.T) {
	t.Parallel()
	for _, row := range preparedOrNot {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := startTimedOutRead(t, row.prepared)
			if waiting := waitingFor(t, read.holder); waiting != 1 {
				t.Fatalf("%d statements wait for the event log while the late read's cancel is held, want its own", waiting)
			}
			read.proxy.Forward(t, read.held)
			if err := testwait.Receive(t, "the late read ahead's answer once its cancel is through", read.answered); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the late read ahead answered %v, want its deadline", err)
			}
			if waiting := waitingFor(t, read.holder); waiting != 0 {
				t.Errorf("%d statements still wait for the event log once the late read ahead has answered, want none", waiting)
			}
		})
	}
}

func TestALateReadAheadReturnsAtOnceWhenTheRelaysLifetimeEnds(t *testing.T) {
	t.Parallel()
	read := startTimedOutRead(t, true)
	read.stop()
	if err := testwait.Receive(t, "the late read ahead's answer once the relay's lifetime has ended", read.answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the late read ahead answered %v, want its deadline", err)
	}
	if taken := read.served.Pool.Stat().AcquiredConns(); taken != 1 {
		t.Errorf("the pool counts %d connections taken as the read answers, want 1: the driver still ends the statement", taken)
	}
	read.proxy.Forward(t, read.held)
}

func timeouts(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(timeoutsMetric)), "\n") {
		if value, found := strings.CutPrefix(line, timeoutsMetric+" "); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %s from %q: %v", timeoutsMetric, line, err)
			}
			return count
		}
	}
	return 0
}

type lateRelay struct {
	*events.EventStreamRelay
	database, served *store.Store
	registry         *metrics.Registry
	fake             *relaytest.Clock
	proxy            *aborttest.CancelProxy
	held             aborttest.HeldCancel
	holder           pgx.Tx
	feed             events.CommittedSubscription
	came             map[int64]int
	stop, letOrdered func()
}

func (r *lateRelay) until(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what+" (the deadlines still armed on the relay's clock)", func() ([]time.Time, bool) {
		if holds() {
			return nil, true
		}
		r.fake.StepOwn()
		return r.fake.Armed(), false
	})
}

func (r *lateRelay) commit(t *testing.T) int64 {
	t.Helper()
	apitest.SeedExec(t, r.database, "an event", `insert into events (seq, type, actor, payload, notify) values (0, 'seeded', '{"kind":"user","id":"alice"}', '{}', false)`)
	return apitest.EventHead(t, r.database)
}

func (r *lateRelay) await(t *testing.T, what string, id int64) {
	t.Helper()
	r.until(t, what, func() bool {
		for len(r.feed.Events) > 0 {
			r.came[(<-r.feed.Events).ID]++
		}
		return r.came[id] > 0
	})
}

// The relay's read ahead stands behind a lock on the event log, its bound has passed, and its cancel
// waits in the proxy. The ordered feed waits for letOrdered, so no statement of its own stands
// behind that lock. The turn that stops for the lock has to be one that a notification woke, since
// another owes no read ahead: so the feed first leaves no gap to look at again.
func startLateRelay(t *testing.T, prepared bool) *lateRelay {
	t.Helper()
	database := storetest.Open(t)
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, store.AbortedStatementBound)
	served := storetest.Reopened(t, database, proxy.Carries(4))
	lifetime, stop := context.WithCancel(t.Context())
	ordered := make(chan struct{})
	relay := &lateRelay{
		EventStreamRelay: api.NewEventStreamRelayForTest(testserver.DirectServer(core.Deps{Store: served}), lifetime),
		database:         database, served: served, registry: metrics.New(), fake: relaytest.NewClock(), proxy: proxy,
		came: map[int64]int{}, stop: stop, letOrdered: sync.OnceFunc(func() { close(ordered) }),
	}
	relay.Count(relay.registry)
	relay.ClockForTest(relay.fake)
	var stopping atomic.Bool
	stopping.Store(!prepared)
	stopped, locked := make(chan struct{}), make(chan struct{})
	waitFor := func(event <-chan struct{}) {
		select {
		case <-event:
		case <-lifetime.Done():
		}
	}
	relay.AroundReadForTest(func() func() {
		select {
		case <-stopped:
			waitFor(ordered)
		default:
		}
		return func() {
			if stopping.CompareAndSwap(true, false) {
				close(stopped)
				waitFor(locked)
			}
		}
	})
	var gapless atomic.Int64
	relay.AfterReadForTest(func(safe int64, gap events.Gap) {
		if gap != events.GapNone {
			safe = 0
		}
		gapless.Store(safe)
	})
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's goroutines to return once its lifetime ended", relay.Wait)
	})
	var err error
	if relay.feed, err = relay.SubscribeCommitted(t.Context(), 1024); err != nil {
		t.Fatalf("subscribe to the relay's committed events: %v", err)
	}
	testcleanup.Add(t, relay.feed.Cancel)
	if prepared {
		first := relay.commit(t)
		relay.await(t, "the first event", first)
		relay.until(t, "a turn that left no gap, and its read ahead", func() bool {
			return gapless.Load() >= first && !relay.StateForTest().ReadingAhead
		})
		stopping.Store(true)
		relay.commit(t)
	}
	relay.until(t, "a turn of the ordered feed to end before its read ahead", func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})
	relay.holder = lockEvents(t, database)
	close(locked)
	storetest.WaitForLockWaiters(t, relay.holder, 1)
	relay.fake.MoveTo(t, "the bound of the read ahead", relay.fake.Now().Add(readAheadBound))
	relay.held = testwait.Receive(t, "the cancel of the late read ahead at the proxy", proxy.Held)
	return relay
}

func TestARelaysReadsAheadRunOneAtATimeAndGoOnOnceTheEventLogIsFree(t *testing.T) {
	t.Parallel()
	for _, row := range preparedOrNot {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := startLateRelay(t, row.prepared)
			for range 20 {
				relay.fake.StepOwn()
				if waiting := waitingFor(t, relay.holder); waiting != 1 {
					t.Fatalf("%d statements wait for the event log while the late read's cancel is held, want its own", waiting)
				}
			}
			if late := timeouts(t, relay.registry); late != 0 || !relay.StateForTest().ReadingAhead {
				t.Errorf("%d read aheads count as late and one runs: %t, want the late one to run until its statement ends", late, relay.StateForTest().ReadingAhead)
			}
			if taken := relay.served.Pool.Stat().AcquiredConns(); taken != 1 {
				t.Errorf("the pool counts %d connections taken, want the late read's alone", taken)
			}

			if err := relay.holder.Rollback(t.Context()); err != nil {
				t.Fatalf("let the event log go: %v", err)
			}
			relay.proxy.Forward(t, relay.held)
			relay.letOrdered()
			release := apitest.HoldEventWrite(t, relay.database)
			ahead := relay.commit(t)
			relay.await(t, "an event above an open write, once the event log is free", ahead)
			if published := relay.StateForTest().Published; published >= ahead {
				t.Errorf("the ordered feed published through event %d, want below %d: nothing held the horizon back", published, ahead)
			}
			if late := timeouts(t, relay.registry); late != 1 {
				t.Errorf("%d read aheads count as late, want 1", late)
			}
			release()
			last := relay.commit(t)
			relay.until(t, "the ordered feed to publish the last event", func() bool { return relay.StateForTest().Published >= last })
			relay.await(t, "the last event", last)
			relay.until(t, "every connection to be back in the pool", func() bool {
				return !relay.StateForTest().ReadingAhead && relay.served.Pool.Stat().AcquiredConns() == 0
			})
			for id, count := range relay.came {
				if count != 1 {
					t.Errorf("event %d came %d times, want once", id, count)
				}
			}
		})
	}
}

func TestARelayStopsWhileItsLateReadAheadStillEnds(t *testing.T) {
	t.Parallel()
	relay := startLateRelay(t, false)
	relay.stop()
	testwait.Returns(t, "the relay's goroutines to return once its lifetime ended", relay.Wait)
	if taken := relay.served.Pool.Stat().AcquiredConns(); taken != 1 {
		t.Errorf("the pool counts %d connections taken as the relay stops, want 1: the driver still ends the late read", taken)
	}
	relay.proxy.Forward(t, relay.held)
}
