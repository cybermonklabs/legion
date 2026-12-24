package session

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixtures in this file are where a test that does not measure a bound of its bus client, its
// raw JetStream handle, its registry, a watcher it rebuilds or its known-session store holds that
// bound to the test's give-up (untilGiveUp): left at its default, the bound ends a request that a
// loaded machine answers late, and the row fails on correct code. Each fixture reads the give-up
// when it is called; under -timeout 0 none of its bounds has an end.

// givenUpOptions are the bounds of a test's bus client, each held to the test's give-up. The
// request wait (bus.WithRequestWait) bounds the client's own JetStream requests, its flush and
// confirm waits, its shared stream reads and each watcher create, and is the default timeout of
// each jetstream handle the bus opens on the connection (jetStreamOptions). The client's clock
// (bus.WithClock) ends each of its WithTimeout contexts at the give-up and keeps its timers real
// (clocktest.TimeoutsAtGiveUp): a Publish's 5 s bound, each bucket read the bus bounds itself and a
// start's read limits. The acknowledgement clock (bus.WithPublishAcknowledgementClock) does the
// same for a stored publish's 5 s bound. The start's hang guard is armed through WithTimeoutCause,
// which that clock leaves on the real clock, so a start that hangs still ends at the bus's 36 s.
func givenUpOptions(t testing.TB) []bus.ConnectOption {
	t.Helper()
	return []bus.ConnectOption{
		bus.WithRequestWait(untilGiveUp(t)),
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())),
	}
}

// givenUpWallOptions are givenUpOptions for a client on a server the row stops and starts, which
// keeps the real clock (bustest.AnsweredOnTheWallClock): its start must send again a read that a
// stopped server left unanswered, and a read limit held to the give-up never would. Each bucket read
// the bus bounds itself ends at the give-up through bus.WithBucketReadTimeout in place of the client
// clock.
func givenUpWallOptions(t testing.TB) []bus.ConnectOption {
	t.Helper()
	wait := untilGiveUp(t)
	return []bus.ConnectOption{
		bus.WithRequestWait(wait),
		bus.WithBucketReadTimeout(wait),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())),
	}
}

// givenUpClient is setupNATS's client with givenUpOptions, and options after them, which win.
func givenUpClient(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return setupNATS(t, append(givenUpOptions(t), options...)...)
}

// jetStreamUntilGiveUp is the raw JetStream context through which a row creates, deletes or reads
// its session bucket outside a registry: agelessSessionBucket's create, and a bucket a row deletes
// and creates again under its registry's watcher, whose records recordCreated reads. Each request
// through it, and through a KeyValue it creates, waits until the test's give-up (untilGiveUp)
// rather than nats.go's own five seconds, which a loaded runner can pass.
func jetStreamUntilGiveUp(t testing.TB, conn *natsgo.Conn) (natsgo.JetStreamContext, error) {
	t.Helper()
	return conn.JetStream(natsgo.MaxWait(untilGiveUp(t)))
}

// newJetStreamUntilGiveUp is jetStreamUntilGiveUp for a jetstream handle: each request through it
// whose context names no deadline waits until the test's give-up (jetstream.WithDefaultTimeout),
// not nats.go's own 5 s, which a loaded runner can pass.
func newJetStreamUntilGiveUp(t testing.TB, conn *natsgo.Conn) (jetstream.JetStream, error) {
	t.Helper()
	return jetstream.New(conn, jetstream.WithDefaultTimeout(untilGiveUp(t)))
}

// givenUpRegistryOptions are the options of a test's session registry. Its request wait
// (WithSessionRequestWait), which every open, read, write, age update and watch through its handle
// waits, is held to the test's give-up rather than its 10 s. It has no TTL, so it creates its
// bucket with no maximum age and no row passes a deadline, and its clock is held at the moment it
// opened (heldClock), so every session it registers stays within its live window: a row's state
// changes only when the test moves a clock, however long the machine takes. Its expiry timer runs
// on a fake nothing moves (withSessionTimerClock): a timer on the wall clock would remove a row at
// a moment of the machine's time, and once the copy stops following its bucket it would arm again
// every unfollowedRecheck for the rest of the test binary. A row that moves a clock, judges an age
// or needs a timer's expiry passes its own clock, TTL or timer clock after these, which then win.
func givenUpRegistryOptions(t testing.TB) []SessionRegistryOption {
	t.Helper()
	held := &heldClock{now: time.Now()}
	return []SessionRegistryOption{
		WithSessionReplicas(1),
		WithSessionRequestWait(untilGiveUp(t)),
		WithSessionTTL(time.Minute),
		WithSessionClock(held.Now),
		withSessionTimerClock(clocktest.New(held.Now())),
	}
}

// givenUpRegistry opens a session registry on client's connection with givenUpRegistryOptions and
// options after them, and stops its watcher when the test ends.
func givenUpRegistry(t *testing.T, client *bus.Client, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append(givenUpRegistryOptions(t), options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	return r
}

// givenUpKnownOptions are the waits of a test's known-session store, each held to the test's
// give-up: each attempt's lookup of the bucket (WithKnownSessionOpenWait), not knownBucketOpenWait's
// 2 s, and every bucket call after the open (WithKnownSessionServeWait), not knownBucketServeWait's
// 10 s. An open answered late would leave the store with no bucket, whose retry runs on the store's
// timer clock, which a test may hold, and whose writes then store nothing.
func givenUpKnownOptions(t testing.TB) []KnownSessionsOption {
	t.Helper()
	wait := untilGiveUp(t)
	return []KnownSessionsOption{WithKnownSessionOpenWait(wait), WithKnownSessionServeWait(wait)}
}

// watcherOwner is a session registry or a known-session store, whose watcher rebuildWatcher
// replaces: watch reads the watcher, and installWatcher writes it under the lock its readers on
// other goroutines take.
type watcherOwner interface {
	watch() *kvwatch.Watcher
	installWatcher(*kvwatch.Watcher)
}

// rebuildWatcher puts in place of owner's watcher one of the same name over kv and cache, with
// options after the request wait: kvwatch.WithNow where the row holds the watcher's clock, the
// stream probe's interval, kvwatch.WithAfterFunc. The rebuilt watcher keeps the replaced one's
// request wait (kvwatch.WithRequestWait), so the lookup and the handle a Rewatch opens wait what
// the owner's own did: the test's give-up where a fixture opened it. The replaced watcher is ended
// rather than stopped, its in-flight work waited for until the test's give-up (testwait.Context),
// before the rebuilt one takes its place. It returns once the rebuilt watcher follows the bucket:
// the bucket can already hold records the row wrote, and a scan the idle timer ended releases
// readiness too (kvwatch.Watcher.WaitReady). A first read that ends in the rebuilt watcher's
// terminal error, or a stop, fails the test at once with that error (kvwatch.Watcher.WaitFollowing)
// rather than at the give-up.
func rebuildWatcher(t *testing.T, owner watcherOwner, kv bus.KeyValue, cache kvwatch.Cache, options ...kvwatch.Option) {
	t.Helper()
	previous := owner.watch()
	previous.End(testwait.Context(t))
	rebuilt := kvwatch.New(previous.Name(), kv, cache, append([]kvwatch.Option{kvwatch.WithRequestWait(previous.RequestWait())}, options...)...)
	owner.installWatcher(rebuilt)
	rebuilt.Start()
	if err := rebuilt.WaitFollowing(testwait.Context(t)); err != nil {
		t.Fatalf("the rebuilt watcher's first read: %v", err)
	}
}

// watch is r's watcher, read under r.mu, which installWatcher writes it under.
func (r *SessionRegistry) watch() *kvwatch.Watcher {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.watcher
}

// installWatcher puts w in place of r's watcher. The field is written under r.mu: the readers of
// it on other goroutines - a consume's delivery through following(), which every scheduled
// deadline reaches (armExpiryLocked), the expiry timer and the reaper - hold that lock. Production
// assigns the field once, at the open; a test is the only writer there is.
func (r *SessionRegistry) installWatcher(w *kvwatch.Watcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.watcher = w
}

// installWatcher puts w in place of s's watcher under openMu, which every read of the field takes
// (watch).
func (s *KnownSessions) installWatcher(w *kvwatch.Watcher) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.watcher = w
}
