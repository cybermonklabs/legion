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

// RereadDelay is a watcher's re-read wait unless WithRereadDelay set another; rereadDelay says which
// re-reads wait it and which wait longer. It is exported for the tests of other packages that count
// the re-reads a watcher arms through WithAfterFunc, so they follow a change of it.
const RereadDelay = 5 * time.Second

const (
	timedOutCause     = "a timed-out scan"
	recreatedCause    = "a recreated bucket"
	unconfirmedCause  = "a read whose stream could not be confirmed"
	unsettledCause    = "a read that did not reach the records stored while it scanned"
	newestUnreadCause = "a read that could not read the newest record of its keys"
	scheduledCause    = "a scheduled read"
)

const unrepairedDelay = bus.RepairGrace

// readAgainLater ends generation's read without completing it, under mu, so the cache removes
// nothing, and reads the bucket again after delay (rereadDelay chooses it). It does not wait for a
// Rewatch that nothing would start: the watcher has not ended, so Err stays nil and the listener's
// self-health rebuild has nothing to rebuild. cause names the re-read in the line a failed one logs.
func (w *Watcher) readAgainLater(generation uint64, delay time.Duration, cause string) {
	if generation != w.generation || w.stopped {
		return
	}
	w.reading = false
	w.armReread(generation, delay, cause)
}

// rereadDelay is how long the watcher waits, under mu, before it reads its bucket again after a
// read or a re-read that did not complete. It is the one place that says which wait each takes:
//   - the re-read wait, rereadWait (RereadDelay, or the wait WithRereadDelay set), after a timed-out
//     scan (endScan), a stream that could not be confirmed before a read completed
//     (streamBeforeCompletion), a run of stream reads that failed past the stale bound (unread), a
//     re-read that failed to start (reread), and a read that counts for nothing (readIncomplete);
//   - with counted, after a read that counts toward ReadErr's run (readIncomplete), the re-read wait
//     doubled once for each read of the run before this one, and never more than
//     incompleteRetryMax (Backoff.Wait);
//   - none, for a recreated bucket that a stream read found: it is read again at once, or at the
//     re-read already armed (confirmStream).
//
// In place of each of these, a watcher with a re-read backoff (WithRereadBackoff) waits by the
// backoff (armReread), the recreated bucket's re-read included.
func (w *Watcher) rereadDelay(counted bool) time.Duration {
	if !counted {
		return w.rereadWait
	}
	return Backoff{First: w.rereadWait, Max: incompleteRetryMax}.Wait(w.incompleteRuns - 1)
}

// incompleteRetryMax is the longest wait rereadDelay doubles a run's re-read wait to, so a bucket
// whose newest record no read can read or wait for is read at most once a minute, while the first
// reads after a blip still come within seconds.
const incompleteRetryMax = time.Minute

// readIncomplete ends a read that counts toward ReadErr's run: one whose read of the newest record
// of its keys failed (completeRead), or whose wait for that record outlasted the idle timeout
// (expireWait). Under mu, and only while the read may still complete (completes) - one a
// disconnect, a stop or a replaced bucket took that right from counts for nothing - it adds the read
// and err, its error, to the run, which a first read starts at its wait's start, or now for one
// that never waited. It ends the read's wait either way, and reads the bucket again after the wait
// rereadDelay chooses for it (readAgainLater).
func (w *Watcher) readIncomplete(generation uint64, cause string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	counted := w.completes(generation)
	if counted {
		if w.incompleteRuns == 0 {
			w.incompleteSince = w.waitSince
			if w.incompleteSince.IsZero() {
				w.incompleteSince = w.now()
			}
		}
		w.incompleteRuns++
		w.incompleteErr = err
	}
	if generation == w.generation {
		w.waitSince = time.Time{}
	}
	w.readAgainLater(generation, w.rereadDelay(counted), cause)
}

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

func (w *Watcher) retire() {
	sub := w.watcher
	if sub == nil {
		return
	}
	w.watcher = nil
	w.clearIdleArm()
	w.waitSince = time.Time{}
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
		w.armReread(generation, w.rereadDelay(false), cause)
	}
}

func connectionClosed(kv bus.KeyValue, err error) bool {
	if errors.Is(err, nats.ErrConnectionClosed) {
		return true
	}
	conn := kv.Conn()
	return conn != nil && conn.IsClosed()
}

func (w *Watcher) clearRereadArm() {
	if w.rereadTimer == nil {
		return
	}
	w.rereadTimer.Stop()
	w.rereadTimer = nil
}

func (w *Watcher) armScheduledRead(generation uint64) {
	w.clearScheduledArm()
	if w.scheduledInterval <= 0 {
		return
	}
	w.scheduledTimer = w.after(w.scheduledInterval, func() { w.reread(generation, scheduledCause) })
}

func (w *Watcher) clearScheduledArm() {
	if w.scheduledTimer == nil {
		return
	}
	w.scheduledTimer.Stop()
	w.scheduledTimer = nil
}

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

func (w *Watcher) clearRepairArm() {
	if w.repairTimer == nil {
		return
	}
	w.repairTimer.Stop()
	w.repairTimer = nil
}
