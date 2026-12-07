package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// rereadDelay is how long a watcher waits before it reads its bucket again after the current
// read's scan timed out, or a re-read failed to start, unless it has a re-read backoff
// (WithRereadBackoff, armReread).
const rereadDelay = 5 * time.Second

// The causes a re-read names in the line it logs when it fails to start (reread). A timed-out
// scan's wording is the refill rig's key (internal/testnats/cmd/refillrig).
const (
	timedOutCause    = "a timed-out scan"
	recreatedCause   = "a recreated bucket"
	unconfirmedCause = "a read whose stream could not be confirmed"
	// unverifiedCause is a read whose settlement past its barrier failed (settleFailed): the
	// barrier was not written, the consumer did not reach it in time, or the key list or a leader
	// read after it failed.
	unverifiedCause = "a read that could not read its bucket past a barrier"
	// scheduledCause is the read a completed read arms (WithScheduledRead, armScheduledRead).
	scheduledCause = "a scheduled read"
)

// unrepairedDelay is how long a stop nobody asked for waits for a repair before it is reported as
// an ERROR. The bus's reconnect hook rewatches within seconds of a reconnect, so a minute passes
// only when nothing is repairing the cache at all. It is bus.RepairGrace itself, so both halves of
// the same outage report at the same minute: past the grace the bus reports its own rebuild that
// has not succeeded on every attempt it makes (internal/bus/recovery.go, recoverUntilHealthy,
// whose backoff is capped at 30 s), and this wait adds the stopped watcher's line to that.
const unrepairedDelay = bus.RepairGrace

// readAgainLater ends generation's read without completing it -- its scan timed out, or the stream
// it read could not be confirmed (completeRead) -- so the cache removes nothing, and the watcher
// reads the bucket again after rereadDelay, or its re-read backoff's wait (armReread, reread),
// rather than wait for a Rewatch that nothing would start: the watcher has not ended, so Err stays
// nil and the listener's self-health rebuild has nothing to rebuild. cause names the re-read in the
// line a failed one logs.
func (w *Watcher) readAgainLater(generation uint64, cause string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped {
		return
	}
	w.reading = false
	w.armReread(generation, rereadDelay, cause)
}

// unverifiedRetryMax is the longest wait between two reads of a run whose settlement past their
// barrier failed (readAgainUnverified), for a watcher with no re-read backoff. A run's waits double
// from rereadDelay - 5, 10, 20 and 40 s - and then stay at this, so a bucket that takes no write,
// or a consumer that never catches up, is read at most once a minute, while the first reads after
// a blip still come within seconds.
const unverifiedRetryMax = time.Minute

// readAgainUnverified ends generation's read, which began waiting past its barrier at since,
// without completing it because that wait failed with err (settleFailed), so the cache removes
// nothing, and reads the bucket again after the run's next wait: rereadDelay doubled once for each
// read of the run before this one, at most unverifiedRetryMax. A watcher with a re-read backoff
// (WithRereadBackoff) waits the backoff's next wait instead and retires the read's subscription
// until then (armReread), as it does for every re-read it arms: its backoff doubles too, counts
// every re-read since the last read that completed, whatever made it, and keeps nats.go from
// making the stalled read's consumer again while the re-read waits, which a second doubling of its
// own would only lengthen. The run, and the moment its first read began waiting, are kept on the
// watcher across the re-reads' generations until a read completes (completeRead), so ReadErr can
// report one that outlasts the stale bound, with a backoff as without one.
func (w *Watcher) readAgainUnverified(generation uint64, since time.Time, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped {
		return
	}
	if w.unverifiedRuns == 0 {
		w.unverifiedSince = since
	}
	w.unverifiedRuns++
	w.unverifiedErr = err
	delay := rereadDelay
	for range w.unverifiedRuns - 1 {
		if delay *= 2; delay >= unverifiedRetryMax {
			delay = unverifiedRetryMax
			break
		}
	}
	w.reading = false
	w.armReread(generation, delay, unverifiedCause)
}

// armReread arms the re-read of generation's bucket (reread) after delay, under mu, in place of
// any armed before. cause names it in the line a failed re-read logs. A watcher with a re-read
// backoff (WithRereadBackoff) waits by it instead of delay, counts the re-read toward the next
// one's wait until a read completes (completeRead), and retires the current watcher (retire) unless
// its copy follows the bucket: a scheduled read that failed to start (WithScheduledRead) leaves a
// copy following, which that watcher still feeds. Its callers have read generation as current under
// the same lock.
func (w *Watcher) armReread(generation uint64, delay time.Duration, cause string) {
	w.clearRereadArm()
	if w.rereadBackoff.Max > 0 {
		delay = w.rereadBackoff.Wait(w.rereads)
		w.rereads++
		if !w.following {
			w.retire()
		}
	}
	w.rereadTimer = w.after(delay, func() { w.reread(generation, cause) })
}

// BackoffScanIdleTimeout is the scan idle timeout of a watcher with a re-read backoff, which
// WithRereadBackoff sets: a read whose scan delivers nothing for it ends as timed out, and the
// watcher retires that read (retire). nats.go checks an ordered consumer's idle heartbeats first 10 s
// after its create, two 5 s heartbeat intervals (nats.go v1.55.0 js.go, orderedHeartbeatsInterval
// and hbcThresh), and a check that heard nothing makes the consumer again from the record after the
// last one delivered: the stream's first sequence for a read that delivered none, a walk of the
// stream whole that the backoff never holds back. The retire must come before that check; 2 s is
// the margin.
const BackoffScanIdleTimeout = 8 * time.Second

// retire stops the current generation's watcher, under mu, while a re-read of a watcher with a
// re-read backoff waits for a copy that does not follow its bucket: its stop deletes the ordered
// consumer nats.go made for it, so nothing reads the bucket until that re-read installs the next
// watcher. Such a copy follows nothing the old watcher delivers (its read timed out, could not be
// confirmed, or was of a stream the bucket is no longer held in), and the re-read reads the bucket
// whole, so the stop takes nothing from it. Left running through the backoff's wait, a subscription
// that hears nothing from its server -- no record and no idle heartbeat -- has its consumer made
// again by nats.go at every heartbeat check, every 10 s (BackoffScanIdleTimeout says from where), a
// walk the backoff never holds back (nats.go v1.55.0 js.go, activityCheck and resetOrderedConsumer).
//
// It is no end of the watcher: no terminal error is recorded, nothing is reported, the re-read
// stays armed, and the generation keeps no watcher until that re-read installs one. Nor is the
// retired watcher's own end an end (closed). A connection that closes while the re-read waits is
// found by NeedsRead, and by the re-read, which meets it (reread). The retired watcher's consume
// reads it until nats.go closes its updates, applying what it delivers until then, as it applies any
// timed-out read's late records; its scan's idle wait is disarmed, so a scan a recreate cut short
// (armReread from confirmStream) does not time out as well and count a second step of the backoff.
// The stop runs on a goroutine of its own: its consumer delete is a request nats.go gives no
// context, to a server that may have stopped answering. Until it returns, End waits for it
// (stopping).
func (w *Watcher) retire() {
	sub := w.watcher
	if sub == nil {
		return
	}
	w.watcher = nil
	w.clearIdleArm()
	done := make(chan error, 1)
	if w.stopping == nil {
		w.stopping = map[*subscription]chan error{}
	}
	w.stopping[sub] = done
	go func() {
		err := sub.stop()
		w.mu.Lock()
		delete(w.stopping, sub)
		w.mu.Unlock()
		done <- err
	}()
}

// reread reads the bucket again for generation, whose read timed out, could not be confirmed, or
// was found to be of a bucket since recreated, or whose scheduled read is due (armScheduledRead):
// only while generation is still current and the watcher not stopped, since whatever moved the
// generation began a read of its own, and through watch's expect, so a Rewatch that installs first
// wins. A re-read whose setup fails (the stream read or the watcher's create; a recreated bucket
// deleted again, say) logs a WARN naming cause and is armed again for the same generation after
// rereadDelay, or its re-read backoff's next wait (armReread); the watcher it would have replaced
// goes on, and so does whether its copy follows.
//
// A re-read that finds the handle's connection closed, which nats.go never opens again, is the
// watcher's end instead: it records the terminal error and reports it, as closed does for a
// subscription that ended (recordEnd, reportEnd), and is not armed again, since every later re-read
// would meet the same connection. Only a Rewatch on another connection repairs the watcher then
// (Err), as the bus's replacement of a closed connection and a listing on the writer's connection
// do. A watcher with a re-read backoff keeps no subscription while a re-read waits whose end would
// tell it of such a close (retire); NeedsRead says it needs a read once its connection is closed.
func (w *Watcher) reread(generation uint64, cause string) {
	w.mu.RLock()
	due := generation == w.generation && !w.stopped
	kv := w.kv
	w.mu.RUnlock()
	if !due {
		return
	}
	err := w.watch(context.Background(), kv, generation)
	if err == nil {
		return
	}
	if connectionClosed(kv, err) {
		w.mu.Lock()
		if generation != w.generation || w.stopped {
			w.mu.Unlock()
			return
		}
		w.clearRereadArm()
		var end error
		if w.err == nil {
			end = fmt.Errorf("%s watcher stopped: its re-read of %s found its connection closed: %w", w.name, cause, err)
			w.recordEnd(generation, end)
		}
		w.mu.Unlock()
		if end != nil {
			w.reportEnd(end)
		}
		return
	}
	w.logger().Warn(w.name+" re-read of "+cause+" failed; it is tried again",
		slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation && !w.stopped {
		w.armReread(generation, rereadDelay, cause)
	}
}

// connectionClosed reports whether err, kv's failure, or kv's connection says that connection is
// closed for good: nats.go reopens a disconnected connection, never a closed one.
func connectionClosed(kv bus.KeyValue, err error) bool {
	if errors.Is(err, nats.ErrConnectionClosed) {
		return true
	}
	conn := kv.Conn()
	return conn != nil && conn.IsClosed()
}

// clearRereadArm drops the armed re-read, under mu: the caller moves the generation under the same
// lock, so a callback of the wait already running reads nothing either (reread).
func (w *Watcher) clearRereadArm() {
	if w.rereadTimer == nil {
		return
	}
	w.rereadTimer.Stop()
	w.rereadTimer = nil
}

// armScheduledRead arms generation's scheduled read (WithScheduledRead), a re-read of its bucket
// (reread) after the scheduled interval, under mu, in place of any armed before; with no interval
// it arms nothing. Its one caller is generation's read that completed (completeRead), so the wait
// counts from the copy's last complete read, and none is armed while a read is under way: the
// watch that installs the next read clears it. It is armed apart from the re-read a timed-out scan
// or a recreate arms (scheduledTimer says why).
func (w *Watcher) armScheduledRead(generation uint64) {
	w.clearScheduledArm()
	if w.scheduledInterval <= 0 {
		return
	}
	w.scheduledTimer = w.after(w.scheduledInterval, func() { w.reread(generation, scheduledCause) })
}

// clearScheduledArm drops the armed scheduled read, under mu: a watch that installs (its read is
// the one the wait was for), the current watcher's own end, a disconnect and Stop call it. A
// callback of the wait already running reads nothing once the generation has moved (reread), and
// a watch it starts is discarded when a newer one installed first (watch).
func (w *Watcher) clearScheduledArm() {
	if w.scheduledTimer == nil {
		return
	}
	w.scheduledTimer.Stop()
	w.scheduledTimer = nil
}

// reportUnrepaired logs the one ERROR for the stop nobody asked for that the watcher of generation
// made: unrepairedDelay passed with no repair, which is the stop's one report. Its only caller is
// the wait's own callback, which runs once the wait has fired, so there is no wait left to stop
// here. It returns silently unless that stop is still outstanding: repairTimer is set and
// generation is still current. The generation tells a wait's own stop from a later one.
// time.AfterFunc's callback can already be running when Stop returns false, so a wait a repair
// cleared can still call here after the replacement has ended on its own and armed a wait of its
// own; reporting then would log that stop moments after it happened and leave its own wait
// nothing to report. Reading both under the mu that clearRepairArm and the generation move under
// is what keeps such a wait, or a later generation's, from reporting.
func (w *Watcher) reportUnrepaired(generation uint64) {
	w.mu.Lock()
	if w.repairTimer == nil || generation != w.generation {
		w.mu.Unlock()
		return
	}
	w.repairTimer = nil
	err := w.err
	w.mu.Unlock()
	recorded := ""
	if err != nil {
		recorded = err.Error()
	}
	w.logger().Error(w.name+" watcher was not repaired",
		slog.String("bucket", w.bucket),
		slog.String("reason", "no repair within "+unrepairedDelay.String()),
		slog.String("error", recorded))
}

// clearRepairArm drops the wait a stop nobody asked for armed, so nothing reports it: the caller
// holds mu, has either repaired the watcher or retired it for a shutdown, and moves the generation
// under the same lock, so a callback of the wait already running reports nothing either
// (reportUnrepaired). The caller's shutdown adds no ERROR of its own this way
// (cmd/listener/shutdown_test.go greps for one).
func (w *Watcher) clearRepairArm() {
	if w.repairTimer == nil {
		return
	}
	w.repairTimer.Stop()
	w.repairTimer = nil
}
