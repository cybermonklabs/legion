package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bucketLookupTraces is the stack traces of goroutine caller and of each goroutine it created, so
// a row sees where the bucket open waits and whether its abandoned lookups and state reads ended.
func bucketLookupTraces(caller uint64) []string {
	header := fmt.Sprintf("goroutine %d ", caller)
	created := fmt.Sprintf(" in goroutine %d\n", caller)
	var found []string
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) || strings.Contains(trace, created) {
			found = append(found, trace)
		}
	}
	return found
}

// startBucketLookup runs call on a goroutine of its own and returns its answer, that goroutine's
// id and join, which waits for call and each goroutine it created to end (bucketLookupTraces).
// Its cleanup ends all the lookup can wait on (cancel, release, hold and conn) before it joins,
// so a row that fails leaves no lookup running.
func startBucketLookup(t *testing.T, conn *nats.Conn, hold *testnats.HandshakeHold, cancel, release func(), call func() error) (<-chan error, uint64, func()) {
	t.Helper()
	answer, started, done := make(chan error, 1), make(chan uint64, 1), make(chan struct{})
	var caller uint64
	join := func() {
		t.Helper()
		wait := testwait.UntilGiveUp(t)
		if t.Failed() {
			wait = testwait.CleanupShare
		}
		if !testwait.Holds(wait, testwait.Poll, func() bool {
			select {
			case <-done:
				return len(bucketLookupTraces(caller)) == 0
			default:
				return false
			}
		}) {
			t.Errorf("the bucket open or its abandoned lookup/state reads did not end after release:\n%s", strings.Join(bucketLookupTraces(caller), "\n\n"))
		}
	}
	t.Cleanup(func() {
		cancel()
		release()
		hold.Cut()
		hold.Release()
		conn.Close()
		join()
	})
	go func() {
		defer close(done)
		started <- goroutinetest.ID()
		answer <- call()
	}()
	caller = testwait.Receive(t, "the bucket open's goroutine id", started)
	return answer, caller, join
}

// awaitBucketLookupLock waits until a goroutine of the lookup on caller (bucketLookupTraces) waits
// for nats.go's lock in frame, so the row acts only once the lookup is held there.
func awaitBucketLookupLock(t *testing.T, caller uint64, frame string) {
	t.Helper()
	testwait.Until(t, "the raw bucket lookup or its connection wait to reach nats.go's lock", func() (string, bool) {
		traces := bucketLookupTraces(caller)
		for _, trace := range traces {
			if strings.Contains(trace, frame) && strings.Contains(trace, "sync.(*RWMutex).RLock") {
				return trace, true
			}
		}
		return strings.Join(traces, "\n\n"), false
	})
}

// TestAKnownBucketLookupEndsOnItsOpenBudget holds the first bucket lookup at nats.go's lock: it
// ends when its budget passes on the open clock, naming the deadline and the reconnect, and its
// late answer creates no bucket. A permitted lookup opens and creates the bucket, and neither
// keeps a budget timer.
func TestAKnownBucketLookupEndsOnItsOpenBudget(t *testing.T) {
	t.Parallel()
	t.Run("a lookup held before its native timer", func(t *testing.T) {
		const budget = 3 * time.Second
		uri := testnats.URL(t)
		hold := testnats.StartHandshakeHold(t, uri)
		conn := testnats.Connect(t, hold.URL())
		t.Cleanup(conn.Close)
		release := hold.HoldWriteLockUnfrozen(t, conn)
		start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer, caller, join := startBucketLookup(t, conn, hold, cancel, release, func() error {
			_, err := openKnownBucket(ctx, conn, fake, 1, budget, knownBucketServeWait)
			return err
		})
		awaitBucketLookupLock(t, caller, "(*js).KeyValue(")
		armed := fake.AwaitArmed(t, "the first bucket lookup's budget", 1)
		if len(armed) != 1 || !armed[0].Equal(start.Add(budget)) {
			t.Fatalf("the first bucket lookup armed deadlines %v, want only %s", armed, start.Add(budget))
		}
		fake.Advance(budget)
		err := testwait.Receive(t, "the bucket lookup to end on its budget while the write remains held", answer)
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, bus.ErrReconnecting) {
			t.Fatalf("the lookup ended with %v, want context.DeadlineExceeded and bus.ErrReconnecting before releasing the write", err)
		}
		testnats.RequireLockHeld(t, conn)
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the abandoned first lookup kept budget timers %v", armed)
		}

		// Let the real missing-bucket answer arrive on a live connection. Closing it first would
		// hide a late create behind a connection error.
		release()
		join()
		if !conn.IsConnected() {
			t.Fatal("the connection is not connected after the released late lookup ended")
		}
		independent := testnats.Connect(t, uri)
		t.Cleanup(independent.Close)
		js, err := independent.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.KeyValue(bus.KnownSessionBucket); !errors.Is(err, nats.ErrBucketNotFound) {
			t.Fatalf("after the late missing-bucket answer, lookup returned %v, want nats.ErrBucketNotFound", err)
		}
	})

	t.Run("a permitted lookup opens and creates its bucket", func(t *testing.T) {
		client := setupNATS(t)
		fake := clocktest.New(time.Now())
		wait := testwait.UntilGiveUp(t)
		known, err := OpenKnownSessions(testwait.Context(t), client.Conn,
			withKnownSessionOpenClock(fake), WithKnownSessionOpenWait(wait), WithKnownSessionServeWait(wait))
		if err != nil {
			t.Fatalf("open a permitted store: %v", err)
		}
		t.Cleanup(known.StopWatch)
		if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("fill the permitted store's cache: %v", err)
		}
		if !known.Opened() {
			t.Fatal("the permitted bucket did not open")
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the completed first lookup kept budget timers %v", armed)
		}
	})
}

func TestDroppedBucketLookupsKeepTheirReconnectName(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{true, false} {
		entrypoint := "bus.OpenKeyValue"
		if first {
			entrypoint = "first known-session lookup"
		}
		t.Run(entrypoint, func(t *testing.T) {
			for _, startedConnected := range []bool{false, true} {
				schedule := "held before completion"
				if startedConnected {
					schedule = "started connected then dropped and cancelled"
				}
				t.Run(schedule, func(t *testing.T) {
					// No JetStream service answers the real lookup, so its send can be observed
					// before the row drops the connection and ends the caller's context.
					_, uri := testnats.StartConfig(t, "", nil, true)
					silent, err := testnats.ConnectSeed(t, uri, "", nats.Name(t.Name()+" silent subscriber"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(silent.Close)
					requests := make(chan struct{}, 1)
					if _, err := silent.Subscribe("$JS.API.STREAM.INFO.KV_"+bus.KnownSessionBucket, func(*nats.Msg) { requests <- struct{}{} }); err != nil {
						t.Fatal(err)
					}
					if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
						t.Fatal(err)
					}
					hold := testnats.StartHandshakeHold(t, uri)
					// nats.go spends Timeout on the first connect's dial and again on its handshake, so
					// half keeps that connect inside the give-up, and HoldReconnectUntilEnded sets the held
					// reconnects' own timeout. testnats.ConnectSeed is not used because it adds NoReconnect.
					conn, err := nats.Connect(hold.URL(), nats.Name(t.Name()), nats.Timeout(testwait.UntilGiveUp(t)/2), nats.ReconnectWait(0), nats.ReconnectJitter(0, 0))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(conn.Close)
					js, err := conn.JetStream(testnats.MaxWait(t))
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithCancel(testwait.Context(t))
					fake := clocktest.New(time.Now())
					budget := testwait.UntilGiveUp(t)
					if !startedConnected {
						t.Cleanup(hold.Release)
						hold.HoldReconnectUntilEnded(t, conn)
					}
					answer, caller, join := startBucketLookup(t, conn, hold, cancel, func() {}, func() error {
						if first {
							_, err := openKnownBucket(ctx, conn, fake, 1, budget, knownBucketServeWait)
							return err
						}
						_, err := bus.OpenKeyValue(ctx, conn, js, bus.KnownSessionBucket)
						return err
					})
					if startedConnected {
						testwait.Receive(t, "the connected bucket lookup to reach the silent server", requests)
						hold.HoldReconnectUntilEnded(t, conn)
					} else if first {
						awaitBucketLookupLock(t, caller, "(*js).KeyValue(")
					} else {
						awaitBucketLookupLock(t, caller, ".waitWhileConnecting(")
					}
					cause := context.Canceled
					if first && !startedConnected {
						fake.AwaitArmedAt(t, "the held first lookup's budget", fake.Now().Add(budget))
						fake.Advance(budget)
						cause = context.DeadlineExceeded
					} else {
						cancel()
					}
					if err := testwait.Receive(t, "the dropped bucket lookup to answer before releasing the handshake", answer); !errors.Is(err, cause) || !errors.Is(err, bus.ErrReconnecting) {
						t.Fatalf("dropped lookup did not keep the reconnect name: %v, want %v and bus.ErrReconnecting", err, cause)
					}
					testnats.RequireLockHeld(t, conn)
					hold.Cut()
					hold.Release()
					conn.Close()
					join()
				})
			}
		})
	}

	t.Run("the start WARN during a held handshake", func(t *testing.T) {
		hold := testnats.StartHandshakeHold(t, testnats.URL(t))
		// nats.go spends Timeout on the first connect's dial and again on its handshake, so half keeps
		// that connect inside the give-up, and HoldReconnectUntilEnded sets the held reconnects' own
		// timeout. testnats.ConnectSeed is not used because it adds NoReconnect.
		conn, err := nats.Connect(hold.URL(), nats.Name(t.Name()), nats.Timeout(testwait.UntilGiveUp(t)/2), nats.ReconnectWait(0), nats.ReconnectJitter(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		t.Cleanup(hold.Release)
		hold.HoldReconnectUntilEnded(t, conn)
		const budget = 3 * time.Second
		fake := clocktest.New(time.Now())
		retry := clocktest.New(time.Now())
		logs := &lockedWriter{}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer, caller, _ := startBucketLookup(t, conn, hold, cancel, func() {}, func() error {
			known, err := OpenKnownSessions(ctx, conn, withKnownSessionOpenClock(fake),
				WithKnownSessionOpenWait(budget), withKnownSessionTimers(retry),
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
			if known != nil {
				known.StopWatch()
			}
			return err
		})
		awaitBucketLookupLock(t, caller, "(*js).KeyValue(")
		fake.AwaitArmedAt(t, "the start's first lookup budget", fake.Now().Add(budget))
		attempt := hold.Attempts()
		fake.Advance(budget)
		if err := testwait.Receive(t, "the degraded store to return during the handshake", answer); err != nil {
			t.Fatal(err)
		}
		warned := logs.Lines("the known-session bucket is not open")
		if !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, "bus: NATS is reconnecting") || !strings.Contains(warned, "bucket="+bus.KnownSessionBucket) || !strings.Contains(warned, "wait=3s") {
			t.Fatalf("the held-handshake start WARN did not name its reconnect, bucket and budget: %s", warned)
		}
		if hold.Attempts() != attempt {
			t.Fatal("the held-handshake attempt count changed before the start WARN was observed")
		}
		testnats.RequireLockHeld(t, conn)
	})
}

// TestAnUnopenedKnownSessionStoreWaitsForNoCache opens the store over a bucket its grant denies
// and checks WaitForCacheReady returns nil while the repair is held and its context is live: a
// store with no watcher has no cache to wait for.
func TestAnUnopenedKnownSessionStoreWaitsForNoCache(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant denies the bucket: %v", err)
	}
	t.Cleanup(conn.Close)
	// Leave the retry clock unmoved so repair cannot acquire repairMu before this test does.
	retry := clocktest.New(time.Now())
	known, err := OpenKnownSessions(testwait.Context(t), conn,
		WithKnownSessionOpenWait(50*time.Millisecond), withKnownSessionTimers(retry))
	if err != nil {
		t.Fatalf("open the store over its denied bucket: %v", err)
	}
	if known == nil {
		t.Fatal("the denied bucket returned no store")
	}
	t.Cleanup(known.StopWatch)
	if known.watch() != nil {
		t.Fatal("the denied bucket has a watcher")
	}
	if err := known.repairMu.LockContext(testwait.Context(t)); err != nil {
		t.Fatalf("hold background repair: %v", err)
	}
	defer known.repairMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var readyErr error
	testwait.Returns(t, "the unopened store's cache gate to return before cancellation or repair release", func() {
		readyErr = known.WaitForCacheReady(ctx)
	})
	if readyErr != nil {
		t.Fatalf("the unopened store's cache gate returned %v, want nil", readyErr)
	}
}
