package kvwatch

import (
	"log/slog"
	"time"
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
// that Rewatch opens on the connection it moves to (bus.OpenKeyValue, or bus.OpenKeyValueWaiting
// at the same wait for a handle opened with one, bus.KeyValue.DefaultWait). The handle keeps that
// wait for its later requests unless a caller's context replaces it. The registries pass their own
// request wait: store.Open to its interest and role claim watchers, session.OpenSessionRegistry to
// the session registry's, and session.OpenKnownSessions its serve wait to the known-session
// store's. Every other watcher keeps defaultRequestWait. A d of zero or less keeps the default.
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
// a re-read that failed to start, that wait doubled for each earlier read of the run, up to
// incompleteRetryMax, after a read that counts toward ReadErr's run (readIncomplete), none after a
// recreate a stream read found, or the re-read backoff's wait in place of these:
// WithRereadBackoff), the wait before a
// scheduled read (WithScheduledRead), the wait before the next stream probe, a read's scan idle
// wait (the idle timeout, ScanIdleTimeout by default and BackoffScanIdleTimeout with a re-read
// backoff, and what remains of it when it is armed again: idleExpired) unless WithScanIdleAfterFunc
// arms that one, the bound on draining a discarded watcher (bus.AbandonedWatcherDrain) and the
// bound of a WaitCaughtUp barrier. The production waits are a minute and seconds, so a test hands
// in its own, keeps each callback and fires it itself rather than sleeping for it.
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

// WithNow sets the clock the stale episode (Servable), the age of the latest stream confirmation
// (streamConfirmMaxAge) and the time since a scan's last entry (idleExpired) are measured on,
// time.Now by default, so a test moves past the stale bound, or a scan's idle timeout, without
// waiting it out. Elapsed time is never read from record timestamps.
func WithNow(now func() time.Time) Option {
	return func(w *Watcher) { w.now = now }
}

// WithScanIdleTimeout sets how long a read's scan may deliver nothing before the read ends as timed
// out, in place of ScanIdleTimeout: for a test whose watcher runs on the real clock and the real
// AfterFunc.
func WithScanIdleTimeout(idle time.Duration) Option {
	return func(w *Watcher) { w.scanIdle = idle }
}

// WithRereadDelay sets how long the watcher waits before it reads its bucket again after a
// timed-out scan, a re-read that failed to start, or a read whose stream could not be confirmed,
// in place of RereadDelay (5 s): for a test whose watcher runs on the real clock and the real
// AfterFunc. A read that counts toward ReadErr's run waits it doubled for each earlier read of the
// run, up to incompleteRetryMax (readIncomplete). A re-read backoff (WithRereadBackoff) still waits
// by its own waits instead.
func WithRereadDelay(delay time.Duration) Option {
	return func(w *Watcher) { w.rereadWait = delay }
}

// ReadWaits reports the watcher's scan idle timeout (ScanIdleTimeout, 10 s, unless
// WithScanIdleTimeout or WithRereadBackoff set another) and its wait before it reads the bucket
// again after a timed-out scan (RereadDelay, 5 s, unless WithRereadDelay set another), so a caller's
// test reads the waits its options gave the watcher. Both are fixed when New returns.
func (w *Watcher) ReadWaits() (scanIdle, reread time.Duration) {
	return w.scanIdle, w.rereadWait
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

// WithStaleBound sets the longest stale episode served, in place of the 2-minute default: for tests,
// and for a copy that is safe to follow a bucket unconfirmed for longer (cistore.VerifyWatch). A
// stream with a MaxAge still caps it at half that MaxAge.
func WithStaleBound(bound time.Duration) Option {
	return func(w *Watcher) { w.staleBound = bound }
}
