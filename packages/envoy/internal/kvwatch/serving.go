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

// ErrNotFromLeader is what WaitCaughtUp answers when a copy of the bucket's stream other than its
// leader answered its stream read (bus.StreamState.FromLeader): that copy's sequence space can lack
// a write the stream acknowledged, so the answer proves the copy neither caught up nor behind.
var ErrNotFromLeader = errors.New("kvwatch: a copy other than the stream's leader answered the stream read")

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

// ErrReadIncomplete is what ReadErr wraps: for longer than the copy's stale bound, the watcher's
// reads of its bucket have not completed, failing or still waiting for the newest record of their
// keys.
var ErrReadIncomplete = errors.New("kvwatch: no read of the bucket completed")

// ReadErr reports reads of the bucket that have not completed for the stale bound (2 minutes
// unless WithStaleBound set another, or half the stream's MaxAge when that is shorter), or nil. A
// watcher whose reads fail so keeps running, so Err stays nil, and a read of its bucket's stream
// (Check) answers: this is what says its copy has stopped following for want of the newest record
// of its keys. It says nothing of a copy whose scans keep timing out (below).
//
// It reports an unbroken run of reads that completeRead read again without completing
// (readIncomplete), measured from the first one's wait for its newest record, or from its failure
// for one that never waited. A read counts when its read of the newest record of its keys from the
// stream's leader fails, or when its wait for that record outlasts the idle timeout whatever the
// stream read after it finds, unless that read finds the bucket deleted or created again
// (expireWait). It counts only while it may still complete (completes): one a disconnect, a stop
// or a probe's finding took that right from counts for nothing, and so does one whose scan timed
// out or whose stream read at completion failed or found the bucket replaced. None of those
// changes a run; only a read that completes ends it (finishRead).
//
// Before a run, it reports a read still waiting for its newest record, measured from when
// completeRead armed the wait, until the wait ends: the read ends past it, completed or not, the
// wait expires, the watcher retires the read for a re-read (retire), or the read's generation ends
// (a new watch, the watcher's own end, Stop).
//
// The error names the watcher and its bucket, how long the reads have not completed, and the run's
// count and last error, and wraps ErrReadIncomplete.
func (w *Watcher) ReadErr() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	since := w.incompleteSince
	if w.incompleteRuns == 0 {
		since = w.waitSince
	}
	if since.IsZero() {
		return nil
	}
	waiting := w.now().Sub(since)
	if waiting < w.bound {
		return nil
	}
	if w.incompleteRuns == 0 {
		return fmt.Errorf("%s (KV bucket %s): %w for %s, past the %s stale bound: the read is still waiting for the newest record of its keys",
			w.name, w.bucket, ErrReadIncomplete, waiting.Round(time.Second), w.bound)
	}
	return fmt.Errorf("%s (KV bucket %s): %w for %s over %d reads, past the %s stale bound: %w",
		w.name, w.bucket, ErrReadIncomplete, waiting.Round(time.Second), w.incompleteRuns, w.bound, w.incompleteErr)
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
// What it proves: on CaughtUp, the copy is on the same stream incarnation the read answered for
// and either that stream held no messages (Msgs == 0, so no manifest can name a chunk) or the
// current read reached LastSeq: it completed at a Read.LastSeq at or past it (which covers a tail
// message since purged or expired whose revision no scan delivers), or the current watcher, since
// its watch installed, handed Cache.Apply a record at or past it. Only that read's own progress
// counts, since every install starts applied again at 0. A watcher delivers in stream order, so
// once that read has completed too (Following, which the caller checks), every record the bucket
// stored up through LastSeq is in the copy, or a later record of its key.
//
// The one window left is a record stored after the current read's own stream read, past its
// Read.LastSeq, that reached the copy before the current watcher delivered it: one a write site
// applied, which the read's marks keep (Copy.BeginRead names the gaps they miss), or one the
// replaced watcher delivered before the install, which the current read does not complete without:
// it completes only once the current watcher has delivered the newest record its keys held when its
// scan ended (completeRead). Neither counts toward applied, so a barrier whose LastSeq reaches such
// a record waits for the current watcher's own delivery of it.
//
// What it does not prove: it does not prove the copy still follows its bucket (the caller checks
// Following before and after), nor that no record landed after the stream read, nor that the copy
// has no lag once WaitCaughtUp returns. It reports behind (CaughtUp false, nil error) when the
// stream read names a stream other than the one the watcher reads (as confirmStream compares),
// when a new epoch installs during the wait, or when bound passes before applied reaches LastSeq;
// a read installed in the same epoch during the wait starts applied again, and the wait goes on
// for that read's progress. It returns the stream read's error when that read fails,
// ErrNotFromLeader when a copy other than the stream's leader answered it, and ctx.Err() when ctx
// ends the wait.
func (w *Watcher) WaitCaughtUp(ctx context.Context, bound time.Duration) (Progress, error) {
	state, err := w.KV().ReadStreamState(ctx)
	if err != nil {
		return Progress{}, err
	}
	if !state.FromLeader {
		return Progress{}, fmt.Errorf("read %s's stream: %w", w.bucket, ErrNotFromLeader)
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
	epoch := w.epoch
	for {
		progress := Progress{Applied: w.applied, LastSeq: state.LastSeq}
		switch {
		case w.epoch != epoch || w.stream.IsZero() || !state.Created.Equal(w.stream):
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

// StaleEpisode reports, in one reading, when the copy's current stale episode began and whether
// the copy can be served (Servable). The episode begins at the first stop since the read that
// last completed (stopFollowing) and runs across any number of reads that complete nothing, a
// disconnect during a read's completion included, until a read restores following. The time is
// zero while the copy follows its bucket: completeRead clears it under mu in the write that
// restores following. It is measured on the watcher's clock (WithNow). The session registry's
// listings and live count under session.AtStaleEpisodeStart judge their rows' ages at that moment
// while the copy is served unfollowed, since the copy cannot see the records that renewed them
// then, and at the current time otherwise.
func (w *Watcher) StaleEpisode() (since time.Time, servable bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.staleSince, w.servable() == nil
}

// Disconnected says the connection the watcher reads through was lost. nats.go reconnects forever
// and keeps the watcher's subscription open through the outage, so the watcher does not end and
// nothing else would say its copy stopped following the bucket: the listener calls this from the
// bus's disconnect hook (bus.Client.AddDisconnectHook). The copy stops following, its stale episode
// begins unless one is under way, a read under way completes nothing, and the scheduled read is
// disarmed. The reconnect hook's Rewatch then reads the bucket again, and that read's completion
// follows it once more and arms the next scheduled read.
func (w *Watcher) Disconnected() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.disconnects++
	w.stopFollowing()
	// The reconnect hook's Rewatch reads the bucket once the connection is back, and a scheduled
	// read fired during the outage would only fail, and be armed again, until it is.
	w.clearScheduledArm()
}

// NeedsRead reports whether the copy does not follow its bucket and no read is under way to make
// it: the current generation's read has ended - its scan's end, and any wait past it for its
// consumer (completeRead) - or never began, and no re-read (of a timed-out scan, or of a recreated
// bucket a read of its stream found) is armed. Such a copy is repaired by nothing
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
