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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// shortRetry is the retry delay of the consumer tests that send an event back: it comes back at
// once, where production's 10 s would make each such test wait out every send-back.
// TestRunnerConsumerKeepsProductionsTimersWhenNoneIsSet holds production's timers.
const shortRetry = 200 * time.Millisecond

// The poison bound is 3 failed applies however many readers share the durable, as Dispatch's two
// replicas do: the count lives in the store. With one reader and with two readers taking turns, the
// poisoned event is parked at its third failed apply. Regression test from Review11351Final's probe.
func TestRunnerConsumerSharesThePoisonBoundAcrossReaders(t *testing.T) {
	for _, readers := range []int{1, 2} {
		name := "one reader"
		if readers == 2 {
			name = "two readers"
		}
		t.Run(name, func(t *testing.T) {
			r := newRunnerConsumerRig(t)
			reader := func() *mergebot.RunnerConsumer {
				c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
					ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute, RetryDelay: shortRetry,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := c.Register("started", func(context.Context, pgx.Tx, mergebot.RunnerConsumerEvent) error {
					return errors.New("planted poison")
				}); err != nil {
					t.Fatal(err)
				}
				if err := c.Bind(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				return c
			}
			all := make([]*mergebot.RunnerConsumer, readers)
			for i := range all {
				all[i] = reader()
			}
			r.publish(t, "started", "run-bad")
			failed := 0
			for i := range 8 {
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				err := all[i%readers].ReadOne(ctx)
				cancel()
				var parked int
				if qerr := r.pool.QueryRow(t.Context(), `select count(*) from merge_bot_runner_events_parked`).Scan(&parked); qerr != nil {
					t.Fatal(qerr)
				}
				if err == nil && parked == 1 {
					t.Logf("parked at failed apply %d (reader %d)", failed+1, i%readers)
					if failed+1 > 3 {
						t.Fatalf("the poisoned event failed %d applies before it was parked, want 3", failed+1)
					}
					return
				}
				if err == nil {
					t.Fatalf("read %d returned no error and parked nothing", i)
				}
				failed++
				t.Logf("failed apply %d on reader %d: %v", failed, i%readers, err)
			}
			t.Fatalf("the poisoned event was not parked after %d failed applies", failed)
		})
	}
}

// A handler whose Postgres connection is lost while it runs, as a database restart or failover ends
// every live backend, three times on one event: the loss is the store's, not the event's, so it never
// counts toward the bound, and the event applies on the fourth delivery with nothing parked.
// Regression test from Review11351Deep's probe.
func TestRunnerConsumerParksNothingForAHandlerConnectionLoss(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute, RetryDelay: shortRetry,
	})
	if err != nil {
		t.Fatal(err)
	}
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
	if parked != 0 || writes != 1 {
		t.Fatalf("a lost database connection in the handler parked the event: parked %d, writes %d", parked, writes)
	}
}

// An event whose handler hangs until its deadline goes back to the durable after the retry delay,
// not after the two-minute acknowledgement wait, and its third failed apply parks it: one row with
// its stream's identity and sequence, subject, payload, delivery count and last error, counted. The
// unavailable event behind it applies within the consumer's worst wait, poisonBound (3) times the
// deadline and the delay. Once its cause is removed, a replay applies the parked event through the
// same handler and removes its row.
func TestRunnerConsumerParksAPoisonedEventAndReplaysIt(t *testing.T) {
	r := newRunnerConsumerRig(t)
	registry := metrics.New()
	const counter = "envoy_dispatch_merge_bot_runner_events_parked_total"
	// The applies take 3 deadlines and 2 delays, so the worst wait leaves one delay, 1 s, of margin.
	const deadline, delay = 2 * time.Second, time.Second
	worstWait := 3 * (deadline + delay)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
		RetryDelay: delay, HandlerDeadline: deadline,
		Parked: registry.NewCounter(counter, "Runner events parked after their last failed apply"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var poisoned atomic.Bool
	poisoned.Store(true)
	write := func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		if event.Runner.RunID == "run-bad" && poisoned.Load() {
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
	published := time.Now()
	r.publish(t, "started", "run-bad")
	r.publish(t, "unavailable", "run-good")
	testwait.Until(t, "the unavailable event behind the poisoned one to apply", func() (string, bool) {
		running()
		if waited := time.Since(published); waited > worstWait {
			t.Fatalf("the unavailable event behind a poisoned one did not apply within %s (%s)", worstWait, waited.Round(time.Millisecond))
		}
		writes, _ := r.counts(t)
		return fmt.Sprintf("%d handler writes", writes), writes == 1
	})
	t.Logf("the unavailable event applied %s after the poisoned one was published", time.Since(published).Round(time.Millisecond))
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

// A store error is the store's, not the event's: with the consumer's database unreachable until the
// event has failed three applies, poisonBound of them, the event goes back to the durable each time,
// and once the database is back it applies, with no parked row.
func TestRunnerConsumerParksNothingForADatabaseOutage(t *testing.T) {
	r := newRunnerConsumerRig(t)
	database, link := cuttableDatabase(t, r.pool)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(database.Pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute, RetryDelay: shortRetry,
	})
	if err != nil {
		t.Fatal(err)
	}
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
	// The durable delivers the event a fourth time only once its third apply has failed and been sent
	// back.
	testwait.Until(t, "the event's fourth delivery, after three failed applies", func() (string, bool) {
		running()
		info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d deliveries", info.Delivered.Consumer), info.Delivered.Consumer >= 4
	})
	running()
	link.restore()
	r.awaitWrites(t, 1, running)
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
