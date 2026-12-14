package kvwatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
)

// The resume point, its proof, the sequence the stream is known to hold, and the one rollback
// transition.
//
// A Rewatch resumes after the revision the copy is complete through (Watcher.through) when the
// bucket's stream shows that nothing the copy needs is gone (continuityLocked). The proof that the
// copy is complete through that revision (Watcher.resumable) is set only by a certified whole read
// (Read.Certified) that completed in the proof generation it began in, and every observer that
// finds the proof no longer holds invalidates it (invalidateLocked): each moves the proof
// generation, so a read, probe, check or role comparison that began before that moment proves
// nothing afterwards.
//
// What the stream is known to have held is kept apart from that proof: the revision the copy is
// complete through in the current revision space, and the last installed read's LastSeq, stay the
// reference a stream read is compared with (pointLocked) whether or not the proof holds. An
// expiry, a failed continuity check, a failed setup or any other invalidation that is no rollback
// leaves them, so a stream found lower afterwards is still a rollback, and an outage too long to
// resume reads in full in the same revision space. A stream found back at a lower sequence under
// the same identity takes one transition, wherever it is found (rollBackLocked): the proof is
// invalidated, the next install begins a new revision space (resetPending), and one whole read is
// due. Until that install, further observations join the pending reset and take nothing; the
// install retires the old space's reference, so the repair's own lower LastSeq is its reference.

// maxSetupReads is how many reads of the stream one watch makes before it creates its watcher:
// one, a second after its first found the stream back at a lower sequence and took the rollback
// transition, which invalidates the proof that read began in, and a third after an observer
// elsewhere invalidated the proof while the second was in flight. A rollback found by the last
// takes the transition too, and its watch goes on to the whole read that repairs the copy.
const maxSetupReads = 3

// The conditions of a Rewatch's continuity check (continuityLocked), each named in the INFO line a
// watch that reads its bucket in full for it writes.
const (
	noProofCause     = "no whole read of the bucket completed since its resume proof was last cleared"
	otherStreamCause = "the bucket's stream is not the one the copy followed"
	// removedCause's wording, with the start of the INFO line decideSetup logs for it ("<name>
	// rewatch reads its bucket whole:"), is the refill rig's key (internal/testnats/cmd/refillrig,
	// judge_resume.go).
	removedCause = "messages past the resume point were removed"
	emptiedCause = "the stream holds no message"
	outageCause  = "the outage leaves no room for a resumed read inside the resume age"
)

// instant is one moment on both of the watcher's clocks: wall on its clock (WithNow), without the
// monotonic reading time.Now carries, and mono on its monotonic clock (WithMonotonic). An outage is
// the larger of the two differences (elapsed): Go's monotonic clock does not count a time the
// machine is suspended, and the wall clock can step back, so either alone can read an outage as
// shorter than it was.
type instant struct {
	wall time.Time
	mono time.Duration
}

// processStart is the origin of sinceProcessStart.
var processStart = time.Now()

// sinceProcessStart is how long the process has run on Go's monotonic clock, the default
// monotonic clock of a watcher (WithMonotonic).
func sinceProcessStart() time.Duration { return time.Since(processStart) }

// instantOf is the moment at, read on w's wall clock, with the monotonic clock read now.
func (w *Watcher) instantOf(at time.Time) instant {
	return instant{wall: at.Round(0), mono: w.monotonic()}
}

// elapsed is how long passed from i to to: the larger of the wall-clock and the monotonic
// difference.
func (i instant) elapsed(to instant) time.Duration {
	return max(to.wall.Sub(i.wall), to.mono-i.mono)
}

// notBefore reports whether i comes no earlier than other on either clock.
func (i instant) notBefore(other instant) bool {
	return !i.wall.Before(other.wall) && i.mono >= other.mono
}

// proofCandidate is one answered stream read whose LastSeq the copy had not applied when its answer
// came: a probe's (showLocked), or an uncertified read's own (proveLocked). A watcher keeps them in
// send order (Watcher.candidates): one, so a later probe waits until the first is applied or
// cleared, unless WithMissedChangeRead gives it a bound, which keeps up to the bound's worth of
// them, the oldest of them timing the missed change. Once the copy is complete through lastSeq,
// the candidate is applied (advanceThroughLocked): a probe's send then shows the copy complete
// (shows) while the lineage it was kept in (lineage) still holds, and an uncertified read's shows
// nothing, since delivery after a read certifies no read (certify.go). A probe kept while no
// lineage held shows nothing either, and still times the missed change.
type proofCandidate struct {
	lastSeq uint64
	sent    instant
	shows   bool
	lineage uint64
}

// ReadPoint is one reading, taken together under the watcher's lock, of what a stream read sent
// now would be compared with: the current read's generation, the proof generation, the revision
// space (Epoch), the stream's identity, whether the copy follows its bucket, the revision it is
// complete through and when it was last shown complete there, and the current view's lineage
// (certify.go): its token, and whether a certified whole read established it and no whole read has
// installed since, so ShownAt is the current view's freshness rather than continuity history. A
// caller takes a point before its request and hands it back with what it found (ObserveRollback,
// ReadAgain, PublishWhileCurrent): a point that a new read, an invalidation, a new revision space,
// a change of following or a disconnect has since overtaken is stale, and changes nothing, and
// PublishWhileCurrent also refuses one whose lineage has changed.
type ReadPoint struct {
	Generation      uint64
	ProofGeneration uint64
	Epoch           uint64
	Created         time.Time
	RaftGroup       string
	Following       bool
	Through         uint64
	ShownAt         time.Time
	Lineage         uint64
	LineageValid    bool
	// disconnects is the watcher's disconnect count at the point. reference is the sequence a
	// stream read sent at the point proves a rollback against when it finds a lower LastSeq under
	// the same identity: the higher of the last installed read's LastSeq and the revision the copy is
	// complete through, each as far as it belongs to the current revision space, whether or not the
	// resume proof holds; the stream held at least each of them when it was taken. referenced is
	// false while a rollback's reset is pending, which a further observation joins rather than
	// repeats: the install that consumes it begins a new space, whose own reads are the reference.
	disconnects uint64
	reference   uint64
	referenced  bool
}

// ReadPoint is the watcher's point now (ReadPoint).
func (w *Watcher) ReadPoint() ReadPoint {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.pointLocked()
}

// pointLocked is the watcher's point, under mu.
func (w *Watcher) pointLocked() ReadPoint {
	point := ReadPoint{
		Generation:      w.generation,
		ProofGeneration: w.proofGeneration,
		Epoch:           w.epoch,
		Created:         w.stream,
		RaftGroup:       w.raftGroup,
		Following:       w.following,
		Through:         w.through,
		ShownAt:         w.shownAt.wall,
		Lineage:         w.lineage,
		LineageValid:    w.lineageValid,
		disconnects:     w.disconnects,
	}
	if w.resetPending {
		return point
	}
	if w.read.Epoch == w.epoch {
		point.reference, point.referenced = w.read.LastSeq, true
	}
	if w.throughEpoch == w.epoch {
		point.reference, point.referenced = max(point.reference, w.through), true
	}
	return point
}

// pointHoldsLocked reports, under mu, whether point is still the watcher's: the same read, proof
// generation, revision space and disconnect count, and the watcher not stopped.
func (w *Watcher) pointHoldsLocked(point ReadPoint) bool {
	return !w.stopped && point.Generation == w.generation && point.ProofGeneration == w.proofGeneration &&
		point.Epoch == w.epoch && point.disconnects == w.disconnects &&
		w.sameStreamLocked(bus.StreamState{Created: point.Created, RaftGroup: point.RaftGroup})
}

// sameStreamLocked reports, under mu, whether state names the stream the watcher reads: the same
// creation time and the same Raft group, a group that appeared or went away included.
func (w *Watcher) sameStreamLocked(state bus.StreamState) bool {
	return state.SameIdentity(bus.StreamState{Created: w.stream, RaftGroup: w.raftGroup})
}

// wentBackLocked reports, under mu, whether state, what a stream read sent at point found, proves
// the stream went back under the same identity: point still holds, it had a reference, and the
// stream's last sequence is below it. The reference is taken at the send, so a record the copy
// applied after the send, past what the answer names, is no rollback.
func (w *Watcher) wentBackLocked(point ReadPoint, state bus.StreamState) bool {
	return w.pointHoldsLocked(point) && point.referenced && w.sameStreamLocked(state) && state.LastSeq < point.reference
}

// invalidateLocked clears the resume proof and moves the proof generation, under mu, before any
// replacement read is armed: no read, probe or comparison that began before it proves anything
// after it (completes, pointHoldsLocked).
func (w *Watcher) invalidateLocked() {
	w.resumable = false
	w.proofGeneration++
	w.clearCandidatesLocked()
}

// rollBackLocked is the rollback transition, under mu: a stream read found the stream back at a
// lower sequence under the same identity (wentBackLocked). It invalidates the proof, records that
// the next install begins a new revision space (resetPending), and stops the copy following. With
// schedule it also arms the one whole read that repairs the copy, unless a re-read is already due,
// which that read joins; a watch's own setup, which goes on to create a whole read through its own
// connection, schedules none, and a watch that then installs nothing hands the repair off as it
// returns (watchDone).
func (w *Watcher) rollBackLocked(schedule bool) {
	w.invalidateLocked()
	w.resetPending = true
	w.stopFollowing()
	if schedule && w.rereadTimer == nil {
		w.armReread(w.generation, 0, wentBackCause)
	}
}

// logWentBack logs a stream found back at a lower sequence than reference, under the identity the
// watcher reads: not a recreated bucket, so the line names its cause rather than a recreate.
func (w *Watcher) logWentBack(state bus.StreamState, reference uint64) {
	w.logger().Info(w.name+" found its bucket's stream back at a lower sequence under the same identity; its cache stops following and is read whole in a new revision space",
		slog.String("bucket", w.bucket),
		slog.String("cause", wentBackCause),
		slog.Uint64("last_seq", state.LastSeq),
		slog.Uint64("reference", reference),
		slog.Time("created", state.Created),
		slog.String("raft_group", state.RaftGroup),
	)
}

// ObserveRollback hands the watcher state, what a stream read sent at point found, when it shows
// the stream back at a lower sequence than point's reference under the same identity. While point
// still holds, it takes the rollback transition: the proof is invalidated, the next install begins
// a new revision space, and one whole read is armed, in the new proof generation. It reports
// whether it took it: a stale point, another identity, or a sequence at or past the reference
// changes nothing, and a point a rollback was taken on once is stale afterwards.
func (w *Watcher) ObserveRollback(point ReadPoint, state bus.StreamState) bool {
	w.mu.Lock()
	wentBack := w.wentBackLocked(point, state)
	if wentBack {
		w.rollBackLocked(true)
	}
	w.mu.Unlock()
	if wentBack {
		w.logWentBack(state, point.reference)
	}
	return wentBack
}

// ReadAgain has the watcher read its bucket whole again in the revision space of point, with cause
// in the line a failed re-read logs, and reports whether point still held: the same read, proof
// generation, revision space, disconnect count and following. A re-read already due or a read
// under way is the one it asked for. A stale point arms nothing, so a caller that compared a
// generation since replaced reads nothing into the new one.
func (w *Watcher) ReadAgain(point ReadPoint, cause string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.pointHoldsLocked(point) || point.Following != w.following {
		return false
	}
	if w.rereadTimer == nil && !w.reading {
		w.armReread(w.generation, 0, cause)
	}
	return true
}

// PublishWhileCurrent runs publish, and reports that it ran, only while point still holds as
// ReadAgain reads it: the same read, proof generation, revision space, identity, disconnect count
// and following, and also the same lineage of the current view (certify.go), so a freshness taken
// from the point's ShownAt is never recorded once the view it dated has been replaced. It runs
// publish under the watcher's read lock, so no install, invalidation, disconnect or change of
// following lands between that reading and what publish records: a caller that compared the copy
// at point records the freshness that comparison proved there, or nothing. The caller holds its
// cache's own mutex first, the order Cache names, and publish writes only what that mutex guards:
// it must not call the watcher.
func (w *Watcher) PublishWhileCurrent(point ReadPoint, publish func()) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.pointHoldsLocked(point) || point.Following != w.following || point.Lineage != w.lineage || point.LineageValid != w.lineageValid {
		return false
	}
	publish()
	return true
}

// PublishCompletion runs publish, and reports that it ran, only while read - the read whose
// completion the cache's CompleteRead is making - still holds the right to complete: it is the
// current generation's read (Read.StreamRead), and no stop, terminal error, disconnect,
// invalidation or pending reset of the revision space came since it began (completes). A cache
// records what a read's completion proves - a count of whole reads, a freshness - through it from
// inside CompleteRead, its own mutex held first, the order Cache names, so the check of the read's
// right and the record are one step under the watcher's read lock: an invalidation that lands while
// CompleteRead waits for the cache's mutex is never passed by a record that checked first. What
// the read swept stands either way (completeRead says why). publish writes only what the cache's
// mutex guards: it must not call the watcher.
func (w *Watcher) PublishCompletion(read Read, publish func()) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.read.StreamRead != read.StreamRead || !w.completes(w.generation) {
		return false
	}
	publish()
	return true
}

// setup is one read of the stream a watch makes before it creates its watcher, and what the watch
// decided on it (beginSetupRead, decideSetup).
type setup struct {
	state      bus.StreamState
	budget     context.Context
	rolledBack bool
	deadline   *setupBound
	// point is the watcher's point when the read was sent (pointLocked), sent when it was sent, on
	// now, and sentAt the same moment on both clocks; streamRead is its count (Read.StreamRead).
	point      ReadPoint
	sent       time.Time
	sentAt     instant
	streamRead uint64
	// proofGeneration is the proof generation the read begins in (Read.ProofGeneration).
	proofGeneration uint64
	// resume says the continuity check passed: the watch resumes after from, the revision the
	// copy is complete through, and its deadline counts from shownAt, the proof time it resumes on.
	resume  bool
	from    uint64
	shownAt instant
}

// beginSetupRead counts a watch's read of the stream before it is sent (streamReads), so a take
// stamped with that count or a later one came after it, and takes the point the read's answer is
// compared with (pointLocked).
func (w *Watcher) beginSetupRead() setup {
	w.mu.Lock()
	w.streamReads++
	s := setup{streamRead: w.streamReads, point: w.pointLocked()}
	w.mu.Unlock()
	s.sent = w.now()
	s.sentAt = w.instantOf(s.sent)
	return s
}

// decideSetup decides, under mu, what a watch reads on s, the attempt-th read of its stream (watch),
// and reports whether the watch reads the stream again first. A read that finds the stream back at
// a lower sequence takes the rollback transition there (rollBackLocked, arming no read of its own),
// and the watch reads the stream again, on the connection it was handed, so the whole read it goes
// on to create begins after the invalidation; so does a watch whose point an observer elsewhere
// invalidated while its read was in flight, within maxSetupReads. The last read takes the
// transition too, and its watch's whole read begins in the new proof generation. A move (a
// Rewatch) then runs the continuity check (continuityLocked) as the answer is decided on, so a
// resume whose window passed while the answer was in flight creates no resumed consumer: it
// resumes when the check passes, and otherwise reads in full, logging the condition that failed at
// INFO, and a failure while the proof was set invalidates it, the watch's own whole read beginning
// in the new generation. The first watch and the watcher's own re-reads (reread) always read in
// full. A failed create of the watch it decides on changes none of this: it is no evidence of a
// rollback.
func (w *Watcher) decideSetup(s *setup, attempt int, move bool) (again bool) {
	w.mu.Lock()
	point, state := s.point, s.state
	wentBack := w.wentBackLocked(point, state)
	if wentBack {
		w.rollBackLocked(false)
	}
	if attempt < maxSetupReads && (wentBack || point.ProofGeneration != w.proofGeneration) {
		w.mu.Unlock()
		if wentBack {
			w.logWentBack(state, point.reference)
		}
		return true
	}
	s.proofGeneration = point.ProofGeneration
	if wentBack {
		s.proofGeneration = w.proofGeneration
	}
	refused := ""
	if move && w.resumeAge > 0 && point.ProofGeneration == w.proofGeneration {
		refused = w.continuityLocked(state, point.Through, s.shownAt, s.sentAt, w.instantOf(w.now()))
		switch {
		case refused == "":
			s.resume, s.from = true, w.through
		case w.resumable:
			w.invalidateLocked()
			s.proofGeneration = w.proofGeneration
		}
	}
	through := w.through
	w.mu.Unlock()
	if wentBack {
		w.logWentBack(state, point.reference)
	}
	if refused != "" {
		w.logger().Info(w.name+" rewatch reads its bucket whole: its continuity check failed",
			slog.String("bucket", w.bucket),
			slog.String("cause", refused),
			slog.Uint64("through", through),
			slog.Uint64("first_seq", state.FirstSeq),
			slog.Uint64("last_seq", state.LastSeq),
		)
	}
	return false
}

// continuityLocked is a Rewatch's continuity check, under mu, of state, what a stream read sent at
// sent found and decided is when its answer is decided on, with sentThrough the revision the copy
// was complete through when that read was sent (its ReadPoint.Through): it names the condition
// that failed, or is empty when the watch may resume after the revision the copy is complete
// through. It passes only when the resume proof is set, which a certified whole read of the
// current revision space completed in its proof generation sets (Read.Certified); the stream is
// the one the copy followed (Created and RaftGroup); its last sequence is not below sentThrough (a
// lower one took the rollback transition already, decideSetup, unless the point the read was sent
// at no longer holds); its
// first sequence is not past the revision after the one the copy is complete through, so no message
// the copy needs was removed; the stream holds a message where the bucket has no MaxAge and the
// copy is past revision 0, since a purge of a whole quiet stream leaves the first sequence just past
// the last; and the outage since the copy was last shown complete, to the send or to the decision,
// whichever measures longer, plus one scan's idle timeout, is shorter than the resume age, so the
// resumed consumer is created, and its read can end, before any collector purges a marker it needs.
// The last sequence is compared with sentThrough and not with the revision the copy is complete
// through now: a copy that still follows its bucket can apply a record stored after the server
// computed the answer's last sequence before the answer is decided on, and that record is no
// rollback (wentBackLocked compares the same way). decideSetup runs no check for a watcher with no
// resume age: it names nothing, and reads in full after every outage.
func (w *Watcher) continuityLocked(state bus.StreamState, sentThrough uint64, from, sent, decided instant) string {
	switch {
	case !w.resumable || w.throughEpoch != w.epoch:
		return noProofCause
	case !w.sameStreamLocked(state):
		return otherStreamCause
	case state.LastSeq < sentThrough:
		return wentBackCause
	case state.FirstSeq > w.through+1:
		return removedCause
	case state.MaxAge == 0 && w.through > 0 && state.Msgs == 0:
		return emptiedCause
	case w.resumeAge != NoMarkerPurge &&
		max(from.elapsed(sent), from.elapsed(decided)) >= w.resumeAge-w.scanIdle:
		return outageCause
	}
	return ""
}

// proveLocked records, under mu, what generation's read showed by its completion: through is the
// revision the read leaves the copy complete through, and certified whether the read proved its
// copy complete through its stream read's LastSeq (Read.Certified, completeRead). A whole read
// sets the revision the copy is complete through to through, a lower one than before after a
// rollback included; a resumed read raises it to at least through. A certified whole read also
// shows the copy complete at its stream read's send, sets the resume proof (it completed in its
// proof generation: completes) and establishes a new lineage of the current view certified through
// the covered setup sequence (certify.go), and a certified resumed read, which completes only under
// the lineage it resumed in, raises proof time and covered range without claiming its higher prefix,
// and keeps the proof it resumed on. An uncertified read moves neither the proof time, the proof nor
// the lineage, which an uncertified whole read's install has already ended, and the records between
// through and its LastSeq stay its stream read's open answer (keepLocked): that answer times the
// missed change (armMissedLocked), the next Rewatch resumes after through, and ordered delivery
// applies it without showing the copy complete.
func (w *Watcher) proveLocked(generation uint64, read Read, through uint64, certified bool) {
	switch {
	case read.Resumed:
		w.through = max(w.through, through)
		if certified {
			w.showAtLocked(w.readSent)
			w.certifiedThrough = max(w.certifiedThrough, min(read.LastSeq, w.snapshotCertificate.LastSeq))
		}
	case certified:
		w.through, w.throughEpoch = through, read.Epoch
		w.shownAt = w.readSent
		w.resumable = true
		w.establishLineageLocked(min(read.LastSeq, w.snapshotCertificate.LastSeq))
	default:
		w.through, w.throughEpoch = through, read.Epoch
	}
	if !certified && w.through < read.LastSeq {
		w.keepLocked(generation, proofCandidate{lastSeq: read.LastSeq, sent: w.readSent, lineage: w.lineage})
	}
}

// readLife is the life of the connection a read is created on: the connection, and nats.go's count
// of its reconnects (nats.Conn.Stats) as the read's watch read it, before its stream read and the
// create of the read's consumer (watch). What the watcher has in hand came on that life only while
// a read of the count made after it finds the count unchanged (endsNow). nats.go raises the count
// under its connection lock as a redial connects, before it sends the connection's subscriptions
// again (doReconnect, nats.go v1.55.0:3578, then resendSubscriptions, 3600), and no server hands a
// subscription a message before its SUB has come, so a record of the reconnected connection
// reaches the watcher only once the count has moved, and Stats, which takes that lock, reads the
// moved count. So the count fences what the watcher received rather than sampling the
// connection's state: it never goes back, and every redial that connected moved it, whether or not
// nats.go has reported the disconnect yet. The report does not fence it: nats.go queues
// DisconnectedErrCB on its callback goroutine, behind any callback queued before it, and redials
// without waiting for it (3384), so the read's consumer can hand the watcher records of the
// reconnected connection before Disconnected runs, and a watcher no disconnect hook reaches hears
// of the outage no other way. The first thing in hand that finds the life ended ends the read as a
// reported disconnect does (lifeEnded). A redial that connected and then failed its handshake
// moves the count too, which only ends the life sooner. A handle with no connection
// (bus.KeyValue.Conn, nil for a test's handle with no jetstream context) has no count to read, and
// only Disconnected ends its reads. ended is set once a check found the life ended.
type readLife struct {
	conn       *nats.Conn
	reconnects uint64
	ended      bool
}

// lifeOf is the life of kv's connection as of now (readLife). It waits for nats.go's connection
// lock, so its caller holds no lock of the watcher's.
func lifeOf(kv bus.KeyValue) readLife {
	conn := kv.Conn()
	if conn == nil {
		return readLife{}
	}
	return readLife{conn: conn, reconnects: conn.Stats().Reconnects}
}

// endsNow reports whether this check is the first to find that l's connection has reconnected since
// l was read (readLife): what the watcher took in hand before the call came after the reconnect, and
// l's life ended there. A life that ended stays ended, so every later check reports false and reads
// nothing. It waits for nats.go's connection lock, so its caller holds no lock of the watcher's,
// and it allocates nothing.
func (l *readLife) endsNow() bool {
	if l.conn == nil || l.ended || l.conn.Stats().Reconnects == l.reconnects {
		return false
	}
	l.ended = true
	return true
}

// advanceThroughLocked moves the revision the copy is complete through to revision, a record of
// read that generation's watcher applied, under mu, and reports whether it moved: only for the
// current read of the current revision space and proof generation, while the copy follows its
// bucket or the read is a resumed one, whose watcher delivers in stream order, and only while no
// disconnect came since the read's watch began: one Disconnected reported, or a reconnect the
// read's consume found under it first (readLife, lifeEnded), which counts as one. After a break the
// same consumer can hand on a record past a gap: a purge while the connection was down removes
// records it never handed on, and it goes on from the next the stream holds, so a record past the
// gap would carry the revision over what the copy never applied, and a Rewatch's continuity check
// would find nothing missing (continuityLocked). The cache still takes such a record; only the
// revision stays where the break left it, and the Rewatch resumes from there or reads in full. A
// whole read's scan delivers each key's last record in no such order, and moves nothing. Each kept
// probe whose last sequence the record reaches shows the copy complete at that probe's send, and
// extends the certified range to its last sequence, oldest first, while the lineage it was kept in
// holds and the marker window it renews from is still open now (windowPassedLocked): a probe sent
// inside the window and applied past it renews nothing, and starts the one whole read that
// replaces the view (expireAnchorLocked). The missed change's wait moves to the oldest probe left
// (armMissedLocked).
func (w *Watcher) advanceThroughLocked(generation uint64, read Read, revision uint64) bool {
	if generation != w.generation || read.Epoch != w.epoch || read.ProofGeneration != w.proofGeneration ||
		!(w.following || read.Resumed) || w.disconnects != w.readDisconnects || revision <= w.through {
		return false
	}
	w.through, w.throughEpoch = revision, w.epoch
	applied, expired := 0, false
	for applied < len(w.candidates) && w.through >= w.candidates[applied].lastSeq {
		kept := w.candidates[applied]
		applied++
		if !kept.shows || !w.renewsLocked(kept.lineage) {
			continue
		}
		if w.windowPassedLocked() {
			expired = true
			break
		}
		w.showAtLocked(kept.sent)
		w.certifiedThrough = max(w.certifiedThrough, kept.lastSeq)
	}
	if expired {
		w.expireAnchorLocked(generation)
		return true
	}
	if applied > 0 {
		w.candidates = slices.Delete(w.candidates, 0, applied)
		w.armMissedLocked(generation)
	}
	return true
}

// showLocked records, under mu, what a probe of generation sent at sent found while the copy
// follows its bucket: lastSeq, the stream's last sequence, in an authoritative answer inside the
// marker window (probeAnsweredLocked). A copy complete through it was complete at the send: with
// the resume proof under a valid lineage, the probe shows it so and extends the certified range to
// it. One behind keeps the answer (keepLocked) until it applies that sequence
// (advanceThroughLocked), with the right to show the copy complete then only while the lineage it
// was kept in holds. An answer kept with no such right still times the missed change
// (WithMissedChangeRead), whose read no missing certificate holds back; a copy with neither a proof
// nor a missed-change bound keeps nothing. It reports whether it kept the answer.
func (w *Watcher) showLocked(generation, lastSeq uint64, sent instant) (kept bool) {
	shows := w.resumable && w.lineageValid
	if w.through >= lastSeq {
		if shows {
			w.showAtLocked(sent)
			w.certifiedThrough = max(w.certifiedThrough, lastSeq)
		}
		return false
	}
	if !w.resumable && w.missedChange <= 0 {
		return false
	}
	w.keepLocked(generation, proofCandidate{lastSeq: lastSeq, sent: sent, shows: shows, lineage: w.lineage})
	return true
}

// keepLocked keeps kept, an answered stream read of generation whose LastSeq the copy has not
// applied, in send order among the answers it keeps, under mu. Send order is the monotonic clock's,
// which a step of the wall clock does not change, so an answer sent after the answers kept never
// takes the oldest place however the wall clock moved between them. A watcher keeps as many as
// candidateCap allows and drops an answer past them: the oldest kept answer is the one applied
// first and times the missed change (armMissedLocked), so a newer answer changes neither. An
// answer that takes the oldest place, one sent before the answers kept but answered after them,
// arms the missed change's wait again from its earlier send.
func (w *Watcher) keepLocked(generation uint64, kept proofCandidate) {
	limit := w.candidateCap()
	if len(w.candidates) >= limit {
		return
	}
	if w.candidates == nil {
		if limit == 1 {
			w.candidates = w.candidate[:0]
		} else {
			w.candidates = make([]proofCandidate, 0, limit)
		}
	}
	at := len(w.candidates)
	for at > 0 && kept.sent.mono < w.candidates[at-1].sent.mono {
		at--
	}
	w.candidates = slices.Insert(w.candidates, at, kept)
	if at == 0 {
		w.armMissedLocked(generation)
	}
}

// candidateCap is how many answered probes the copy has not applied the watcher keeps: one, or,
// with a missed-change bound (WithMissedChangeRead), every probe sent within the bound at the
// probe's spacing, and one more. A probe older than the bound has started the whole read that
// clears them all, so the count is bounded by the bound and the spacing, never by the keys.
func (w *Watcher) candidateCap() int {
	if w.missedChange <= 0 {
		return 1
	}
	return int(w.missedChange/w.confirmInterval()) + 1
}

// clearCandidatesLocked drops every answered probe the watcher keeps and the missed change's wait
// they timed, under mu: an invalidation, an install, a disconnect, the watcher's own end and Stop
// end the generation whose sequences they named.
func (w *Watcher) clearCandidatesLocked() {
	w.candidates = w.candidates[:0]
	w.clearMissedArm()
}

// armMissedLocked arms generation's missed change, under mu, in place of any armed before: at the
// oldest kept answer's send plus the missed-change bound, the moment the copy has stayed behind
// that probe's last sequence for the whole bound (missedChangePassed). With no bound, or no answer
// kept, it arms nothing.
func (w *Watcher) armMissedLocked(generation uint64) {
	w.clearMissedArm()
	if w.missedChange <= 0 || len(w.candidates) == 0 {
		return
	}
	remaining := max(w.missedChange-w.candidates[0].sent.elapsed(w.instantOf(w.now())), 0)
	w.missedTimer = w.after(remaining, func() { w.missedChangePassed(generation) })
}

// clearMissedArm drops the armed missed change, under mu.
func (w *Watcher) clearMissedArm() {
	if w.missedTimer == nil {
		return
	}
	w.missedTimer.Stop()
	w.missedTimer = nil
}

// missedChangePassed is generation's missed change: the copy, which still follows its bucket, has
// not applied the last sequence of the oldest probe it keeps for the missed-change bound since
// that probe's send, measured on either clock. Records it was to be delivered went missing (an
// ordered consumer the server lost, say), so the watcher reads its bucket whole, unless a re-read
// is due or a read is under way already, which is the read it needs; the copy follows until that
// read installs, as one a caller asks for (ReadAgain). A wait that ran before the bound passed on
// both clocks waits again for what remains, and one of a generation since replaced, or of a copy
// no longer following, reads nothing.
func (w *Watcher) missedChangePassed(generation uint64) {
	w.mu.Lock()
	if generation != w.generation || w.stopped || w.missedTimer == nil || !w.following || len(w.candidates) == 0 {
		w.mu.Unlock()
		return
	}
	oldest := w.candidates[0]
	if oldest.sent.elapsed(w.instantOf(w.now())) < w.missedChange {
		w.armMissedLocked(generation)
		w.mu.Unlock()
		return
	}
	w.clearCandidatesLocked()
	if w.rereadTimer == nil && !w.reading {
		w.armReread(generation, 0, missedChangeCause)
	}
	through := w.through
	w.mu.Unlock()
	w.logger().Info(w.name+" copy stayed behind its bucket's stream past its missed-change bound; it reads its bucket whole",
		slog.String("bucket", w.bucket),
		slog.String("cause", missedChangeCause),
		slog.Uint64("through", through),
		slog.Uint64("last_seq", oldest.lastSeq),
		slog.Duration("bound", w.missedChange),
	)
}

// showAtLocked moves the proof time to at, under mu, never back on either clock.
func (w *Watcher) showAtLocked(at instant) {
	if at.notBefore(w.shownAt) {
		w.shownAt = at
	}
}

// armDeadlineLocked arms generation's resume deadline, under mu: from, the proof time the resumed
// read began with, plus the resume age, the end of the window in which no collector can have
// purged a marker the replay still needs (deadlinePassed). NoMarkerPurge arms none.
func (w *Watcher) armDeadlineLocked(generation uint64, from instant) {
	w.clearDeadlineArm()
	w.resumeFrom = from
	if w.resumeAge == NoMarkerPurge {
		return
	}
	remaining := max(w.resumeAge-from.elapsed(w.instantOf(w.now())), 0)
	w.deadlineTimer = w.after(remaining, func() { w.deadlinePassed(generation) })
}

// clearDeadlineArm drops the armed resume deadline, under mu.
func (w *Watcher) clearDeadlineArm() {
	if w.deadlineTimer == nil {
		return
	}
	w.deadlineTimer.Stop()
	w.deadlineTimer = nil
}

// Private setup outcomes: an expired attempt restarts as a fresh whole read; an overtaken one
// changes nothing in the replacement.
var (
	errResumeSetupExpired = errors.New("the resume setup exhausted its retention window")
	errResumeSetupMoot    = errors.New("the resume setup was overtaken")
)

// createWatch creates the watcher s decided on, in ctx, the context the watcher's subscription
// lives in (watch). A whole read's create is bounded as watch says. A resumed one is bounded as
// well by the setup's fixed deadline (s.deadline, armed by watch), the proof time it resumes on
// plus the resume age: while the create runs, the deadline's wait cancels its context too (guard),
// and a create that returns after the deadline passed is discarded, since its consumer would
// replay from a revision past which a collector may have purged a marker. That check (unguard)
// leaves the deadline armed for the certification that follows. A resumed create that failed for
// another reason falls back, once, to the create of a whole read while run lasts, with no
// deadline. One past its deadline invalidates the proof first (setupExpiredLocked), so the whole
// read the watch makes next begins in the new proof generation and the next Rewatch reads in full
// too. A failed create is no evidence of a rollback, and leaves what the stream is known to hold.
// Each create is made under a trace of its own (tracedWatch), and the trace of the create whose
// watcher it returns comes with it.
func (w *Watcher) createWatch(ctx, run context.Context, kv bus.KeyValue, s *setup) (jetstream.KeyWatcher, *bus.SnapshotTrace, error) {
	if !s.resume {
		return tracedWatch(w.snapshotContext(ctx, s), s.budget, kv, w.keys)
	}
	resumed := ctx
	cancelResumed := context.CancelFunc(func() {})
	if s.deadline != nil {
		resumed, cancelResumed = context.WithCancel(ctx)
		s.deadline.guard(cancelResumed)
	}
	watcher, trace, err := tracedWatch(w.snapshotContext(resumed, s), s.budget, kv, w.keys, jetstream.ResumeFromRevision(s.from+1))
	expired := s.deadline != nil && s.deadline.unguard(w, s.shownAt)
	if err == nil && !expired {
		return watcher, trace, nil
	}
	if err == nil {
		(&subscription{watcher: watcher, cancel: cancelResumed}).retireWithin(run, w.after)
		err = resumed.Err()
	}
	cancelResumed()
	if run.Err() != nil {
		return nil, nil, err
	}
	s.resume = false
	if expired {
		w.mu.Lock()
		current := w.setupExpiredLocked(s.point)
		w.mu.Unlock()
		if !current {
			return nil, nil, errResumeSetupMoot
		}
		w.logSetupLate()
		return nil, nil, errResumeSetupExpired
	}
	if s.deadline != nil {
		s.deadline.end(w, s.shownAt)
	}
	w.logger().Info(w.name+" could not create its resumed watch; it reads its bucket in full instead",
		slog.String("bucket", w.bucket), slog.Uint64("from_revision", s.from+1), slog.String("error", err.Error()))
	return tracedWatch(w.snapshotContext(ctx, s), s.budget, kv, w.keys)
}

// setupBound is the fixed deadline of one resumed setup (watch), from its first stream read through
// its create and certification: when it passes before the setup ends (end), it cancels the context
// the setup's stream reads and certification budget run under, and the context of a resumed
// create still running (guard), and records that it expired.
type setupBound struct {
	mu      sync.Mutex
	ended   bool
	expired bool
	cancel  context.CancelFunc
	create  context.CancelFunc
	timer   Timer
}

// boundSetup arms the deadline of a resumed setup whose proof time is from, through the watcher's
// own timers (WithAfterFunc), for what remains of the resume age. NoMarkerPurge arms none.
func (w *Watcher) boundSetup(from instant, cancel context.CancelFunc) *setupBound {
	b := &setupBound{cancel: cancel}
	if w.resumeAge != NoMarkerPurge {
		b.mu.Lock()
		b.armLocked(w, from)
		b.mu.Unlock()
	}
	return b
}

// armLocked arms b's wait for what remains of the resume age past from, under b.mu.
func (b *setupBound) armLocked(w *Watcher, from instant) {
	remaining := max(w.resumeAge-from.elapsed(w.instantOf(w.now())), 0)
	b.timer = w.after(remaining, func() { b.passed(w, from) })
}

// passed is b's wait: once the deadline has passed on either clock it cancels what the setup still
// runs under, and a wait that ran before it waits again for what remains.
func (b *setupBound) passed(w *Watcher, from instant) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended || b.expired {
		return
	}
	if from.elapsed(w.instantOf(w.now())) < w.resumeAge {
		b.armLocked(w, from)
		return
	}
	b.expireLocked()
}

// expireLocked records, under b.mu, that the deadline passed, and cancels what the setup runs
// under, a resumed create still running among it.
func (b *setupBound) expireLocked() {
	b.expired = true
	b.cancel()
	if b.create != nil {
		b.create()
	}
}

// guard has b's deadline cancel a resumed create's context, cancel, while the create runs. A
// deadline already passed cancels it at once.
func (b *setupBound) guard(cancel context.CancelFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.create = cancel
	if b.expired {
		cancel()
	}
}

// unguard ends guard's duty once the create returned, so the watcher it made keeps its context,
// and reports whether the deadline passed (lapsedLocked), leaving b's wait armed for the
// certification that follows.
func (b *setupBound) unguard(w *Watcher, from instant) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	expired := b.lapsedLocked(w, from)
	b.create = nil
	return expired
}

// lapsedLocked reads the fixed boundary directly, under b.mu, so a delayed timer cannot make a late
// metadata answer or consumer create eligible: a deadline the clocks show passed is recorded, and
// what the setup runs under is cancelled, as its wait would.
func (b *setupBound) lapsedLocked(w *Watcher, from instant) bool {
	if !b.ended && w.resumeAge != NoMarkerPurge && from.elapsed(w.instantOf(w.now())) >= w.resumeAge {
		b.expireLocked()
	}
	return b.expired
}

// end disarms b's wait once the setup no longer needs it, and reports whether the deadline passed
// (lapsedLocked).
func (b *setupBound) end(w *Watcher, from instant) (expired bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	expired = b.lapsedLocked(w, from)
	b.ended = true
	if b.timer != nil {
		b.timer.Stop()
	}
	return expired
}

// setupExpiredLocked takes, under mu, the step of a resumed setup whose fixed deadline passed,
// before the whole read that replaces it: while point, the watcher's point when the setup read the
// stream, still holds, it invalidates the proof, as a resumed read past its deadline does
// (expireLocked), and stops the copy following, so that whole read begins in the new proof
// generation and the next Rewatch reads in full too. It reports whether point held: an observer
// that has overtaken it replaces the setup with a read of its own.
func (w *Watcher) setupExpiredLocked(point ReadPoint) bool {
	if !w.pointHoldsLocked(point) {
		return false
	}
	w.invalidateLocked()
	w.stopFollowing()
	return true
}

// deadlinePassed is generation's resume deadline: a resumed read of generation that has not
// completed by now completes nothing, and one whole read replaces it (expireLocked). A wait that
// ran before its deadline on both clocks waits again for what remains.
func (w *Watcher) deadlinePassed(generation uint64) {
	w.mu.Lock()
	if generation != w.generation || w.stopped || w.err != nil || w.deadlineTimer == nil || !w.readOpen || !w.read.Resumed {
		w.mu.Unlock()
		return
	}
	w.deadlineTimer = nil
	if !w.lateLocked(generation) {
		w.armDeadlineLocked(generation, w.resumeFrom)
		w.mu.Unlock()
		return
	}
	w.expireLocked(generation)
	w.mu.Unlock()
	w.logLate()
}

// lateLocked reports, under mu, whether generation's read is a resumed one past its fixed
// deadline, on either clock.
func (w *Watcher) lateLocked(generation uint64) bool {
	return generation == w.generation && w.read.Resumed && w.resumeAge != NoMarkerPurge &&
		w.resumeFrom.elapsed(w.instantOf(w.now())) >= w.resumeAge
}

// expireLocked ends generation's resumed read past its deadline, under mu: the proof is
// invalidated, so the read completes nothing, the copy stops following, and one whole read is
// armed unless a re-read is due already, or a disconnect ended the read, after which the
// reconnect's Rewatch reads in full.
func (w *Watcher) expireLocked(generation uint64) {
	w.clearDeadlineArm()
	w.invalidateLocked()
	w.stopFollowing()
	if w.rereadTimer == nil && w.disconnects == w.readDisconnects {
		w.armReread(generation, 0, deadlineCause)
	}
}

// logLate logs a resumed read that missed its deadline.
func (w *Watcher) logLate() {
	w.logger().Info(w.name+" resumed read did not end before its resume deadline; its cache is read whole",
		slog.String("bucket", w.bucket), slog.String("cause", deadlineCause), slog.Duration("resume_age", w.resumeAge))
}

// logSetupLate logs a resumed setup whose fixed deadline passed before it installed its read.
func (w *Watcher) logSetupLate() {
	w.logger().Info(w.name+" resumed setup did not finish before its resume deadline; it reads its bucket in full instead",
		slog.String("bucket", w.bucket), slog.String("cause", deadlineCause), slog.Duration("resume_age", w.resumeAge))
}

// resultBound is what a copy holds a local result to (Copy.Put, Apply, Evict): the revision space
// a result must name, and the revision the copy is complete through in it.
func (w *Watcher) resultBound() (epoch, through uint64) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.throughEpoch == w.epoch {
		through = w.through
	}
	return w.epoch, through
}

// setupStamp is the stream-read count a copy stamps a local result with (Copy.stamp), and whether
// a watch setup is under way that can still install a read that consumes it.
func (w *Watcher) setupStamp() (streamReads uint64, live bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.streamReads, w.watching > 0
}
