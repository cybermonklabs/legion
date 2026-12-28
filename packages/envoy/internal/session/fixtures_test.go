package session

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	envoyclock "github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func givenUpOptions(t testing.TB) []bus.ConnectOption {
	t.Helper()
	wait := untilGiveUp(t)
	return []bus.ConnectOption{
		bus.WithStartHangGuard(wait),
		bus.WithRequestWait(wait),
		bus.WithClock(givenUpStartClock(t)),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())),
	}
}

func givenUpWallOptions(t testing.TB) []bus.ConnectOption {
	t.Helper()
	wait := untilGiveUp(t)
	return []bus.ConnectOption{
		bus.WithStartHangGuard(wait),
		bus.WithRequestWait(wait),
		bus.WithBucketReadTimeout(wait),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())),
	}
}

func givenUpStartClock(t testing.TB) envoyclock.Clock {
	return startClockAtGiveUp{Clock: clocktest.TimeoutsAtGiveUp(t, envoyclock.Real()), t: t}
}

type startClockAtGiveUp struct {
	envoyclock.Clock
	t testing.TB
}

func (c startClockAtGiveUp) WithTimeoutCause(ctx context.Context, _ time.Duration, cause error) (context.Context, context.CancelFunc) {
	end, bounded := testwait.GiveUpAt(c.t)
	if !bounded {
		return context.WithCancel(ctx)
	}
	return c.WithDeadlineCause(ctx, end, cause)
}

func jetStreamUntilGiveUp(t testing.TB, conn *natsgo.Conn) (natsgo.JetStreamContext, error) {
	t.Helper()
	return conn.JetStream(natsgo.MaxWait(untilGiveUp(t)))
}

func newJetStreamUntilGiveUp(t testing.TB, conn *natsgo.Conn) (jetstream.JetStream, error) {
	t.Helper()
	return jetstream.New(conn, jetstream.WithDefaultTimeout(untilGiveUp(t)))
}

func givenUpRegistryOptions(t testing.TB) []SessionRegistryOption {
	t.Helper()
	now := registryNow(t)
	return []SessionRegistryOption{
		WithSessionReplicas(1),
		WithSessionRequestWait(untilGiveUp(t)),
		WithSessionClock(now),
		withSessionTimerClock(clocktest.New(now())),
	}
}

type steppedClock struct {
	start time.Time
	reads atomic.Int64
}

func (c *steppedClock) now() time.Time {
	return c.start.Add(time.Duration(c.reads.Add(1)) * time.Millisecond)
}

var registryClocks sync.Map

func registryNow(t testing.TB) func() time.Time {
	t.Helper()
	test, _, _ := strings.Cut(t.Name(), "/")
	held, shared := registryClocks.LoadOrStore(test, &steppedClock{start: time.Now()})
	if !shared {
		t.Cleanup(func() { registryClocks.Delete(test) })
	}
	return held.(*steppedClock).now
}

func givenUpRegistry(t *testing.T, client *bus.Client, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append(givenUpRegistryOptions(t), options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	return r
}

func givenUpKnownOptions(t testing.TB) []KnownSessionsOption {
	t.Helper()
	wait := untilGiveUp(t)
	return []KnownSessionsOption{WithKnownSessionOpenWait(wait), WithKnownSessionServeWait(wait)}
}

type watcherOwner interface {
	watch() *kvwatch.Watcher
	installWatcher(*kvwatch.Watcher)
}

func rebuildWatcher(t *testing.T, owner watcherOwner, kv bus.KeyValue, cache kvwatch.Cache, options ...kvwatch.Option) {
	t.Helper()
	previous := owner.watch()
	previous.End(testwait.Context(t))
	rebuilt := kvwatch.New(previous.Name(), kv, cache, append([]kvwatch.Option{kvwatch.WithRequestWait(previous.RequestWait())}, options...)...)
	owner.installWatcher(rebuilt)
	rebuilt.Start()
	awaitFollowing(t, "the rebuilt watcher's first read to complete", rebuilt)
	if err := rebuilt.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("the rebuilt watcher to report that its first read ended: %v", err)
	}
}

func awaitFollowing(t *testing.T, what string, w *kvwatch.Watcher) {
	t.Helper()
	if err := w.WaitFollowing(testwait.Context(t)); err != nil {
		t.Fatalf("wait for %s: %v", what, err)
	}
	waitFor(t, what+", and Following to answer true", w.Following)
}

func (r *SessionRegistry) watch() *kvwatch.Watcher {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.watcher
}

func (r *SessionRegistry) installWatcher(w *kvwatch.Watcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.watcher = w
}

func (s *KnownSessions) installWatcher(w *kvwatch.Watcher) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.watcher = w
}
