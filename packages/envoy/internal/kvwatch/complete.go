// A read's completion: once its scan has ended, a read confirms its stream, reads the newest record
// of its keys from the stream's leader, waits for its consumer to deliver it, and only then has the
// cache sweep and records that the copy follows its bucket. consume, in kvwatch.go, drives it.

package kvwatch

import (
	"context"
	"log/slog"
	"time"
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

// completeRead completes generation's read, whose scan delivered every record. While the read may
// complete, it first reads the bucket's stream, outside the locks (confirmStream): nats.go's ordered
// consumer can move onto a bucket recreated during the scan and end the scan with records of two
// streams, so a read is complete only of the stream it was installed on. Another stream, or none,
// stops the copy following and completes nothing, and the new bucket is read again; a stream read
// that fails completes nothing and is read again (readAgainLater), as a timed-out scan is.
//
// Then it reads the newest record of its keys the bucket holds (settleFor), which the read must
// hold before it completes: a record stored after the watch made its consumer, and before the
// scan's nil, is delivered after that nil, so a read that completed at the nil would follow its
// bucket without it, and serve a list that leaves out a session another listener registered while
// this one's read began. When the consumer has not yet delivered that record, completeRead arms the
// scan's idle wait on idle and returns its sequence, and consume completes the read once its
// consumer delivers a record at or past it (finishWaitedRead), or reads the bucket again when the
// consumer delivers nothing for the idle timeout. Otherwise it completes the read now and returns
// 0. A read of that record that fails completes nothing and is read again.
func (w *Watcher) completeRead(generation uint64, read Read, idle chan<- struct{}) uint64 {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if completes {
		switch w.confirmStream(generation) {
		case streamReplaced:
			return 0
		case streamUnread:
			w.readAgainLater(generation, unconfirmedCause)
			return 0
		case streamSame:
			// A stopped or replaced generation (streamMoot) needs no read of its newest record:
			// it completes nothing (finishRead below).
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
	}
	w.finishRead(generation, read)
	return 0
}

// finishWaitedRead completes generation's read once its consumer has delivered the record the
// read waited for (completeRead's settle). It reads the bucket's stream again first, as
// completeRead does before it waits: the bucket can have been deleted or created again while the
// read waited, and a read completes only of the stream it was installed on. Another stream, or
// none, completes nothing, and the new bucket is read again (confirmStream); a stream read that
// fails completes nothing and is read again (readAgainLater). The probe, which goes on while the
// read waits, can find the recreate first, and then the read completes nothing either
// (finishRead, mayComplete).
func (w *Watcher) finishWaitedRead(generation uint64, read Read) {
	switch w.confirmStream(generation) {
	case streamReplaced:
		return
	case streamUnread:
		w.readAgainLater(generation, unconfirmedCause)
		return
	}
	w.finishRead(generation, read)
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
// still complete (mayComplete), has the cache sweep what the read did not find (CompleteRead), and
// only then records that the copy follows its bucket, so expiry that waits on following resumes
// only after the sweep. A read that waited for its consumer (completeRead's settle) may have lost
// the right to complete meanwhile: a stream read that found the bucket recreated or deleted stops
// the copy following and clears the read (confirmStream, stopFollowing), and a re-read armed by
// the read's own idle wait clears it too (readAgainLater). Such a read completes nothing, so the
// deleted bucket's copy is never swept and served as following; the re-read that was armed reads
// the bucket again. A recreate found, or a disconnect, between the sweep and the state write skips
// the write: the read did deliver every record of the stream it read, so its sweep stands, and the
// copy stays not following until the next read. A read that completes arms the generation's
// scheduled read (WithScheduledRead), so its wait counts from this completion, and starts the
// re-read backoff again (WithRereadBackoff).
func (w *Watcher) finishRead(generation uint64, read Read) {
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	w.mu.Lock()
	completes := w.mayComplete(generation)
	if generation == w.generation {
		w.clearIdleArm()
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
	completes = w.mayComplete(generation)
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
		// The copy can be served now, so a caller waiting for one (WaitComplete) is released.
		w.wakeComplete()
	}
}

// completes reports, under mu, whether generation's read may complete: it is still the current
// one, the watcher is not stopped, no terminal error is recorded (its own end, or a recreate Check
// found), and no disconnect came since its watch began.
func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}

// mayComplete reports, under mu, whether generation's read may complete (completes) and is still
// under way: nothing has taken from it the right to complete since its watch installed it, as a
// stream read that finds the bucket recreated or deleted does (stopFollowing), or a re-read armed
// in its place (readAgainLater).
func (w *Watcher) mayComplete(generation uint64) bool {
	return w.completes(generation) && w.reading
}
