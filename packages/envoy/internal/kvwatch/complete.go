package kvwatch

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func (w *Watcher) tellScanEnded(generation uint64, read Read) {
	ender, ok := w.cache.(ScanEnd)
	if !ok {
		return
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	if w.current(generation) {
		ender.EndScan(read)
	}
}

func (w *Watcher) completeRead(generation uint64, read Read, idle chan<- struct{}) uint64 {
	switch check, state := w.streamBeforeCompletion(generation); check {
	case streamReplaced, streamUnread:
		return 0
	case streamSame:
		w.mu.RLock()
		caughtUp := w.caughtUp(state)
		w.mu.RUnlock()
		if caughtUp {
			break
		}
		settle, err := w.settleFor()
		if err != nil {
			w.logger().Warn(w.name+" could not read the newest record of its keys once its scan ended; its cache is read again",
				slog.String("bucket", w.bucket), slog.String("error", err.Error()))
			w.readAgainLater(generation, newestUnreadCause)
			return 0
		}
		w.mu.Lock()
		if w.completes(generation) && settle > w.applied {
			w.armIdle(w.scanIdle, idle)
			w.mu.Unlock()
			return settle
		}
		w.mu.Unlock()
	}
	w.finishRead(generation, read)
	return 0
}

func (w *Watcher) finishWaitedRead(generation uint64, read Read) {
	if check, _ := w.streamBeforeCompletion(generation); check == streamReplaced || check == streamUnread {
		return
	}
	w.finishRead(generation, read)
}

func (w *Watcher) streamBeforeCompletion(generation uint64) (streamCheck, bus.StreamState) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		return streamMoot, bus.StreamState{}
	}
	check, state := w.confirmStream(generation)
	if check == streamUnread {
		w.readAgainLater(generation, unconfirmedCause)
	}
	return check, state
}

func (w *Watcher) caughtUp(state bus.StreamState) bool {
	return state.FromLeader && state.LastSeq <= w.applied
}

func (w *Watcher) settleFor() (uint64, error) {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	return kv.LastRevisionFromLeader(context.Background(), w.keys)
}

func (w *Watcher) finishRead(generation uint64, read Read) {
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	w.mu.Lock()
	completes := w.completes(generation)
	if generation == w.generation {
		w.clearIdleArm()
	}
	if !completes && generation == w.generation {
		w.reading = false
	}
	w.mu.Unlock()
	if !completes {
		return
	}
	w.cache.CompleteRead(read)
	w.mu.Lock()
	defer w.mu.Unlock()
	completes = w.completes(generation)
	if generation == w.generation {
		w.reading = false
	}
	if completes {
		w.following = true
		w.completedOnce = true
		w.staleSince = time.Time{}
		w.advanceApplied(read.Epoch, read.LastSeq)
		w.rereads = 0
		w.armScheduledRead(generation)
		w.wakeComplete()
	}
}

func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && w.reading && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}
