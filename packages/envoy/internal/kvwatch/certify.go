package kvwatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// The certification of a read, and the lineage of the current view.
//
// A read completes when its watcher's first delivery ends, and the cache sweeps what a whole read
// did not find, whether or not the read is certified: completion keeps the copy usable. A read is
// certified only by its immutable initial create association and the stream reads around that
// create (bus.SnapshotTrace, bus.Bracket). The traced handle reads the stream immediately before
// the create and again after its acknowledgement. The earlier setup read remains separate:
// completion dates its covered range at that earlier send.
//
// The current view's lineage is what a certified whole read established and probes may extend: the
// revision the copy is certified through (certifiedThrough) and the proof time (shownAt), named by a
// token (lineage) that moves at each change. Every whole read's install invalidates it before the
// cache's BeginRead, since the read's records reach the copy from then on and the old view no longer
// describes it whatever the read's certificate turns out to be; only a certified whole read's
// completion establishes a new one. While it is invalid no probe, no kept probe answer and no
// resumed read's certificate moves shownAt or certifiedThrough; the resume proof (resumable) and
// shownAt stay as history for the continuity check alone, which bounds how long a resumed read may
// replay (continuityLocked). While it is valid, a record delivered at or below certifiedThrough to a
// copy that follows, or to a resumed read, is no change of it (applyCurrent): a consumer nats.go
// made again after its last delivered record can replay records the certified view already holds
// the effect of, a put whose delete marker a collector purged among them.

// maxCertifyCreates is how many creates one certification makes at most: the first, and up to
// eleven more, each placed by the server anew (nats-server places a consumer of one replica on a
// shuffled peer of the stream). With the two reads of the stream around each, a certification
// sends at most 24 reads of the stream.
const maxCertifyCreates = 12

// expiredCause names the whole read a copy whose certified view passed its marker window arms
// (expireAnchorLocked).
const expiredCause = "a proof past its marker window"

// attempt is one watcher a certification's create made, before its caller keeps one: its
// subscription, the trace of its create, and what the reads around that create decided (bracket):
// the certificate they gave it, or the reason they gave none.
type attempt struct {
	sub         *subscription
	trace       *bus.SnapshotTrace
	certificate bus.Certificate
	refusal     bus.Refusal
}

// certified reports whether the reads around a's create certified it.
func (a attempt) certified() bool { return a.certificate.Valid() }

// tracedWatch creates one invocation under its own trace; budget never owns its subscription.
func tracedWatch(ctx, budget context.Context, kv bus.KeyValue, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, *bus.SnapshotTrace, error) {
	if budget == nil {
		watcher, err := kv.WatchKeys(ctx, keys, opts...)
		return watcher, nil, err
	}
	traced, trace := bus.TraceSnapshot(ctx, budget)
	watcher, err := kv.WatchKeys(traced, keys, opts...)
	if err != nil {
		return nil, nil, err
	}
	return watcher, trace, nil
}

// attemptOf is watcher, which a traced create made under trace in the context cancel ends, as an
// attempt no reads around its create have decided on yet.
func attemptOf(watcher jetstream.KeyWatcher, cancel context.CancelFunc, trace *bus.SnapshotTrace) attempt {
	return attempt{sub: &subscription{watcher: watcher, cancel: cancel}, trace: trace, refusal: bus.NoTracedCreate}
}

// certification shares one budget across all metadata and creates. Each candidate's dedicated
// traced handle captures the pre-create stream read; read supplies the post-create read.
type certification struct {
	budget  context.Context
	cluster string
	setup   bus.StreamState
	read    func(context.Context) (bus.StreamState, error)
	moved   func() bool
	create  func() (attempt, error)
	retire  func(attempt)
}

func (c certification) bracket(a *attempt) {
	if !a.trace.Alive() {
		a.refusal = bus.Refusal{Reason: "the subscription ended"}
		return
	}
	before, sent, observed := a.trace.Before()
	if !observed {
		a.refusal = bus.NoTracedCreate
		return
	}
	after, err := c.read(c.budget)
	switch {
	case err != nil:
		a.refusal = bus.Refusal{Reason: "the post-create metadata read failed: " + err.Error()}
		return
	case c.budget.Err() != nil:
		a.refusal = bus.Refusal{Reason: "the certification budget expired"}
		return
	case c.moved != nil && c.moved():
		a.refusal = bus.Refusal{Reason: "the connection reconnected"}
		return
	}
	placement, placed := a.trace.Placement()
	a.certificate, a.refusal = (bus.Bracket{
		Setup: c.setup, Before: before, BeforeSent: sent, After: after,
		Placement: placement, Placed: placed, ConnectedCluster: c.cluster,
	}).Certify()
}

// Placement retries keep a usable candidate. A successful later metadata observation permits the
// newer candidate to replace the fallback; a later create or metadata error preserves it.
func (c certification) again(first attempt) (attempt, int) {
	kept, creates, retry := first, 1, first.refusal.Retry
	for (retry || !kept.trace.Alive()) && creates < maxCertifyCreates && c.budget.Err() == nil {
		next, err := c.create()
		creates++
		if err != nil {
			continue
		}
		c.bracket(&next)
		retry = next.refusal.Retry
		if next.trace.Alive() && (next.certified() || retry || !kept.trace.Alive()) {
			c.retire(kept)
			kept = next
			if next.certified() {
				break
			}
		} else {
			c.retire(next)
		}
	}
	return kept, creates
}
func (w *Watcher) certify(run context.Context, kv bus.KeyValue, s *setup, first attempt, life readLife) (kept attempt, wentBack bool) {
	// A watcher with no resume age keeps its ordinary watch path: no certification attempt, no
	// resume proof and no expiry-driven read.
	if w.resumeAge <= 0 {
		return first, false
	}
	wentBack = s.rolledBack
	c := certification{
		budget: s.budget, cluster: kv.ConnectedCluster(), setup: s.state,
		read: func(ctx context.Context) (bus.StreamState, error) {
			state, err := w.bracketRead(ctx, kv)
			wentBack = wentBack || errors.Is(err, errBracketWentBack)
			return state, err
		},
		moved:  life.moved,
		create: func() (attempt, error) { return w.createAttempt(run, s.budget, kv, s) },
		retire: w.retireAttempt,
	}
	if !wentBack {
		c.bracket(&first)
	}
	kept = first
	creates := 1
	if !first.certified() && !wentBack {
		kept, creates = c.again(first)
	}
	if s.budget.Err() != nil && kept.certified() {
		kept.certificate = bus.Certificate{}
		kept.refusal = bus.Refusal{Reason: "the certification budget expired"}
	}
	if !kept.certified() && !wentBack {
		w.logger().Info(w.name+" installs an uncertified read; its completion remains usable",
			slog.String("bucket", w.bucket), slog.String("reason", kept.refusal.Reason), slog.Int("creates", creates))
	}
	return kept, wentBack || s.rolledBack
}

// errBracketWentBack is what bracketRead answers a read that found the stream back at a lower
// sequence.
var errBracketWentBack = errors.New("the stream went back")

// bracketRead reads the bucket's stream for a watch's certification, before or after one of its
// creates, as one more observer of a rollback: it takes the watcher's point before the request
// (pointLocked), and an answer that finds the stream back at a lower sequence than that point's
// reference, under the same identity, takes the rollback transition (rollBackLocked), arming no
// read of its own, since its watch goes on to the whole read that repairs the copy or hands the
// repair off as it returns (watchDone), and is answered as errBracketWentBack. Any other answer is
// the stream's state, or the read's error.
func (w *Watcher) bracketRead(ctx context.Context, kv bus.KeyValue) (bus.StreamState, error) {
	point := w.ReadPoint()
	state, err := kv.ReadStreamState(ctx)
	if err == nil && w.observeBracket(point, state) {
		return state, errBracketWentBack
	}
	return state, err
}

func (w *Watcher) observeBracket(point ReadPoint, state bus.StreamState) bool {
	w.mu.Lock()
	wentBack := w.wentBackLocked(point, state)
	if wentBack {
		w.rollBackLocked(false)
	}
	w.mu.Unlock()
	if wentBack {
		w.logWentBack(state, point.reference)
	}
	return wentBack
}

// snapshotContext captures a certifying watch's pre-create stream observer at the actual send:
// any observed same-identity rollback takes the shared transition before installation. A watcher
// with no resume age traces nothing.
func (w *Watcher) snapshotContext(ctx context.Context, s *setup) context.Context {
	if w.resumeAge <= 0 {
		return ctx
	}
	return bus.WithSnapshotObserver(ctx, func() func(bus.StreamState) {
		point := w.ReadPoint()
		return func(state bus.StreamState) { s.rolledBack = w.observeBracket(point, state) || s.rolledBack }
	})
}

// Each retry has a subscription lifetime independent of the shared certification budget. The
// bus ends an unacknowledged create at the budget and disarms that guard on its acknowledgement.
func (w *Watcher) createAttempt(run, budget context.Context, kv bus.KeyValue, s *setup) (attempt, error) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(run, cancel)
	var opts []jetstream.WatchOpt
	if s.resume {
		opts = []jetstream.WatchOpt{jetstream.ResumeFromRevision(s.from + 1)}
	}
	watcher, trace, err := tracedWatch(w.snapshotContext(ctx, s), budget, kv, w.keys, opts...)
	joined := stop()
	if err != nil {
		cancel()
		return attempt{}, err
	}
	made := attemptOf(watcher, cancel, trace)
	if !joined {
		w.retireAttempt(made)
		return attempt{}, run.Err()
	}
	return made, nil
}

// retireAttempt stops and drains a rejected candidate asynchronously, registered with End.
// Its subscription context is cancelled only after Stop returns.
func (w *Watcher) retireAttempt(a attempt) {
	result := make(chan error, 1)
	w.mu.Lock()
	joined := !w.ended
	if joined {
		if w.stopping == nil {
			w.stopping = map[*subscription]chan error{}
		}
		w.stopping[a.sub] = result
	}
	w.mu.Unlock()
	go func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			err := a.sub.stop()
			if joined {
				w.mu.Lock()
				delete(w.stopping, a.sub)
				w.mu.Unlock()
				result <- err
			}
		}()
		drainAfterStop(a.sub.watcher.Updates(), done, w.after, nil)
	}()
}

// moved reports whether l's connection reconnected since l was read, leaving l as it is (endsNow
// records the end).
func (l readLife) moved() bool {
	return l.conn != nil && l.conn.Stats().Reconnects != l.reconnects
}

// establishLineageLocked records, under mu, the lineage a certified whole read's completion
// establishes: a new token, valid, certified through through.
func (w *Watcher) establishLineageLocked(through uint64) {
	w.lineage++
	w.lineageValid = true
	w.certifiedThrough = through
}

// invalidateLineageLocked ends the current view's lineage, under mu: a whole read installs, so its
// records reach the copy from its BeginRead on, or the view's certificate passed its marker window
// (expireAnchorLocked). The kept probe answers lose the right to show the copy complete, and still
// time the missed change.
func (w *Watcher) invalidateLineageLocked() {
	w.lineage++
	w.lineageValid = false
	w.certifiedThrough = 0
	for i := range w.candidates {
		w.candidates[i].shows = false
	}
}

// windowPassedLocked reports, under mu, whether the copy's proof time is a whole resume age old, on
// either clock: a marker stored after it may have been purged since. A watcher whose bucket no
// program purges the markers of, and one with no resume age, has no such window.
func (w *Watcher) windowPassedLocked() bool {
	if w.resumeAge <= 0 || w.resumeAge == NoMarkerPurge || w.shownAt.wall.IsZero() {
		return false
	}
	return w.shownAt.elapsed(w.instantOf(w.now())) >= w.resumeAge
}

// anchorIntactLocked reports, under mu, whether state, an authoritative read of the stream the
// copy reads, still holds the range the view is certified through: nothing past it was removed,
// and a bucket with no MaxAge was not emptied by a purge that left its last sequence where it was.
func (w *Watcher) anchorIntactLocked(state bus.StreamState) bool {
	return state.FirstSeq <= w.certifiedThrough+1 && (state.MaxAge != 0 || w.certifiedThrough == 0 || state.Msgs != 0)
}

// renewsLocked reports, under mu, whether a proof answer kept at lineage may move the proof time
// now: the resume proof holds and so does the lineage it was taken in.
func (w *Watcher) renewsLocked(lineage uint64) bool {
	return w.resumable && w.lineageValid && lineage == w.lineage
}

// expireAnchorLocked is a probe answer, or a kept one the copy reached, met past the marker window
// that cannot renew the certified range, under mu: the view's lineage ends and the proof is
// invalidated, unless none is held, and one whole read is armed, unless a re-read is due or a read
// is under way, which this answer joins. The copy follows until that read installs.
func (w *Watcher) expireAnchorLocked(generation uint64) {
	w.invalidateLineageLocked()
	if w.resumable {
		w.invalidateLocked()
	}
	if w.rereadTimer == nil && !w.reading {
		w.armReread(generation, 0, expiredCause)
	}
}

// filtered reports whether the watcher watches only some of the bucket's keys (WithKeys).
func (w *Watcher) filtered() bool {
	return w.keys != jetstream.AllKeys
}

// settleFiltered settles, for a filtered watcher (WithKeys), the range a probe of generation sent at
// sent found, past what its delivery reached: no record of the bucket at all may match its keys
// between the revision the copy is complete through and the probe's LastSeq, which no delivery can
// show. It asks the stream's leader once for the first message of its keys after that revision
// (bus.KeyValue.NextFromLeader). None, or one past the probe's LastSeq, settles the range: the
// probe's send shows the copy complete and the certified range reaches the probe's LastSeq, and the
// answers kept through it are dropped. One at or below it leaves the answer kept, for its delivery.
// The answer is applied only while point still holds, with the lineage it was taken in, and the
// marker window, where the bucket has one, still open: a failed or late lookup settles nothing, and
// neither does one for a view no certified whole read established.
func (w *Watcher) settleFiltered(generation uint64, kv bus.KeyValue, point ReadPoint, state bus.StreamState, sent instant) {
	next, found, err := kv.NextFromLeader(context.Background(), w.keys, point.Through+1)
	if err != nil || (found && next <= state.LastSeq) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || !w.pointHoldsLocked(point) || !w.following ||
		!w.renewsLocked(point.Lineage) || w.windowPassedLocked() {
		return
	}
	w.showAtLocked(sent)
	w.certifiedThrough = max(w.certifiedThrough, state.LastSeq)
	kept := 0
	for kept < len(w.candidates) && w.candidates[kept].lastSeq <= state.LastSeq {
		kept++
	}
	if kept > 0 {
		w.candidates = slices.Delete(w.candidates, 0, kept)
		w.armMissedLocked(generation)
	}
}
