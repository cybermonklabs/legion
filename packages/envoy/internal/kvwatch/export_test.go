package kvwatch

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The causes a line about a rollback, a resume deadline, a recreate and a missed change carries as
// its "cause" attribute, and the conditions of a Rewatch's continuity check, so a test reads which
// one a line names rather than its wording.
const (
	WentBackCause     = wentBackCause
	DeadlineCause     = deadlineCause
	RecreatedCause    = recreatedCause
	MissedChangeCause = missedChangeCause
	NoProofCause      = noProofCause
	OtherStreamCause  = otherStreamCause
	RemovedCause      = removedCause
	EmptiedCause      = emptiedCause
	OutageCause       = outageCause
)

// WatchOn installs a new read on kv as Rewatch does once it has opened its handle: a move, which
// resumes when the continuity check passes. Rewatch opens that handle itself (bus.OpenKeyValue),
// so a test that holds, times out or ends a re-read's scan installs that read through here, on a
// handle that does so.
func WatchOn(w *Watcher, kv bus.KeyValue) error {
	return w.watch(context.Background(), kv, 0, true)
}

// WatchUnder installs a new read on kv under run, as a reconnect hook's Rewatch does once it has
// opened its handle, so a test can end the run at a moment of its choosing through kv.
func WatchUnder(w *Watcher, run context.Context, kv bus.KeyValue) error {
	return w.watch(run, kv, 0, true)
}

// RereadUnder installs a re-read of generation on kv under run: a generation that is not current
// makes the watch's watcher an overtaken one, which it discards.
func RereadUnder(w *Watcher, run context.Context, kv bus.KeyValue, generation uint64) error {
	return w.watch(run, kv, generation, false)
}

// Generation is the watcher's current generation: the one a re-read armed now would read again.
func Generation(w *Watcher) uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.generation
}

// RereadOn installs a re-read of generation on kv as reread does once its wait has passed: it is
// discarded unless generation is still current.
func RereadOn(w *Watcher, kv bus.KeyValue, generation uint64) error {
	return w.watch(context.Background(), kv, generation, false)
}

// TakeWithinAfter is End's wait for a stop's result or a watch's end (takeWithinAfter): ended runs
// once the wait has read ctx as ended, before its last read of c.
func TakeWithinAfter[T any](ctx context.Context, c <-chan T, ended func()) (T, bool) {
	return takeWithinAfter(ctx, c, ended)
}

// SetStreamReads sets how many reads of the stream w's watches have begun (Watcher.StreamReads),
// as a watch counts one before its stream read, so a test stamps a copy's takes as made before or
// after a read's stream read with no watch at all. It changes only that count: a copy stamps a
// take only while a setup is live (BeginSetup).
func SetStreamReads(w *Watcher, n uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.streamReads = n
}

// BeginSetup counts a watch setup in on w (watching), as a watch does before its stream read, and
// returns its end, which counts it out as a watch's return does (watchDone): the last end has w's
// cache forget the fences the setup held back (Cache.CleanupFences). A test brackets with it the
// gap it stands for, between a read's stream read and its BeginRead, in which a copy stamps a local
// result (Copy.stamp) and forgets no fence (Copy.CleanupFences).
func BeginSetup(w *Watcher) (end func()) {
	w.mu.Lock()
	w.watching++
	w.mu.Unlock()
	return func() { w.watchDone(false, 0, 0, nil) }
}

// Reading reports whether w has an installed read under way: its scan has not yet ended in a
// completion or in the read's end.
func Reading(w *Watcher) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.reading
}

// RereadTimer is the re-read wait w has armed (rereadTimer), nil when none is.
func RereadTimer(w *Watcher) Timer {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.rereadTimer
}

// Through is the revision w's copy is complete through, with the revision space it belongs to,
// and whether the resume proof holds.
func Through(w *Watcher) (through, epoch uint64, resumable bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.through, w.throughEpoch, w.resumable
}

// ShownAt is when w's copy was last shown complete through that revision, on its wall clock
// (WithNow), the zero time when it never was.
func ShownAt(w *Watcher) time.Time {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.shownAt.wall
}

// Candidates is how many answered probes w keeps whose last sequence its copy has not applied yet
// (proofCandidate): at most one without WithMissedChangeRead.
func Candidates(w *Watcher) int {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return len(w.candidates)
}

// SetThrough has w's copy complete through revision in its current revision space, and leaves
// the resume proof as it was: a test of a copy's local results holds a copy to the rule of a
// forgotten key with no watch at all.
func SetThrough(w *Watcher, revision uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.through, w.throughEpoch = revision, w.epoch
}

// TakenLen is how many keys c holds gap evidence for (Copy.stamp): local results taken while a
// setup was live that no read has consumed yet.
func TakenLen[V any](c *Copy[V]) int {
	return len(c.taken)
}

// Certification reports the current view's anchor and the selected read's immutable certificate.
func Certification(w *Watcher) (lineage uint64, valid bool, through uint64, certificate bus.Certificate) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.lineage, w.lineageValid, w.certifiedThrough, w.snapshotCertificate
}

// BracketRead exercises the same rollback observer used for B1 within a setup.
func BracketRead(w *Watcher, ctx context.Context, kv bus.KeyValue) (bus.StreamState, error) {
	return w.bracketRead(ctx, kv)
}

// Confirm runs the existing stream observer synchronously, without waiting on a probe timer.
func Confirm(w *Watcher) { w.confirmStream(Generation(w)) }

// SetProbeHandle selects a real metadata fixture without changing the installed snapshot.
func SetProbeHandle(w *Watcher, kv bus.KeyValue) {
	w.mu.Lock()
	w.kv = kv
	w.mu.Unlock()
}
