//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events/relaytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type relayReceipt struct {
	event events.RelayedEvent
	open  bool
}

func receiveRelayedOn(t *testing.T, fake *relaytest.Clock, database *store.Store, subscription <-chan events.RelayedEvent) events.RelayedEvent {
	t.Helper()
	var receipt relayReceipt
	horizontest.PollInProcess(t, "the relay's next event", database, func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
		}
		fake.StepOwn()
		return false
	})
	if !receipt.open {
		t.Fatal("the relay's subscription ended")
	}
	return receipt.event
}

func receiveRelayedThroughOn(t *testing.T, fake *relaytest.Clock, database *store.Store, subscription <-chan events.RelayedEvent, after, last int64) {
	t.Helper()
	for previous := after; previous != last; {
		id := receiveRelayedOn(t, fake, database, subscription).Event.ID
		if id <= previous {
			t.Fatalf("the relay published %d after %d; it publishes each event once, in id order", id, previous)
		}
		previous = id
	}
}

func untilOn(t *testing.T, fake *relaytest.Clock, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what+" (the deadlines still armed on the relay's clock)", func() ([]time.Time, bool) {
		if holds() {
			return nil, true
		}
		fake.StepOwn()
		return fake.Armed(), false
	})
}

func relayBackends(t *testing.T, database *store.Store, dials *relaytest.ListenerDials) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid from pg_stat_activity where pid = any($1) order by pid`, dials.PIDs())
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	connected, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	return connected
}

func waitRelayStopped(t *testing.T, database *store.Store, relay *events.EventStreamRelay, dials *relaytest.ListenerDials, when string) {
	t.Helper()
	testwait.Returns(t, "every goroutine of the relay to return "+when, relay.AwaitIdleForTest)
	for _, conn := range dials.Dialed() {
		if !conn.IsClosed() {
			t.Fatalf("the relay's listener connection to backend %d is still open %s", conn.PgConn().PID(), when)
		}
	}
	testwait.Until(t, "every backend of the relay's listener connections to exit "+when+" (the backends still connected)", func() ([]int32, bool) {
		connected := relayBackends(t, database, dials)
		return connected, len(connected) == 0
	})
}

func requireResetEndsTheSubscription(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *events.EventStreamRelay, dials *relaytest.ListenerDials, subscription <-chan events.RelayedEvent, what string) {
	t.Helper()
	var receipt relayReceipt
	untilOn(t, fake, "the end of the subscription open across "+what+", whose reader waits on a stream whose next frame can only lie", func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
			return false
		}
	})
	if receipt.open {
		t.Fatalf("the relay published event %d into a subscription open across %s", receipt.event.Event.ID, what)
	}
	waitRelayStopped(t, database, relay, dials, "after "+what+" ended its generation")
}

func requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *events.EventStreamRelay, dials *relaytest.ListenerDials, subscription <-chan events.RelayedEvent, issue string, refilled int64, what string) {
	t.Helper()
	requireResetEndsTheSubscription(t, fake, database, relay, dials, subscription, what)

	reopened, _, head := testserver.SubscribeRelay(t, relay)
	if head != refilled {
		t.Fatalf("a subscription after %s has head %d, want the new log's %d", what, head, refilled)
	}
	next := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, reopened, head, next)
}

// A reset can refill above the old cursor after its check and before the page read. Publishing
// those replacement rows would hide the reset from every later check.
func TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	lifetime, stop := context.WithCancel(t.Context())
	relay := api.NewEventStreamRelayForTest(testserver.DirectServer(deps), lifetime)
	fake := newRelayClock(t, relay, database)
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's goroutines to return once its lifetime ended", relay.Wait)
	})
	var hold atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	releaseHeld := sync.OnceFunc(func() { close(release) })
	relay.AroundPageForTest(func() func() {
		if hold.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
		return nil
	})
	testcleanup.Add(t, releaseHeld)
	dials := testserver.RecordRelayDials(relay, deps)
	subscription, _, opened := testserver.SubscribeRelay(t, relay)
	committed := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	hold.Store(true)
	next := apitest.SeedEvents(t, database, issue, 1, 0)
	untilOn(t, fake, "a relay read held at its page", func() bool {
		select {
		case <-held:
			return true
		default:
			return false
		}
	})

	refill := next + 5
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, value, 'seeded', jsonb_build_object('kind', 'session', 'id', 'seed'), '{}'::jsonb, false, now() - interval '1 hour'
		from generate_series(1, $2::int) as value
	`, issue, refill); err != nil {
		t.Fatalf("refill the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `update issues set last_seq = $2::int where key = $1`, issue, refill); err != nil {
		t.Fatalf("move %s's sequence past the refill: %v", issue, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the reset: %v", err)
	}
	releaseHeld()

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refill,
		fmt.Sprintf("the reset that overtook the relay's held read, after the events it published through %d", committed))
}

// A relay that began on an empty log has no cursor that shows the reset. A page of the new log, read
// up to the horizon of the old one, would hand on an event above a lower one still open, and the
// cursor would then stand above that lower event for good.
func TestARelayThatBeganOnAnEmptyLogReadsNoPageUpToTheHorizonOfAResetLog(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"truncated", `truncate events restart identity cascade`},
		{"deleted with its ids restarted", `delete from events; alter sequence public.events_id_seq restart`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireNoPageUpToTheHorizonOfAResetLog(t, row.sql)
		})
	}
}

func requireNoPageUpToTheHorizonOfAResetLog(t *testing.T, resetSQL string) {
	t.Helper()
	database := storetest.Open(t)
	deps := core.Deps{Store: database}
	reset := func() {
		t.Helper()
		apitest.SeedExec(t, database, "a reset of the event log", resetSQL)
	}
	commit := func(count int) (newest int64) {
		t.Helper()
		apitest.SeedExec(t, database, "events with no owner", `
			insert into events (seq, type, actor, payload, notify)
			select 0, 'seeded', '{"kind":"user","id":"alice"}', '{}', false from generate_series(1, $1::int)
		`, count)
		return apitest.EventHead(t, database)
	}
	reset()
	lifetime, stop := context.WithCancel(t.Context())
	relay := api.NewEventStreamRelayForTest(testserver.DirectServer(deps), lifetime)
	fake := newRelayClock(t, relay, database)
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's goroutines to return once its lifetime ended", relay.Wait)
	})
	held, release := make(chan struct{}), make(chan struct{})
	releaseHeld := sync.OnceFunc(func() { close(release) })
	holdOnce := sync.OnceFunc(func() {
		close(held)
		<-release
	})
	relay.AroundPageForTest(func() func() {
		holdOnce()
		return nil
	})
	testcleanup.Add(t, releaseHeld)
	dials := testserver.RecordRelayDials(relay, deps)
	subscription, _, opened := testserver.SubscribeRelay(t, relay)
	if opened != 0 {
		t.Fatalf("the relay began at event %d, want an empty log", opened)
	}

	old := commit(2)
	untilOn(t, fake, "a relay read held at its page", func() bool {
		select {
		case <-held:
			return true
		default:
			return false
		}
	})
	reset()
	apitest.HoldEventWrite(t, database)
	if high := commit(1); high != old {
		t.Fatalf("the new log's committed event is %d, want the old log's newest %d, above one still open", high, old)
	}
	releaseHeld()
	requireResetEndsTheSubscription(t, fake, database, relay, dials, subscription, "the reset of a log the relay had read no event of")
}
