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
	heldUnreadCause   = "a read that could not list the keys its bucket holds"
	lostFencesCause   = "a read of a recreated bucket that missed a record"
	scheduledCause    = "a scheduled read"
)

const unrepairedDelay = bus.RepairGrace

func (w *Watcher) readAgainLater(generation uint64, delay time.Duration, cause string) {
	if generation != w.generation || w.stopped {
		return
	}
	w.reading = false
	w.armReread(generation, delay, cause)
}

func (w *Watcher) rereadDelay(counted bool) time.Duration {
	if !counted {
		return w.rereadWait
	}
	return Backoff{First: w.rereadWait, Max: incompleteRetryMax}.Wait(w.incompleteRuns - 1)
}

const incompleteRetryMax = time.Minute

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
		w.clearIdleArm()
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
	if !sub.stop(context.Background(), func(err error) {
		w.mu.Lock()
		delete(w.stopping, sub)
		w.mu.Unlock()
		done <- err
	}) {
		sub.cancel()
		delete(w.stopping, sub)
		done <- nats.ErrConnectionClosed
	}
}

func (w *Watcher) reread(generation uint64, cause string) {
	w.mu.Lock()
	due := generation == w.generation && !w.stopped
	kv := w.kv
	if due {
		w.watching++
	}
	w.mu.Unlock()
	if !due {
		return
	}
	defer w.watchDone()
	err := w.watch(context.Background(), kv, generation)
	if err == nil {
		return
	}
	if connectionClosed(w.haltContext(), kv, err) {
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

func connectionClosed(ctx context.Context, kv bus.KeyValue, err error) bool {
	if errors.Is(err, nats.ErrConnectionClosed) {
		return true
	}
	conn := kv.Conn()
	if conn == nil {
		return false
	}
	status, readErr := conn.StatusWithContext(ctx)
	return readErr == nil && status == nats.CLOSED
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
