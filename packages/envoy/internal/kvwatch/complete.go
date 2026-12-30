package kvwatch

import (
	"context"
	"fmt"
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

func (w *Watcher) completeRead(generation uint64, read Read, replay *replayEvidence, scan KeyScan, started time.Time, idle chan<- struct{}) uint64 {
	check, state := w.streamBeforeCompletion(generation)
	if read.resumeFrom != 0 && !w.replayStreamConfirmed(generation, read, replay.state, check, state) {
		return 0
	}
	switch check {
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
			w.readIncomplete(generation, newestUnreadCause, err)
			return 0
		}
		w.mu.Lock()
		if w.completes(generation) && settle > w.applied {
			w.armIdle(w.scanIdle, idle)
			w.waitSince = w.now()
			w.mu.Unlock()
			return settle
		}
		w.mu.Unlock()
	}
	w.finishRead(generation, read, replay, state, scan, started)
	return 0
}

func (w *Watcher) finishWaitedRead(generation uint64, read Read, replay *replayEvidence, scan KeyScan, started time.Time) {
	check, state := w.streamBeforeCompletion(generation)
	if read.resumeFrom != 0 && !w.replayStreamConfirmed(generation, read, replay.state, check, state) {
		return
	}
	if check == streamReplaced || check == streamUnread {
		w.endWait(generation)
		return
	}
	w.finishRead(generation, read, replay, state, scan, started)
}

func (w *Watcher) expireWait(generation uint64, read Read, settle uint64) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		w.finishRead(generation, read, nil, bus.StreamState{}, KeyScan{}, time.Time{})
		return
	}
	cause := unsettledCause
	switch check, _ := w.confirmStream(generation); check {
	case streamReplaced:
		w.endWait(generation)
		return
	case streamUnread:
		cause = unconfirmedCause
	}
	w.readIncomplete(generation, cause, fmt.Errorf("its consumer delivered no record at or past sequence %d, the newest of its keys when its scan ended, within %s",
		settle, w.scanIdle))
}

func (w *Watcher) endWait(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.waitSince = time.Time{}
	}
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
		w.mu.Lock()
		w.readAgainLater(generation, w.rereadDelay(false), unconfirmedCause)
		w.mu.Unlock()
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

func (w *Watcher) replayStreamConfirmed(generation uint64, read Read, previous bus.StreamState, check streamCheck, state bus.StreamState) bool {
	if check == streamSame && canReplay(previous, state, read.resumeFrom-1) {
		return true
	}
	if check == streamSame {
		w.mu.Lock()
		w.readAgainLater(generation, 0, replayGapCause)
		w.mu.Unlock()
	}
	return false
}

func (w *Watcher) finishRead(generation uint64, read Read, replay *replayEvidence, state bus.StreamState, scan KeyScan, started time.Time) {
	certified := replay != nil && replay.certifies(w.KV(), w.keys, read, state)
	resumed := false
	if read.resumeFrom != 0 {
		defer func() {
			if resumed {
				w.logWarmUp(scan, time.Since(started), false, true)
			}
		}()
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	w.mu.Lock()
	completes := w.completes(generation)
	if generation == w.generation {
		w.clearIdleArm()
		w.waitSince = time.Time{}
	}
	if !completes && generation == w.generation {
		w.reading = false
	}
	if completes && read.resumeFrom != 0 && !certified {
		w.readAgainLater(generation, 0, replayGapCause)
		completes = false
	}
	w.mu.Unlock()
	if !completes {
		return
	}
	if read.resumeFrom == 0 {
		w.cache.CompleteRead(read)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	completes = w.completes(generation)
	if generation == w.generation {
		w.reading = false
	}
	if completes {
		if certified {
			w.replayComplete = true
			w.replayThrough = replay.through
			w.replayState = state
		}
		resumed = read.resumeFrom != 0
		w.following = true
		w.completedOnce = true
		w.staleSince = time.Time{}
		w.advanceApplied(read.Epoch, read.LastSeq)
		w.rereads = 0
		w.incompleteSince, w.incompleteRuns, w.incompleteErr = time.Time{}, 0, nil
		w.armScheduledRead(generation)
		w.wakeComplete()
	}
}

func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && w.reading && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}
