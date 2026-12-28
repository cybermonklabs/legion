package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The background retry holds repairMu through each of its attempts (retryRepair), bounded by
// repairAttemptTimeout; bus.Bounded lets an unanswered bucket lookup end with the attempt.
// A reconnect hook's Rewatch waits for that lock only while its run lasts (LockContext):
// a run that ends first returns at once, so it holds no other hook of the run behind it. That
// holds for a store whose watcher is open, whose move (repairOnce) answers the run's error, and for
// one whose bucket never opened, which only wakes the retry and arms it (armRepairWithin) and
// answers nil. The test holds repairMu as the retry's attempt would, until its cleanup, after
// Rewatch has answered: a Rewatch that waits for the lock never answers, and the wait for its
// answer fails naming it at the test binary's deadline. Nothing moves the store's clock, so a
// Rewatch that sleeps on it, in a sleep that its run's end does not stop, never answers either.
//
// Each case runs three times. In the first the run is over before Rewatch is called: its context is
// cancelled, so for a store whose watcher is open the move's answer is context.Canceled, which
// nothing but that run's end gives (a store whose bucket never opened still answers nil). For the
// open-watcher case, a wait for the lock bounded some other way, by a request's own timeout
// (bus.RequestTimeout) for one, would answer context.DeadlineExceeded instead. In the second the
// run ends while Rewatch waits for the lock: the row cancels the run once Rewatch has asked its
// context for Done, which it does only when it finds the lock held and waits for it
// (ctxlock.Mutex.LockContext), so a Rewatch that checked the run once and then waited on the lock
// alone (Lock) never asks, and the row ends at the test binary's deadline by name. In the third the
// run ends at a deadline of its own, and the open watcher's answer is compared with the run's own
// error once Rewatch has returned: a move that gives up before its run has ended, or that names
// another end, fails. A slow machine fails nothing here: a move that waits for its run's end
// answers with that error, however late.
// If this test fails because it is brittle, delete it.
func TestTheHooksMoveDoesNotWaitOutTheRetrysAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		open    func(t *testing.T) (*KnownSessions, *nats.Conn)
		returns error
	}{
		{
			name: "a store whose watcher is open",
			open: func(t *testing.T) (*KnownSessions, *nats.Conn) {
				client := setupNATS(t)
				known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t), WithKnownSessionReplicas(1), WithKnownSessionTimers(clocktest.New(time.Now())))...)
				if err != nil {
					t.Fatalf("open the known-session store: %v", err)
				}
				t.Cleanup(known.StopWatch)
				cacheReady(t, "the known-session store's first servable read", known)
				if known.watch() == nil {
					t.Fatal("the store has no watcher; the case needs one open")
				}
				return known, client.Conn
			},
			returns: context.Canceled,
		},
		{
			name: "a store whose bucket never opened",
			open: func(t *testing.T) (*KnownSessions, *nats.Conn) {
				seed, public := testnats.User(t)
				grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
				conn, err := testnats.ConnectSeed(t, grant.URL, seed)
				if err != nil {
					t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
				}
				t.Cleanup(conn.Close)
				known, err := OpenKnownSessions(t.Context(), conn,
					WithKnownSessionReplicas(1),
					WithKnownSessionOpenWait(50*time.Millisecond),
					WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))),
					WithKnownSessionTimers(clocktest.New(time.Now())))
				if err != nil {
					t.Fatalf("open the store over a bucket its user may not open: %v", err)
				}
				t.Cleanup(known.StopWatch)
				if known.watch() != nil {
					t.Fatal("the store opened a bucket its user may not open; the case needs none open")
				}
				return known, conn
			},
			returns: nil,
		},
	} {
		for _, ending := range []struct {
			name         string
			whileWaiting bool
			atDeadline   bool
		}{
			{name: "the run over before the call"},
			{name: "the run ending while Rewatch waits for the lock", whileWaiting: true},
			{name: "the run ending at its own deadline", atDeadline: true},
		} {
			t.Run(tc.name+"/"+ending.name, func(t *testing.T) {
				t.Parallel()
				known, conn := tc.open(t)
				known.repairMu.Lock()
				var unlocked bool
				unlock := func() {
					if !unlocked {
						unlocked = true
						known.repairMu.Unlock()
					}
				}
				t.Cleanup(unlock)

				base, end := context.WithCancel(context.Background())
				defer end()
				tc := tc
				if ending.atDeadline {
					var stop context.CancelFunc
					base, stop = context.WithTimeout(base, 100*time.Millisecond)
					defer stop()
					end = func() {}
				}
				run := &askedContext{Context: base, asked: make(chan struct{})}
				if !ending.whileWaiting {
					end()
				}
				started := time.Now()
				rewatched := make(chan error, 1)
				go func() { rewatched <- known.Rewatch(run, conn) }()
				if ending.whileWaiting {
					testwait.Receive(t, "Rewatch to wait for the retry's lock under its run's context", run.asked)
					end()
				}
				err := testwait.Receive(t, "Rewatch to return once its run ended, with the retry's lock held", rewatched)
				if ending.atDeadline && tc.returns != nil {
					tc.returns = base.Err()
				}
				if !errors.Is(err, tc.returns) {
					t.Fatalf("Rewatch returned %v after %s, want %v", err, time.Since(started), tc.returns)
				}
				t.Logf("Rewatch returned %v %s after it began, with the retry's lock held", err, time.Since(started))
			})
		}
	}
}

type askedContext struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func (c *askedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}
