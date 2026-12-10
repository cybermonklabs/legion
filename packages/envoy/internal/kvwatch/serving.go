package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrRefilling is what Servable answers while the copy cannot be served: no read has completed
// yet, or the copy has not followed the bucket for longer than the stale bound.
var ErrRefilling = errors.New("kvwatch: the cache has no complete read of its bucket recent enough to serve")

// defaultStaleBound is how long a copy that stopped following its bucket is still served. It is
// under half the 5-minute live window of a session record (session.LiveWindow), so a copy within
// it still reads a session that registers on time as live. Within it, the reconnect hook and the
// listener's 30 s self-health rebuild normally complete a read.
const defaultStaleBound = 2 * time.Minute

// boundFor is the stale bound of a stream whose MaxAge is maxAge: staleBound, or half the MaxAge
// when that is shorter, so a copy is never served once most of its records would have expired.
func (w *Watcher) boundFor(maxAge time.Duration) time.Duration {
	if maxAge > 0 {
		return min(w.staleBound, maxAge/2)
	}
	return w.staleBound
}

// Servable reports whether the copy can be served: nil once a read has completed and the copy
// either follows its bucket or stopped following it no longer ago than the stale bound (2 minutes
// unless WithStaleBound set another, or half the stream's MaxAge when that is shorter), and
// ErrRefilling otherwise. It reads the
// watcher's state only, never the cache, so a caller may ask it under the cache's mutex.
func (w *Watcher) Servable() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.servable()
}

// servable is Servable's reading, under mu. WaitComplete takes it together with the terminal error
// and the stop, in one reading, so a copy whose bucket Check found recreated is never answered
// servable while the view behind it refuses every read.
func (w *Watcher) servable() error {
	if w.completedOnce && (w.following || w.now().Sub(w.staleSince) <= w.bound) {
		return nil
	}
	return ErrRefilling
}

// WaitComplete blocks until the copy can be served, the state Servable reports, and then returns
// nil: a view that answers no read until then (store.Registry.RolesHeldBy) gates its caller on
// this rather than on WaitReady, which a read whose scan timed out releases too. Being servable is
// not one-way -- a copy that stopped following its bucket is refused again once its stale episode
// outlasts the bound -- so this reads the state again after every wake-up and returns nil only on
// a reading that says servable; a read whose scan timed out is read again by the watcher itself
// until one does. It returns early, rather than waiting ctx out, when no read will complete: the
// current watcher's terminal error (Err), which only a Rewatch clears, and a stop, after which the
// watcher arms nothing. The error is read before servability, as RolesHeldBy reads it, so a
// watcher Check found on a recreated bucket never answers this wait nil while that view still
// refuses every read. Callers bound ctx, whose error it returns when ctx ends first: a bucket can
// be unreachable.
func (w *Watcher) WaitComplete(ctx context.Context) error {
	return w.waitFor(ctx, func() bool { return w.servable() == nil })
}

// WaitFollowing blocks until the copy follows its bucket (Following), and then returns nil: a caller
// that must answer from a copy a read has confirmed since the copy last stopped following, not from
// one served through a stale episode, waits on this rather than on WaitComplete
// (cistore.VerifyWatch's listing, right after a repair or a re-read began a read). It returns early,
// as WaitComplete does, on the current watcher's terminal error (Err) and on a stop, and with ctx's
// error when ctx ends first.
func (w *Watcher) WaitFollowing(ctx context.Context) error {
	return w.waitFor(ctx, func() bool { return w.following })
}

// waitFor is WaitComplete's and WaitFollowing's wait: it blocks until ready, read under mu, holds,
// and then returns nil. Each reading takes ready together with the current watcher's terminal error
// (Err), the stop and the channel wakeComplete closes, under mu, so no wake-up between the reading
// and the wait is lost. The error is read first, then ready, then the stop, after which the watcher
// arms nothing; ctx's error is returned when ctx ends first.
func (w *Watcher) waitFor(ctx context.Context, ready func() bool) error {
	for {
		w.mu.RLock()
		err, stopped, done, changed := w.err, w.stopped, ready(), w.completeChanged
		w.mu.RUnlock()
		switch {
		case err != nil:
			return err
		case done:
			return nil
		case stopped:
			return fmt.Errorf("%s watcher stopped before a read of its bucket completed", w.name)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// wakeComplete wakes every waiter of WaitComplete and WaitFollowing (waitFor), which then reads the
// state the caller changed. The caller holds mu for writing, so a waiter that took the channel
// before this reading of the state is woken, and one that takes it after reads the new state with
// the channel that replaces the closed one.
func (w *Watcher) wakeComplete() {
	close(w.completeChanged)
	w.completeChanged = make(chan struct{})
}

// Following reports whether the copy follows its bucket: a read has completed since the copy last
// stopped following (a watch installing a new read, the current watcher's own end, a deleted or
// recreated bucket a read of its stream found, a recreate Check found, or a disconnect).
func (w *Watcher) Following() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.following
}

// Progress is what one WaitCaughtUp barrier found: whether the copy caught up to the bucket
// stream's LastSeq as read at the barrier's start, the highest stream sequence the current read
// had applied, and that LastSeq.
type Progress struct {
	CaughtUp bool
	Applied  uint64
	LastSeq  uint64
}

// WaitCaughtUp reads the bucket's stream once (bus.KeyValue.ReadStreamState, bounded by
// bus.RequestTimeout and ctx), then waits at most bound for the current read to have applied a
// record at or past the stream's LastSeq, reporting whether it caught up together with the read's
// applied sequence and LastSeq. The bound uses WithAfterFunc (time.AfterFunc by default), so a
// test fires it through the watcher's timer seam. A bound of 0 or less arms no timer and answers
// at the first reading.
//
// What it proves: on CaughtUp, the copy is on the same stream incarnation the read answered for,
// in the revision space and proof generation the barrier began in, and either that stream held no
// messages (Msgs == 0, so no manifest can name a chunk) or the current read reached LastSeq: it
// completed with the copy complete through a revision at or past it (the read's prefix, the
// highest revision its own consumer delivered, or the LastSeq of a read certified, completeRead),
// or the current watcher, since its watch installed, handed Cache.Apply a record at or
// past it. Only that read's own progress counts, since every whole read's install starts applied
// again at 0, and a resumed read's at the revision it resumes after. A watcher delivers in stream
// order, so once that read has completed too (Following, which the caller checks), every record the
// bucket stored up through LastSeq is in the copy, or a later record of its key. A read of a stream
// whose last records were purged (a purged tail) reaches LastSeq only with a later record.
//
// The one window left is a record stored after the current read's own stream read, past its
// Read.LastSeq, that reached the copy before the current watcher delivered it: one a write site
// applied, which the read's marks keep (Copy.BeginRead names the gaps they miss), or one the
// replaced watcher delivered before the install, which the read can sweep until the current
// watcher delivers it. Neither counts toward applied, so a barrier whose LastSeq reaches such a
// record waits for the current watcher's own delivery of it.
//
// What it does not prove: it does not prove the copy still follows its bucket (the caller checks
// Following before and after), nor that no record landed after the stream read, nor that the copy
// has no lag once WaitCaughtUp returns. It reports behind (CaughtUp false, nil error) when the
// stream read names a stream other than the one the watcher reads (its creation time or Raft
// group, as confirmStream compares), when it finds the stream back at a lower sequence than the
// point taken before it, which takes the rollback transition (rollBackLocked) and so arms the
// copy's repair, when a new epoch installs, an invalidation, a disconnect (Disconnected) or a Stop
// comes after the point was taken, its answer included, or when bound passes before applied
// reaches LastSeq; a read installed in the same epoch and proof generation with no disconnect
// between starts applied again, and the wait goes on for that read's progress. A disconnect and a
// Stop wake the wait (wakeApplied). It returns the stream read's error when that read fails, and
// ctx.Err() when ctx ends the wait.
func (w *Watcher) WaitCaughtUp(ctx context.Context, bound time.Duration) (Progress, error) {
	w.mu.RLock()
	kv, point := w.kv, w.pointLocked()
	w.mu.RUnlock()
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return Progress{}, err
	}
	expired := bound <= 0
	var passed <-chan struct{}
	if !expired {
		fired := make(chan struct{}, 1)
		timer := w.after(bound, notify(fired))
		defer timer.Stop()
		passed = fired
	}
	w.mu.Lock()
	if !w.pointHoldsLocked(point) {
		progress := Progress{Applied: w.applied, LastSeq: state.LastSeq}
		w.mu.Unlock()
		return progress, nil
	}
	if w.wentBackLocked(point, state) {
		w.rollBackLocked(true)
		progress := Progress{Applied: w.applied, LastSeq: state.LastSeq}
		w.mu.Unlock()
		w.logWentBack(state, point.reference)
		return progress, nil
	}
	for {
		progress := Progress{Applied: w.applied, LastSeq: state.LastSeq}
		switch {
		case w.stopped || w.disconnects != point.disconnects || w.epoch != point.Epoch ||
			w.proofGeneration != point.ProofGeneration || w.stream.IsZero() || !w.sameStreamLocked(state):
			w.mu.Unlock()
			return progress, nil
		case state.Msgs == 0 || progress.Applied >= state.LastSeq:
			w.mu.Unlock()
			progress.CaughtUp = true
			return progress, nil
		case expired:
			w.mu.Unlock()
			return progress, nil
		}
		if w.appliedChanged == nil {
			w.appliedChanged = make(chan struct{})
		}
		changed := w.appliedChanged
		w.mu.Unlock()
		select {
		case <-changed:
		case <-passed:
			expired = true
		case <-ctx.Done():
			return progress, ctx.Err()
		}
		w.mu.Lock()
	}
}

// wakeApplied wakes every WaitCaughtUp waiter, under mu. appliedChanged is created only when a
// waiter blocks, so steady-state Apply calls allocate nothing.
func (w *Watcher) wakeApplied() {
	if w.appliedChanged != nil {
		close(w.appliedChanged)
		w.appliedChanged = nil
	}
}

// advanceApplied raises applied to seq for a record of the current epoch and wakes every
// WaitCaughtUp waiter, under mu.
func (w *Watcher) advanceApplied(epoch, seq uint64) {
	if epoch == w.epoch && seq > w.applied {
		w.applied = seq
		w.wakeApplied()
	}
}

// Disconnected says the connection the watcher reads through was lost. nats.go reconnects forever
// and keeps the watcher's subscription open through the outage, so the watcher does not end and
// nothing else would say its copy stopped following the bucket: the listener calls this from the
// bus's disconnect hook (bus.Client.AddDisconnectHook). The copy stops following, its stale episode
// begins unless one is under way, a read under way completes nothing, no record the current read
// hands on from then moves the revision the copy is complete through (advanceThroughLocked), a
// barrier under way proves nothing (WaitCaughtUp, which it wakes), and the scheduled read is
// disarmed, as are the answered probes the copy had not applied and the missed change they timed
// (clearCandidatesLocked): what the stream holds is the reconnect's to read. The reconnect hook's
// Rewatch then reads the bucket again from where the copy stood as the connection went down, and
// that read's completion follows it once more and arms the next scheduled read. nats.go hands the
// disconnect to its callback goroutine and redials without waiting for it, so the current read's
// consume can find the reconnect first (readLife) and take this same step itself (lifeEnded). The
// report that follows takes it again over a copy already stopped: only a read a Rewatch began
// between the two completes nothing more, and the reconnect hook's Rewatch, which comes after the
// report, reads again.
func (w *Watcher) Disconnected() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.disconnectedLocked()
}

// disconnectedLocked is what a disconnect does to the copy (Disconnected), under mu.
func (w *Watcher) disconnectedLocked() {
	w.disconnects++
	w.stopFollowing()
	w.wakeApplied()
	// The reconnect hook's Rewatch reads the bucket once the connection is back, and a scheduled
	// read fired during the outage would only fail, and be armed again, until it is.
	w.clearScheduledArm()
	w.clearCandidatesLocked()
}

// lifeEnded is the disconnect generation's consume found: the first record, or the scan's nil, it
// took in hand after the read's connection reconnected (readLife). The copy is then what a reported
// disconnect leaves (disconnectedLocked): not following, a barrier under way woken with no proof,
// the scheduled read and the answered probes disarmed, and, unless a re-read is already due, in
// need of a read (NeedsRead) that a Rewatch makes. A watcher no disconnect hook reaches, as a
// Dispatch process's CI verify watch, learns of the outage only so, and has its copy repaired
// rather than left following while nothing proves it complete; one the listener's hook reaches
// learns of it before the hook's own report. It does nothing once generation is no longer the
// current one, since a watch has replaced the read it found ended, nor after a stop, nor once a
// disconnect was reported since the read's watch began: that report ended the read already, and
// counting another would take the right to complete from the read of a Rewatch that began after
// it.
func (w *Watcher) lifeEnded(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || generation != w.generation || w.disconnects != w.readDisconnects {
		return
	}
	w.disconnectedLocked()
}

// NeedsRead reports whether the copy does not follow its bucket and no read is under way to make
// it: the current generation's scan has ended or never began, and no re-read (of a timed-out scan,
// or of a recreated bucket a read of its stream found) is armed. Such a copy is repaired by nothing
// but a Rewatch, for instance when the reconnect hook's Rewatch failed while the old watcher
// survived, so the listener's self-health check reads it as a watcher to rebuild. A watcher with a
// re-read backoff that retired its read while the re-read waits (retire) needs one too once its
// connection is closed: nats.go never opens a closed connection again, so the re-read would only
// meet it, and no subscription is left whose end would record the close. Only such a watcher has no
// subscription and no error while a re-read is armed, so a watcher with no backoff, the listener's
// caches among them, needs a read only in the first case. A stopped watcher needs nothing.
func (w *Watcher) NeedsRead() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.stopped || w.following {
		return false
	}
	if !w.reading && w.rereadTimer == nil {
		return true
	}
	return w.err == nil && w.watcher == nil && w.rereadTimer != nil && connectionClosed(w.kv, nil)
}

// stopFollowing records that the copy no longer follows its bucket, under mu: the read under way,
// if any, can no longer restore following, and the stale episode begins unless one already has, so
// one episode runs from the first stop to the next completed read across any number of failed
// reads.
func (w *Watcher) stopFollowing() {
	w.following = false
	w.reading = false
	w.markStale()
}

// markStale begins the stale episode unless one is under way, under mu.
func (w *Watcher) markStale() {
	if w.staleSince.IsZero() {
		w.staleSince = w.now()
	}
}
