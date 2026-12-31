package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// redeliverRunnerEvent checks the requested delay, then lets the real server
// redeliver without waiting for its wall clock.
func redeliverRunnerEvent(t *testing.T, advance func(time.Duration)) func(*natsgo.Msg, time.Duration, ...natsgo.AckOpt) error {
	t.Helper()
	return func(msg *natsgo.Msg, delay time.Duration, opts ...natsgo.AckOpt) error {
		if delay != 10*time.Second {
			t.Errorf("runner event retry delay = %s, want 10s", delay)
		}
		if advance != nil {
			advance(delay)
		}
		return msg.Nak(opts...)
	}
}

// The poison bound is 3 failed applies however many readers share the durable, as Dispatch's two
// replicas do: the count lives in the store. With one reader and with two readers taking turns, the
// poisoned event is parked at its third failed apply. Regression test from Review11351Final's probe.
func TestRunnerConsumerSharesThePoisonBoundAcrossReaders(t *testing.T) {
	t.Parallel()
	for _, readers := range []int{1, 2} {
		name := "one reader"
		if readers == 2 {
			name = "two readers"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRunnerConsumerRig(t)
			reader := func() *mergebot.RunnerConsumer {
				c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
					ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
				})
				if err != nil {
					t.Fatal(err)
				}
				mergebot.SetRunnerConsumerWaitsForTest(c, nil, redeliverRunnerEvent(t, nil))
				if err := c.Register("started", func(context.Context, pgx.Tx, mergebot.RunnerConsumerEvent) error {
					return errors.New("planted poison")
				}); err != nil {
					t.Fatal(err)
				}
				if err := c.Bind(t.Context()); err != nil {
					t.Fatal(err)
				}
				return c
			}
			all := make([]*mergebot.RunnerConsumer, readers)
			for i := range all {
				all[i] = reader()
			}
			r.publish(t, "started", "run-bad")
			for i := range 3 {
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				err := all[i%readers].ReadOne(ctx)
				cancel()
				var parked int
				if qerr := r.pool.QueryRow(t.Context(), `select count(*) from merge_bot_runner_events_parked`).Scan(&parked); qerr != nil {
					t.Fatal(qerr)
				}
				if i < 2 && (err == nil || parked != 0) {
					t.Fatalf("apply %d on reader %d: error %v, parked %d; want an error and no parked event", i+1, i%readers, err, parked)
				}
				if i == 2 && (err != nil || parked != 1) {
					t.Fatalf("third apply on reader %d: error %v, parked %d; want one parked event and no error", i%readers, err, parked)
				}
			}
		})
	}
}

// A handler whose Postgres connection is lost while it runs, as a database restart or failover ends
// every live backend, three times on one event: the loss is the store's, not the event's, so it never
// counts toward the bound, and the event applies on the fourth delivery with nothing parked.
// Regression test from Review11351Deep's probe.
func TestRunnerConsumerParksNothingForAHandlerConnectionLoss(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	mergebot.SetRunnerConsumerWaitsForTest(c, nil, redeliverRunnerEvent(t, nil))
	var attempts atomic.Int32
	if err := c.Register("started", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		if attempts.Add(1) <= 3 {
			// The server ends this backend, as it ends every backend when it restarts.
			_, err := tx.Exec(ctx, `select pg_terminate_backend(pg_backend_pid())`)
			if err == nil {
				return fmt.Errorf("the planted connection loss did not fail the handler's statement")
			}
			return err
		}
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'started')`, event.Runner.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	running := r.run(t, c)
	r.publish(t, "started", "run-a")
	var writes, parked int
	var lastError string
	testwait.Eventually(t, "the event to apply or be parked", func() bool {
		running()
		writes, _ = r.counts(t)
		_ = r.pool.QueryRow(t.Context(), `select count(*) from merge_bot_runner_events_parked`).Scan(&parked)
		return writes == 1 || parked > 0
	})
	if parked > 0 {
		_ = r.pool.QueryRow(t.Context(), `select last_error from merge_bot_runner_events_parked`).Scan(&lastError)
	}
	t.Logf("attempts %d, writes %d, parked %d, last error %q", attempts.Load(), writes, parked, lastError)
	if parked != 0 || writes != 1 || attempts.Load() != 4 {
		t.Fatalf("handler connection loss: parked %d, writes %d, attempts %d; want 0, 1, 4", parked, writes, attempts.Load())
	}
}

// A statement timeout and a request to cancel answer the same SQLSTATE, 57014, so neither counts
// toward the poison bound; an error the event's own value causes does.
func TestAHandlersErrorIsTheStoresWhenPostgresEndedItsStatementOrItsConnection(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, row := range []struct {
		name string
		fail func(context.Context, pgx.Tx) error
		want bool
	}{
		{name: "a statement timeout", want: true, fail: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local statement_timeout = 1`); err != nil {
				return fmt.Errorf("set the statement timeout: %w", err)
			}
			_, err := tx.Exec(ctx, `select pg_sleep(60)`)
			return err
		}},
		{name: "a request to cancel", want: true, fail: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_cancel_backend(pg_backend_pid()), pg_sleep(60)`)
			return err
		}},
		{name: "a client that left", want: true, fail: func(ctx context.Context, tx pgx.Tx) error {
			_ = storetest.ConnOf(tx).Close(ctx)
			return context.Canceled
		}},
		{name: "a value the event brought", fail: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 'run-a'::bigint`)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			err = row.fail(t.Context(), tx)
			if err == nil {
				t.Fatal("the planted fault did not fail")
			}
			if got := mergebot.StoreFailureForTest(tx, err); got != row.want {
				t.Fatalf("%v is the store's failure = %t, want %t", err, got, row.want)
			}
		})
	}
}

// The handler times out after 20 s and the durable redelivers after 10 s, not
// after the two-minute acknowledgement wait. Three failed applies park the
// event and let the next event apply within the 90 s bound. Replay removes the
// parked event and applies it through the same handler.
func TestRunnerConsumerParksAPoisonedEventAndReplaysIt(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	registry := metrics.New()
	const counter = "envoy_dispatch_merge_bot_runner_events_parked_total"
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
		Parked: registry.NewCounter(counter, "Runner events parked after their last failed apply"),
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New(time.Now())
	mergebot.SetRunnerConsumerWaitsForTest(c, clock.WithTimeout, redeliverRunnerEvent(t, func(delay time.Duration) {
		clock.Advance(delay)
	}))
	hung := make(chan struct{}, 1)
	var poisoned atomic.Bool
	poisoned.Store(true)
	write := func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		if event.Runner.RunID == "run-bad" && poisoned.Load() {
			select {
			case hung <- struct{}{}:
			case <-ctx.Done():
			}
			<-ctx.Done()
			return fmt.Errorf("planted hang: %w", ctx.Err())
		}
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, $2)`, event.Runner.RunID, string(event.Runner.Kind))
		return err
	}
	for _, kind := range []string{"started", "unavailable"} {
		if err := c.Register(kind, write); err != nil {
			t.Fatal(err)
		}
	}
	running := r.run(t, c)
	published := clock.Now()
	wallStart := time.Now()
	r.publish(t, "started", "run-bad")
	r.publish(t, "unavailable", "run-good")
	for attempt := 1; attempt <= 3; attempt++ {
		testwait.Receive(t, fmt.Sprintf("poisoned handler attempt %d", attempt), hung)
		want := clock.Now().Add(20 * time.Second)
		if armed := clock.Armed(); len(armed) != 1 || !armed[0].Equal(want) {
			t.Fatalf("handler timers = %v, want one at %v", armed, want)
		}
		clock.Advance(20 * time.Second)
	}
	testwait.Until(t, "the unavailable event behind the poisoned one to apply", func() (string, bool) {
		running()
		writes, _ := r.counts(t)
		return fmt.Sprintf("%d handler writes", writes), writes == 1
	})
	virtual := clock.Now().Sub(published)
	if virtual != 80*time.Second {
		t.Fatalf("the unavailable event applied after %s on the test clock, want 80s", virtual)
	}
	if total := virtual + time.Since(wallStart); total > 90*time.Second {
		t.Fatalf("the unavailable event took %s including the simulated waits, want at most 90s", total)
	}
	streamID := streamIdentity(t, r.js)
	var stream, subject, lastError string
	var payload []byte
	var sequence, deliveries, parked int64
	if err := r.pool.QueryRow(t.Context(), `select count(*) over (), stream_id, stream_sequence, subject, payload, last_error, deliveries from merge_bot_runner_events_parked`).
		Scan(&parked, &stream, &sequence, &subject, &payload, &lastError, &deliveries); err != nil {
		t.Fatalf("read the parked event: %v", err)
	}
	if parked != 1 || stream != streamID || sequence != 1 || subject != contracts.MergeBotRunSubject("infra", "started") ||
		!strings.Contains(string(payload), "run-bad") || !strings.Contains(lastError, "planted hang: context deadline exceeded") || deliveries != 3 {
		t.Fatalf("parked %d events: %s %d %s, %q after %d deliveries, holding %s", parked, stream, sequence, subject, lastError, deliveries, payload)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("handler writes %d, identity rows %d, want run-good's one each", writes, identities)
	}
	if got := string(registry.Text(counter)); !strings.Contains(got, counter+" 1\n") {
		t.Fatalf("the counter reads %q, want 1", got)
	}

	poisoned.Store(false)
	if applied, err := c.ReplayParked(t.Context(), streamID, 1); err != nil || !applied {
		t.Fatalf("replay the parked event = %t, %v, want applied", applied, err)
	}
	var left int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_bot_runner_events_parked`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("parked rows after the replay: %d, %v, want 0", left, err)
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("after the replay: handler writes %d, identity rows %d, want 2 each", writes, identities)
	}
	if _, err := c.ReplayParked(t.Context(), streamID, 1); err == nil {
		t.Fatal("a second replay of the same event succeeded, want no parked event")
	}
}

// An unreachable database fails three applies without using the poison bound.
// After the connection returns, the same event applies and nothing is parked.
func TestRunnerConsumerParksNothingForADatabaseOutage(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	database, link := cuttableDatabase(t, r.pool)
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(database.Pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	var retries atomic.Int32
	mergebot.SetRunnerConsumerWaitsForTest(c, nil, redeliverRunnerEvent(t, func(time.Duration) {
		if retries.Add(1) == 3 {
			link.restore()
		}
	}))
	if err := c.Register("started", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'started')`, event.Runner.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	running := r.run(t, c)
	r.awaitPull(t, running)
	link.cut()
	r.publish(t, "started", "run-a")
	r.awaitWrites(t, 1, running)
	if got := retries.Load(); got != 3 {
		t.Fatalf("retried with the database unavailable %d times, want 3", got)
	}
	var parked int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_bot_runner_events_parked`).Scan(&parked); err != nil || parked != 0 {
		t.Fatalf("parked rows after the outage: %d, %v, want 0", parked, err)
	}
}

// databaseLink is the network between a store cuttableDatabase opened and its database: cut closes
// every connection the store holds and refuses every dial, as a database that stopped does, until
// restore.
type databaseLink struct {
	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func (l *databaseLink) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = true
	for _, conn := range l.conns {
		_ = conn.Close()
	}
	l.conns = nil
}

func (l *databaseLink) restore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
}

// cuttableDatabase is a store on pool's database whose connections cross a databaseLink.
func cuttableDatabase(t *testing.T, pool *store.Pool) (*store.Store, *databaseLink) {
	t.Helper()
	link := &databaseLink{}
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			link.mu.Lock()
			defer link.mu.Unlock()
			if link.down {
				return nil, errors.New("planted outage: the database refuses connections")
			}
			conn, err := dial(ctx, network, address)
			if err == nil {
				link.conns = append(link.conns, conn)
			}
			return conn, err
		}
	}), link
}
