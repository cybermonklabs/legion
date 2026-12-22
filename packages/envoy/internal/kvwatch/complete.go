// A read's completion: once its scan has ended, a read confirms its stream and, unless the stream's
// leader gave that answer and it shows nothing past what the read applied, reads the newest record
// of its keys from the stream's leader and waits for its consumer to deliver it; only then does it
// have the cache sweep and record that the copy follows its bucket. consume, in kvwatch.go, drives
// it.

package kvwatch

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// tellScanEnded tells a cache that asks (ScanEnd) that generation's scan has ended at its nil,
// under applyMu as the other hooks are called, while generation is still current.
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

// completeRead completes generation's read, whose scan delivered every record. It first reads the
// bucket's stream (streamBeforeCompletion): nats.go's ordered consumer can move onto a bucket
// recreated during the scan and end the scan with records of two streams, so a read is complete
// only of the stream it was installed on.
//
// Then the read must hold every record stored before its scan ended: a record stored after the
// watch made its consumer, and before the scan's nil, is delivered after that nil, so a read that
// completed at the nil would follow its bucket without it, and serve a list that leaves out a
// session another listener registered while this one's read began. Where the stream's leader gave
// the answer to that stream read and its last sequence is at or below what the read applied
// (caughtUp), the read holds them all and completes now. Otherwise it reads the newest record of
// its keys the bucket holds from the stream's leader (settleFor); when the consumer has not yet
// delivered that record, completeRead arms the scan's idle wait on idle and returns its sequence,
// and consume completes the read once its consumer delivers a record at or past it
// (finishWaitedRead), or ends it when the consumer delivers nothing for the idle timeout
// (expireWait). Otherwise it completes the read now and returns 0. A read of that record that
// fails, as it does while the stream has no leader, completes nothing, counts toward ReadErr and is
// read again (readIncomplete).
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
	w.finishRead(generation, read)
	return 0
}

// finishWaitedRead completes generation's read once its consumer has delivered the record the
// read waited for (completeRead's settle), after reading the bucket's stream again as completeRead
// does before it waits (streamBeforeCompletion): the bucket can have been deleted or created again
// while the read waited. The read's wait ends either way.
func (w *Watcher) finishWaitedRead(generation uint64, read Read) {
	if check, _ := w.streamBeforeCompletion(generation); check == streamReplaced || check == streamUnread {
		w.endWait(generation)
		return
	}
	w.finishRead(generation, read)
}

// expireWait ends generation's wait for its newest record (completeRead's settle), whose consumer
// delivered nothing for the idle timeout, without completing the read. A read that may no longer
// complete (completes), as after a disconnect, ends through finishRead, which refuses it, counts
// for nothing and arms no re-read: the reconnect's Rewatch reads the bucket again. Otherwise the
// bucket's stream is read first, in completeRead's order (confirmStream): a consumer left on a
// bucket deleted, or deleted and created again, never delivers the record, so the read counts for
// nothing and is left to what that read did, the re-read of a recreated bucket it arms, or for a
// deleted one the stream probe's once the bucket is created again. Any other finding counts the
// read toward ReadErr and reads the bucket again (readIncomplete), a stream read that failed under
// its own cause.
func (w *Watcher) expireWait(generation uint64, read Read, settle uint64) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		w.finishRead(generation, read)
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

// endWait ends generation's wait for its newest record (waitSince) while generation is current.
func (w *Watcher) endWait(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.waitSince = time.Time{}
	}
}

// streamBeforeCompletion reads the bucket's stream before generation's read completes, while the
// read may still complete (completes), and reports what it found (confirmStream), or
// streamMoot, sending nothing, for a read that may not: one a probe's finding, a disconnect or a
// stop took that right from, which finishRead then refuses. Another stream, or none, stops the
// copy following, and a recreated bucket is read again (confirmStream); a stream read that fails
// arms the re-read (readAgainLater), as a timed-out scan does. Either completes nothing. With
// streamSame it reports the stream's state that read found.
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

// caughtUp reports, under mu, whether state, the current read's stream read sent once its scan
// ended, says the read already holds every record stored before that read: the stream's leader gave
// the answer (bus.StreamState.FromLeader, whose answeredByLeader says which copies answer
// otherwise) and its last sequence is at or below what the read applied. Any other copy answers
// from its own store, whose last sequence can lack a write the stream acknowledged, so it says
// nothing either way. One case is left: a deposed leader cut off in a minority partition still
// answers STREAM.INFO as the leader, so caughtUp vouches for its answer; any read served inside a
// cut-off minority is stale until the partition heals.
func (w *Watcher) caughtUp(state bus.StreamState) bool {
	return state.FromLeader && state.LastSeq <= w.applied
}

// settleFor is the stream sequence a read must have applied a record at or past before it
// completes: the newest record the bucket's stream holds of the keys the watcher watches, read from
// the stream's leader once the scan has ended (bus.KeyValue.LastRevisionFromLeader), or 0 when the
// stream holds none. Not the stream's LastSeq: a record of a key a watcher of some keys (WithKeys)
// does not watch is never delivered to it, and the message at LastSeq may be gone, expired or
// purged (kvchunk's marker purge), which no consumer delivers either. A record the scan delivered
// is at or below what the read has applied, so completeRead waits only for one past it.
func (w *Watcher) settleFor() (uint64, error) {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	return kv.LastRevisionFromLeader(context.Background(), w.keys)
}

// finishRead completes generation's read once nothing it waits for remains (completeRead). Under
// applyMu, so no other hook runs between the check and the state write, it checks the read may
// still complete (completes), has the cache sweep what the read did not find (CompleteRead), and
// only then records that the copy follows its bucket, so expiry that waits on following resumes
// only after the sweep. A read whose right to complete was taken meanwhile completes nothing - a
// probe that found the bucket recreated or deleted, even after the read's own stream read
// (streamBeforeCompletion) found it the same - so the deleted bucket's copy is never swept and
// served as following; a recreated bucket is read again, a deleted one once it is created again. A
// recreate found, or a disconnect, between the sweep and the state write skips the write: the read
// did deliver every record of the stream it read, so its sweep stands, and the copy stays not
// following until the next read. A read that completes arms the generation's scheduled read
// (WithScheduledRead), so its wait counts from this completion, starts the re-read backoff again
// (WithRereadBackoff) and ends ReadErr's run. The read's wait ends whether or not it completes.
func (w *Watcher) finishRead(generation uint64, read Read) {
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	w.mu.Lock()
	completes := w.completes(generation)
	if generation == w.generation {
		w.clearIdleArm()
		w.waitSince = time.Time{}
	}
	// The read stays under way across CompleteRead: that call is the cache's own work, it is made
	// with mu released, and a reader asking in between would otherwise find a copy that neither
	// follows its bucket nor is being read - a copy NeedsRead reports, and the listener's
	// self-health check rebuilds (cmd/listener/main.go, errCacheNeedsRead), while nothing at all
	// is wrong with it. A read that cannot complete ends here instead, and clears it now.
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
		w.armScheduledRead(generation)
		// The copy can be served now, so a caller waiting for one (WaitComplete) is released.
		w.wakeComplete()
	}
}

// completes reports, under mu, whether generation's read may complete: it is still the current
// one and still under way (reading), the watcher is not stopped, no terminal error is recorded,
// and no disconnect came since its watch began. Whatever takes a read's right to complete clears
// reading: a stream read that finds the bucket recreated or deleted, whoever sent it, the read
// itself or the probe (confirmStream, stopFollowing), a Check that finds a recreate or a
// Disconnected (stopFollowing), a re-read armed in its place (readAgainLater) and the watcher's
// own end (recordEnd). The error term says the same of a Check's recreate and the watcher's own
// end, and the disconnect term of a Disconnected.
func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && w.reading && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}
