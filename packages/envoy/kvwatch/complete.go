package kvwatch

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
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

func (w *Watcher) completeRead(generation uint64, read Read, idle chan<- struct{}, got *deliveries) (waits bool) {
	switch check, state := w.streamBeforeCompletion(generation); check {
	case streamReplaced, streamUnread:
		return false
	case streamSame:
		w.mu.RLock()
		caughtUp := w.caughtUp(state)
		w.mu.RUnlock()
		endedByLaterWrite := got.last > read.LastSeq && !read.lostFences
		if caughtUp && !endedByLaterWrite {
			break
		}
		settle, err := w.settleFor(got.last)
		if err != nil {
			w.logger().Warn(w.name+" could not read the newest record of its keys once its scan ended; its cache is read again",
				slog.String("bucket", w.bucket), slog.String("error", err.Error()))
			w.readIncomplete(generation, newestUnreadCause, err)
			return false
		}
		got.newest = settle
		if endedByLaterWrite || !state.FromLeader || settle < state.LastSeq {
			return w.awaitHeld(generation, read, state.LastSeq, idle, got)
		}
		if w.armWait(generation, settle, idle, got) {
			return true
		}
	}
	w.finishRead(generation, read)
	return false
}

func (w *Watcher) finishWaitedRead(generation uint64, read Read, got *deliveries) {
	switch check, _ := w.streamBeforeCompletion(generation); check {
	case streamReplaced, streamUnread:
		w.endWait(generation)
		return
	case streamSame:
		if read.lostFences && got.owed != nil {
			w.readIncomplete(generation, lostFencesCause, errors.New("its bucket was recreated, and an older record may have removed a newer row"))
			return
		}
	}
	w.finishRead(generation, read)
}

func (w *Watcher) expireWait(generation uint64, read Read, got *deliveries) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		w.finishRead(generation, read)
		return
	}
	cause := unsettledCause
	switch check, state := w.confirmStream(generation); check {
	case streamReplaced:
		w.endWait(generation)
		return
	case streamUnread:
		cause = unconfirmedCause
	case streamSame:
		if len(got.owed) > 0 && w.endsAtList(generation, read, max(got.settle, got.last, state.LastSeq), got) {
			return
		}
	}
	w.readIncomplete(generation, cause, got.undelivered(w.scanIdle))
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

func (w *Watcher) settleFor(delivered uint64) (uint64, error) {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	newest, err := kv.LastRevisionFromLeader(context.Background(), w.keys)
	for errors.Is(err, bus.ErrUnreadableSubject) {
		readable, nextErr := nextReadable(context.Background(), kv, w.keys, delivered)
		if nextErr != nil || readable == delivered {
			return readable, nextErr
		}
		delivered = readable
		newest, err = kv.LastRevisionFromLeader(context.Background(), w.keys)
	}
	return newest, err
}

func nextReadable(ctx context.Context, kv bus.KeyValue, keys string, delivered uint64) (uint64, error) {
	next, err := kv.NextFromLeader(ctx, keys, delivered+1)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return delivered, nil
	}
	if err != nil {
		return 0, err
	}
	return next.Revision(), nil
}

func (w *Watcher) finishRead(generation uint64, read Read) {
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
		w.incompleteSince, w.incompleteRuns, w.incompleteErr = time.Time{}, 0, nil
		w.unreadKeys = read.unread
		w.armScheduledRead(generation)
		w.wakeComplete()
	}
}

func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && w.reading && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}
