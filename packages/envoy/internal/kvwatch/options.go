package kvwatch

import (
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// Option configures a Watcher.
type Option func(*Watcher)

// defaultRequestWait is the request wait of a watcher that WithRequestWait does not set.
const defaultRequestWait = 10 * time.Second

// WithLogger sets the logger the watcher writes its lines through: each read's warm-up, a first
// start that failed, a recreated or deleted bucket, a re-read that failed and its own end. The
// listener passes its own, so they are JSON records with machine_id, as internal/store's are
// (store.WithLogger says why the listener never sets the default instead). Without it the watcher
// logs where slog.Default() points.
func WithLogger(log *slog.Logger) Option {
	return func(w *Watcher) { w.log = log }
}

// WithRequestWait sets the JetStream MaxWait of the legacy lookup and of the legacy bucket handle
// that Rewatch opens on the connection it moves to (bus.OpenKeyValue). The handle keeps that wait
// for its later requests unless a caller's context replaces it. The registries pass their own
// request wait: store.Open to its interest and role claim watchers, and session.OpenSessionRegistry
// to the session registry's. Every other watcher keeps defaultRequestWait. A d of zero or less
// keeps the default.
func WithRequestWait(d time.Duration) Option {
	return func(w *Watcher) {
		if d > 0 {
			w.requestWait = d
		}
	}
}

// WithKeys watches only the keys matching keys, a KV key pattern whose `*` matches one token and
// `>` the rest, in place of every key of the bucket (jetstream.AllKeys). Every read and every
// record this package's docs name is then one of those keys alone: a read delivers each of them the
// bucket holds, its completion removes from the cache what it did not find among them, and no other
// key reaches the cache. Dispatch's watch of the CI verify requests watches their keys alone
// (cistore.VerifyWatch).
func WithKeys(keys string) Option {
	return func(w *Watcher) { w.keys = keys }
}

// Backoff is a wait that grows with each try: First before the first, doubled at each try after
// it, and never more than Max.
type Backoff struct {
	First, Max time.Duration
}

// Wait is how long to wait before try n, counting from 0.
func (b Backoff) Wait(n int) time.Duration {
	wait := b.First
	for ; n > 0 && wait < b.Max; n-- {
		wait *= 2
	}
	return min(wait, b.Max)
}

// WithRereadBackoff has every re-read the watcher arms wait by backoff, in place of the fixed
// RereadDelay (and of no wait at all for a bucket a read of its stream found recreated): the n-th
// re-read armed since the last read that completed waits backoff.Wait(n). Each re-read of a watcher
// is a new watch of the bucket's last message on each key, which the server serves by walking the
// stream from the oldest matching message, so a re-read that keeps failing -- a scan that keeps
// timing out, a stream that answers a watch's create and not its completion check -- would walk it
// every few seconds for as long as the failure lasts. A read that completes starts the backoff
// again. While a re-read of a copy that does not follow its bucket waits, the watcher keeps no
// subscription (retire), so nats.go makes no consumer for it in that wait. That holds only while a
// stalled read is retired before nats.go's first check of its consumer's heartbeats, so this option
// also sets the scan idle timeout, to BackoffScanIdleTimeout. Without this option a watcher
// re-reads at the fixed delays, and keeps the read it is to re-read running until the re-read
// replaces it, as the listener's caches do.
func WithRereadBackoff(backoff Backoff) Option {
	return func(w *Watcher) {
		w.rereadBackoff = backoff
		w.scanIdle = BackoffScanIdleTimeout
	}
}

// Timer is a pending wait an AfterFunc armed, which a repair that worked, or a read that made the
// wait moot, stops. *time.Timer is one.
type Timer interface{ Stop() bool }

// AfterFunc arms f to run once d has passed, as time.AfterFunc does.
type AfterFunc func(d time.Duration, f func()) Timer

// WithAfterFunc sets how the watcher arms its waits, time.AfterFunc by default: the unrepairedDelay
// wait for a repair, the wait before a bucket is read again (RereadDelay after a timed-out scan or
// a re-read that failed to start, none after a recreate a stream read found, or the re-read
// backoff's wait in place of either: WithRereadBackoff), the wait before a scheduled read
// (WithScheduledRead), the wait before the next stream probe, the missed change's wait
// (WithMissedChangeRead), a resumed read's deadline, a read's scan idle wait (the idle timeout,
// ScanIdleTimeout by default and BackoffScanIdleTimeout with a re-read backoff, and what remains of
// it when it is armed again: idleExpired) unless WithScanIdleAfterFunc arms that one, the bound on
// draining a discarded watcher (bus.AbandonedWatcherDrain) and the bound of a WaitCaughtUp barrier.
// The production waits are a minute and seconds, so a test hands in its own, keeps each callback
// and fires it itself rather than sleeping for it.
func WithAfterFunc(after AfterFunc) Option {
	return func(w *Watcher) { w.after = after }
}

// WithScanIdleAfterFunc sets how the watcher arms a read's scan idle wait, in place of the AfterFunc
// that arms its other waits (WithAfterFunc). It is how a test finds that wait: a fake takes the idle
// waits through this hook and every other wait through WithAfterFunc, so it tells them apart by what
// armed them, never by their duration or their order, which the other waits can share.
func WithScanIdleAfterFunc(after AfterFunc) Option {
	return func(w *Watcher) { w.idleAfter = after }
}

// WithBeforeApply has the watcher call before with a read (Read) before it applies each entry that
// read's scan delivers: on that read's consume goroutine, once for each record taken while the scan
// is under way, before the record reaches the cache (Cache.Apply), and never for one taken after
// the scan's end. The entry counts as the scan's last, for its idle wait, from the moment before
// returns. It is a test seam that no deployment sets. A before that blocks holds the read's apply,
// and so, once nats.go's buffer of the watcher's updates is full, nats.go's handler of the read's
// subscription, while the connection's reads go on: the server stops sending past its flow-control
// window until nats.go answers it, which nats.go does from its read loop at the server's next idle
// heartbeat when the handler has not caught up, and what the server sends meanwhile waits in the
// subscription's pending messages. So a test holds a read under way at an entry it chooses, and the
// server's idle heartbeats still reach the read's subscription, which nats.go's heartbeat check
// reads as activity. Unset, the watcher calls nothing.
func WithBeforeApply(before func(Read)) Option {
	return func(w *Watcher) { w.beforeApply = before }
}

// WithCacheWrapper decorates the cache once, while New applies its options. It is a test seam:
// the wrapper can observe the real adapter's hooks without replacing its copies or adding work
// to the watcher's production record path. No deployment sets it.
func WithCacheWrapper(wrap func(Cache) Cache) Option {
	return func(w *Watcher) { w.cache = wrap(w.cache) }
}

// WithHandleWrapper decorates each bucket handle the watcher reads and writes through: the one New
// is given, and each one a Rewatch opens. It is a test seam, as WithCacheWrapper is: a test holds
// or refuses a stream read or a watch's create (bus.NewKeyValue) on the real bucket of a watcher a
// store built, a probe's and a store's own reads through KV among them. No deployment sets it.
func WithHandleWrapper(wrap func(bus.KeyValue) bus.KeyValue) Option {
	return func(w *Watcher) { w.wrapHandle = wrap }
}

// WithNow sets the clock the stale episode (Servable), the age of the latest stream confirmation
// (streamConfirmMaxAge), the time since a scan's last entry (idleExpired) and the wall-clock half
// of an outage (the resume check and the resume deadline, resume.go) are measured on, time.Now by
// default, so a test moves past the stale bound, a scan's idle timeout or a resume age without
// waiting it out. Elapsed time is never read from record timestamps.
func WithNow(now func() time.Time) Option {
	return func(w *Watcher) { w.now = now }
}

// WithMonotonic sets the other half of an outage's measure: how long the process has run on a
// clock that does not count a suspend, Go's monotonic clock by default. The resume check and the
// resume deadline take the larger of its difference and WithNow's, so a suspend that the monotonic
// clock skips still counts on the wall clock, and a wall clock that steps back still counts on the
// monotonic one. It is a test seam that no deployment sets: a test moves the two clocks apart.
func WithMonotonic(elapsed func() time.Duration) Option {
	return func(w *Watcher) { w.monotonic = elapsed }
}

// NoMarkerPurge is the resume age of a watcher whose bucket no program purges the delete markers
// of (WithResumeAge): a gap in its stream is only ever the MaxAge's or a purge by hand, which the
// continuity check's first sequence sees, so a Rewatch resumes after any outage and a resumed read
// has no deadline.
const NoMarkerPurge = time.Duration(math.MaxInt64)

// WithResumeAge has every Rewatch resume after the revision the copy is complete through, rather
// than read the whole bucket, when the stream's continuity check passes (resume.go,
// continuityLocked): age is the youngest at which a program purges the bucket's markers, and the
// check passes only when the outage since the copy was last shown complete, plus one scan's idle
// timeout, is shorter than it, and a resumed read that does not end within it completes nothing
// and is read whole. NoMarkerPurge is a bucket whose markers no program purges. A watcher with no
// resume age, whose bucket a program outside this code may purge, reads in full after every
// outage. The watcher's own re-reads (reread) are whole reads whatever the age.
func WithResumeAge(age time.Duration) Option {
	return func(w *Watcher) { w.resumeAge = age }
}

// WithScanIdleTimeout sets how long a read's scan may deliver nothing before the read ends as timed
// out, in place of ScanIdleTimeout: for a test whose watcher runs on the real clock and the real
// AfterFunc.
func WithScanIdleTimeout(idle time.Duration) Option {
	return func(w *Watcher) { w.scanIdle = idle }
}

// WithStreamProbeInterval sets how often the watcher reads its bucket's stream to find a recreate
// (probe), in place of the 2-second default. 0 arms no periodic probe, for a test that counts or
// fires the watcher's other waits (WithAfterFunc), or recreates the bucket and drives the reads
// itself. The stream is still read before a read completes and before a record is applied on an
// old confirmation, so a copy still never follows a stream other than the one it read; the gate then
// spaces its own reads by the 2-second default (confirmInterval).
func WithStreamProbeInterval(interval time.Duration) Option {
	return func(w *Watcher) { w.probeInterval = interval }
}

// WithScheduledRead has the watcher read its bucket whole again interval after each read that
// completed, as the re-read a timed-out scan gets (reread): a read of every record, which repairs a
// copy drifted from its bucket in either direction, a record the copy lost or one it keeps that the
// bucket no longer holds. The wait counts from the last read that completed, and none is armed while
// a read is under way. 0, the default, arms none, so a cache that does not ask for it is read only
// when a watch installs and when the watcher reads it again itself (a timed-out scan, a recreated
// bucket, a stream it could not confirm). It is an option of its own, and not
// WithStreamProbeInterval, because the probe times a read of the bucket's stream, which finds a
// bucket deleted or recreated and reads none of its records, while this times a read of the records
// themselves.
func WithScheduledRead(interval time.Duration) Option {
	return func(w *Watcher) { w.scheduledInterval = interval }
}

// WithMissedChangeRead has the watcher read its bucket whole when its copy, while it follows the
// bucket, has stayed behind the last sequence a stream probe found for bound since that probe's
// send: records it was to be delivered went missing, an ordered consumer the server lost say, and
// no stream read shows that, since the stream itself is the one the copy follows. The watcher keeps
// every answered probe its copy has not applied, in send order, up to bound's worth at the probe's
// spacing and one more (candidateCap): each record the copy applies takes out the probes whose last
// sequence it reaches and shows the copy complete at their sends, so a copy that keeps a few
// seconds behind under steady writes still moves its proof time, and the oldest probe left times
// the read (missedChangePassed). A newer probe neither moves that wait nor replaces an older probe.
// A watcher without it keeps one answered probe and reads nothing for a lag, however long. The
// role claim watcher sets it (internal/store, roleMissedChangeBound).
func WithMissedChangeRead(bound time.Duration) Option {
	return func(w *Watcher) { w.missedChange = bound }
}

// WithCompleted has the watcher call completed with each read that completed, whole or resumed,
// once the copy follows its bucket again and the watcher's locks are let go (completeRead): a
// caller that takes the watcher's point there (ReadPoint) finds the copy following, which a cache's
// own CompleteRead, called before the watcher records that, never does. completed runs on the
// read's consume goroutine and must not block. The registry's role claim watcher hands each resumed
// read's completion to its copy's check (internal/store).
func WithCompleted(completed func(Read)) Option {
	return func(w *Watcher) { w.completed = completed }
}

// WithStaleBound sets the longest stale episode served, in place of the 2-minute default: for tests,
// and for a copy that is safe to follow a bucket unconfirmed for longer (cistore.VerifyWatch). A
// stream with a MaxAge still caps it at half that MaxAge.
func WithStaleBound(bound time.Duration) Option {
	return func(w *Watcher) { w.staleBound = bound }
}
