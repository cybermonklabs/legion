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

const rereadDelay = 5 * time.Second

const (
	timedOutCause     = "a timed-out scan"
	recreatedCause    = "a recreated bucket"
	unconfirmedCause  = "a read whose stream could not be confirmed"
	unsettledCause    = "a read that did not reach the records stored while it scanned"
	newestUnreadCause = "a read that could not read the newest record of its keys"
	scheduledCause    = "a scheduled read"
)

const unrepairedDelay = bus.RepairGrace

func (w *Watcher) readAgainLater(generation uint64, cause string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped {
		return
	}
	w.reading = false
	w.armReread(generation, w.rereadWait, cause)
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
		w.armReread(generation, w.rereadWait, cause)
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
