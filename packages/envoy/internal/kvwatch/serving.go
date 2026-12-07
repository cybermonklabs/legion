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

// ErrUnverified is what ReadErr wraps: for longer than the copy's stale bound, reads of the bucket
// have failed to settle past their barrier and be verified, or one is still waiting, and none
// completed. A settlement fails (settleFailed) when the barrier is not written
// (TestReadErrReportsAReadFailureThatOutlastsTheStaleBound), when the consumer does not reach it in
// time (TestAReadsWaitPastItsBarrierIsBoundedAndReported,
// TestReadErrCountsATimedOutWaitWhoseStreamCheckFails), or when the key list or a leader read after
// it fails (TestReadErrCountsAReadWhoseKeyListFailsAfterTheBarrier,
// TestReadErrCountsAReadWhoseLeaderReadFailsAfterTheBarrier).
var ErrUnverified = errors.New("kvwatch: no read could read its bucket past a barrier")

// ReadErr reports reads that have failed to settle past their barrier and be verified, or are
// still waiting to, for the stale bound with none completing: 2 minutes, or half the stream's
// MaxAge when that is shorter. Each path below names the test that pins it (read_err_paths_test.go,
// settle_test.go and without_writes_read_err_test.go).
//
// It measures from when the first of them began waiting past its barrier (beginSettle), or, for a
// watcher whose holder writes no key of its bucket (WithoutWrites), whose read writes no barrier,
// from its scan's end, when its reads from the stream's leader begin (settleWithoutBarrier): an
// unbroken run of reads whose settlement failed (settleFailed, readAgainUnverified), or, before any
// has failed, the one still waiting (TestAReadsWaitPastItsBarrierIsBoundedAndReported), a read
// with no barrier whose key list or leader reads have not answered among them
// (TestAWatcherThatMayNotWriteReportsReadsThatDoNotAnswerPastTheStaleBound). A read that may still
// complete adds to the run when:
//
//   - its barrier write fails (TestReadErrReportsAReadFailureThatOutlastsTheStaleBound);
//   - its wait past the barrier times out, whatever the stream check after the timeout answers
//     unless it finds the bucket replaced: a check that answers
//     (TestAReadsWaitPastItsBarrierIsBoundedAndReported) or one that fails
//     (TestReadErrCountsATimedOutWaitWhoseStreamCheckFails);
//   - the key list after the barrier fails
//     (TestReadErrCountsAReadWhoseKeyListFailsAfterTheBarrier);
//   - a leader read after the barrier fails
//     (TestReadErrCountsAReadWhoseLeaderReadFailsAfterTheBarrier);
//   - for a watcher whose holder writes no key of its bucket (WithoutWrites), whose read writes
//     no barrier, the key list or a leader read after its scan fails (verifyStored), counted from
//     that scan's end and reported under the same ErrUnverified.
//
// The count ends:
//
//   - for a run, only when a read completes (completeRead;
//     TestReadErrReportsAReadFailureThatOutlastsTheStaleBound);
//   - for a wait that no failed read precedes, when its read completes
//     (TestReadErrEndsAWaitWhoseReadCompletes), and with its generation: a new watch, the
//     watcher's own end or Stop (clearSettleLocked; TestAWaitItsGenerationEndedIsNoWaitToReadErr).
//
// Neither starts nor adds to a run, and each leaves a run there is as it was
// (TestAnUncountedReadLeavesARunAsItWas: a row for each of the first two and the last, and one for
// a bucket deleted and one for a bucket deleted and created again, found by the check after a
// timed-out wait):
//
//   - a read whose scan timed out (readAgainLater; TestReadErrCountsNoReadWhoseScanTimedOut);
//   - a read whose stream check at completion failed after its barrier and leader reads
//     succeeded (readAgainLater; TestReadErrCountsNoReadWhoseStreamCheckAtCompletionFails);
//   - a wait whose stream check found its bucket deleted, or deleted and created again, which
//     counts only while it is under way (settleReplaced): the check after a timed-out wait
//     (TestReadErrCountsNoWaitThatFoundItsBucketReplaced, a row each), and the check at the
//     barrier's acknowledgement for a bucket deleted and created again
//     (TestReadErrCountsNoWaitThatFoundItsBucketReplacedAtItsAcknowledgement);
//   - the failure of a read that may no longer complete (completes), such as one the connection
//     dropped under, whose wait counts only while it is under way
//     (TestReadErrCountsNoFailureOfAReadTheConnectionDroppedUnder, and the row "a read the
//     connection dropped under" of TestAnUncountedReadLeavesARunAsItWas).
//
// From the bound on the copy is refused (Servable), because those reads do not complete, and only
// a read that completes repairs it. It names the watcher and its bucket, how long the reads have
// waited and the run's last error, and is nil before the bound and once the run or the wait ends.
// A cache that answers for two watchers (store.Registry) reports either one's under that one's own
// name. A watcher whose reads fail so keeps running, so Err stays nil; the listener's /healthz
// reports this instead.
func (w *Watcher) ReadErr() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	since := w.unverifiedSince
	if w.unverifiedRuns == 0 {
		since = w.settleSince
	}
	if since.IsZero() {
		return nil
	}
	waiting := w.now().Sub(since)
	if waiting < w.bound {
		return nil
	}
	if w.unverifiedRuns == 0 {
		return fmt.Errorf("%s (KV bucket %s): %w for %s, past the %s stale bound: the read is still waiting",
			w.name, w.bucket, ErrUnverified, waiting.Round(time.Second), w.bound)
	}
	return fmt.Errorf("%s (KV bucket %s): %w for %s over %d reads, past the %s stale bound: %w",
		w.name, w.bucket, ErrUnverified, waiting.Round(time.Second), w.unverifiedRuns, w.bound, w.unverifiedErr)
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
// applied sequence and LastSeq.
//
// What it proves: on CaughtUp, the copy is on the same stream incarnation the read answered for
// and either that stream held no messages (Msgs == 0, so no manifest can name a chunk) or the
// current read reached LastSeq: it completed at a Read.LastSeq at or past it (which covers a tail
// message since purged or expired whose revision no scan delivers), or the current watcher, since
// its watch installed, handed Cache.Apply a record at or past it, or delivered a read barrier at
// or past it (passBarrier), which on a bucket that took no write since a read is the stream's last
// message. Only that read's own progress counts, since every install starts applied again at 0. A
// watcher delivers in stream order, so once that read has completed too (Following, which the
// caller checks), every record the bucket stored up through LastSeq is in the copy, or a later
// record of its key.
//
// A record stored after the current read's own stream read, past its Read.LastSeq, can reach the
// copy before the current watcher delivers it: one a write site applied, which the read's marks
// keep (Copy.BeginRead names the gaps they miss), or one the replaced watcher delivered before the
// install, which the read has no evidence of. Neither counts toward applied. The read's barrier,
// and its reads from the stream's leader, close the window the second once left open, in which a
// read completed and swept such a record while the current watcher's delivery of it was still to
// come: a read that writes barriers completes only once its own consumer has delivered a record at
// or past its barrier, which it wrote after such a record, so it has delivered that record first
// (TestWaitCaughtUpAnswersBehindUntilARewatchsReadKeptTheRecordTheReplacedWatcherDelivered), and a
// read that writes none reads every key the stream holds from the leader before it completes
// (verifyStored). Until the read completes the copy does not follow its bucket, and a barrier
// whose LastSeq reaches such a record waits for the current watcher's own delivery of it.
//
// What it does not prove: it does not prove the copy still follows its bucket (the caller checks
// Following before and after), nor that no record landed after the stream read, nor that the copy
// has no lag once WaitCaughtUp returns. It reports behind (CaughtUp false, nil error) when the
// stream read names a stream other than the one the watcher reads (as confirmStream compares),
// when a new epoch installs during the wait, or when bound passes before applied reaches LastSeq;
// a read installed in the same epoch during the wait starts applied again, and the wait goes on
// for that read's progress. It returns the stream read's error when that read fails, and
// ctx.Err() when ctx ends the wait.
func (w *Watcher) WaitCaughtUp(ctx context.Context, bound time.Duration) (Progress, error) {
	state, err := w.KV().ReadStreamState(ctx)
	if err != nil {
		return Progress{}, err
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	expired := bound <= 0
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
		case <-timer.C:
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
// zero while the copy follows its bucket. It is measured on the watcher's clock (WithNow). A cache
// that judges its rows by their age reads them at that moment while the copy is served unfollowed,
// since it cannot see the records that renewed them then, and at its own now otherwise.
func (w *Watcher) StaleEpisode() (since time.Time, servable bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	servable = w.servable() == nil
	if w.following {
		return time.Time{}, servable
	}
	return w.staleSince, servable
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
