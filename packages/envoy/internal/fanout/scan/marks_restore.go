package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The partition's reconcile. One goroutine of the marks loop (runReconcile) starts once the
// partition's owner is set, before a damage hold and before the core is built, and reads and writes
// through the marks store alone; what it settles reaches the partition's goroutine through the views
// hand-off. At the activation it lists the partition's markcopy.* and markheld.* keys and settles
// each listed session by marks.Reconcile: until that listing is served, every session's ends wait
// (MarkPending answers ReconcileUnsettled), and after it, each listed session's until it is settled.
// It reads both mark stores' identity records at each pass: a store whose identity differs from the
// one the other store recorded, or a marks-reconciled that does not name both current identities and
// the generation reconcile-gen holds, shuts the gate (MarksGate answers Held), and the reconcile then
// runs under that change, fenced by its fanout-fence put, settles each session by the change,
// records each session it cannot read in markheld.<sid> and held.<sid>, hands partition 0's restore
// wake what it settled and records its gate in the owner key. Once marks-reconciled names the current
// identities the gate opens and the views are read again from the copies.

// The reconcile's waits.
const (
	// reconcileRetryFirst and reconcileRetryLast bound the backoff of a put or a read the reconcile
	// makes again.
	reconcileRetryFirst = time.Second
	reconcileRetryLast  = time.Minute
	// identityReadAgain is how often an identity record that cannot be read is read again.
	identityReadAgain = time.Minute
	// heldSweepEvery is how often the owner lists its sessions' held.* keys outside a reconcile.
	heldSweepEvery = time.Minute
	// gateCheckEvery is how often a partition whose gate is open reads the identities again.
	gateCheckEvery = 5 * time.Second
)

// reconcileSettled is what a partition's reconcile under a new identity, or in the gate's other
// cases, settled, which it hands partition 0's restore wake (Partition.restoreWake) before it
// records its gate: which stores' identities changed (a native.MarkHeldChange word), both stores'
// identities as the identity records named them ("" where missing) and as they are now, the
// generation marks-reconciled names, under which the reconcile ran, the partition's restored
// standing records whose copies it flagged restored, and when its last forward write and its
// held.<sid> creates were done.
type reconcileSettled struct {
	Changed    string
	Before     native.MarkIdentities
	After      native.MarkIdentities
	Generation uint64
	Restored   uint64
	SettledAt  time.Time
}

// reconcileState is the reconcile's part of the marks loop. identified is closed once the first
// pass has read the identities; gated is whether the gate is shut, and full whether the reconcile's
// last put was refused for room. The rest changes only on the partition's goroutine, under the
// loop's mutex: listed, the listing flag, raised once the hand-off serves the activation's
// markcopy.* listing; unsettled, the sessions that listing named that the reconcile has not
// settled; held, the sessions held in markheld.<sid>; logged, the sessions whose written-back
// pending view the partition has counted held and logged.
type reconcileState struct {
	identified chan struct{}
	once       sync.Once
	gated      atomic.Bool
	full       atomic.Bool

	listed    bool
	unsettled map[string]bool
	held      map[string]bool
	logged    map[string]bool
}

// restoreChange is a change the reconcile hands the partition's goroutine: with listed, the
// markcopy.* listing's sessions, which raise the listing flag; settle, the session settled; hold and
// unhold, the session held in markheld.<sid> and settled from it; with setView, the session's view,
// kept from a view this process's own put holds, with SetPending at pending and EndPending at end.
type restoreChange struct {
	listing []string
	listed  bool
	settle  bool
	hold    bool
	unhold  bool
	setView bool
	view    protocol.MarkView
	pending *protocol.Position
	end     bool
}

// startReconcile starts the reconcile beside the activation, once the owner is set.
func (l *marksLoop) startReconcile() {
	r := &l.restore
	r.identified = make(chan struct{})
	l.mu.Lock()
	r.unsettled, r.held, r.logged = map[string]bool{}, map[string]bool{}, map[string]bool{}
	if !l.configured {
		r.listed = true
	}
	l.mu.Unlock()
	if !l.configured {
		r.once.Do(func() { close(r.identified) })
		return
	}
	l.p.runs.Go(func() { l.runReconcile(l.p.running) })
}

// identifiedNow closes identified, once.
func (r *reconcileState) identifiedNow() {
	r.once.Do(func() { close(r.identified) })
}

// gateHeld reports whether the reconcile's gate holds the mark-dependent acts: it waits for the
// first pass's read of the identities, so no mark applies before it.
func (l *marksLoop) gateHeld(ctx context.Context) bool {
	r := &l.restore
	if r.identified == nil {
		return false
	}
	select {
	case <-r.identified:
	case <-ctx.Done():
		return true
	}
	return r.gated.Load()
}

// unsettledLocked reports whether session sid's ends wait for the reconcile: every session until
// the listing is served, then each listed session until it is settled and each held session; l.mu
// is held.
func (l *marksLoop) unsettledLocked(sid string) bool {
	r := &l.restore
	return l.configured && (!r.listed || r.unsettled[sid] || r.held[sid])
}

// sessionHeld reports whether session sid is held in markheld.<sid>, whose mark-dependent acts wait.
func (l *marksLoop) sessionHeld(sid string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.restore.held[sid]
}

// absenceHeld reports whether the absence retirements of session sid wait: while the gate is shut,
// and while the session is held in markheld.<sid>.
func (l *marksLoop) absenceHeld(sid string) bool {
	return l.configured && (l.restore.gated.Load() || l.sessionHeld(sid))
}

// wakesHeld reports whether the wakes' re-store waits: while the gate is shut, the re-wakes and lapse
// wakes a check of absence decides are not stored.
func (l *marksLoop) wakesHeld() bool {
	return l.configured && l.restore.gated.Load()
}

// heldCountLocked is the partition's held sessions: those markheld.<sid> records and those whose
// view a write-back left pending; l.mu is held.
func (l *marksLoop) heldCountLocked() int {
	n := len(l.restore.held)
	for sid, v := range l.views {
		if pv, ok := v.(protocol.PendingView); ok && !l.restore.held[sid] {
			if _, wb := pv.Kind.(marks.PendingWrittenBack); wb {
				n++
			}
		}
	}
	return n
}

// serveRestore serves c's restore change for its session on the partition's goroutine, l.mu held,
// and answers the pending seam's calls it owes.
func (p *Partition) serveRestore(sid string, c *restoreChange) []PendingCall {
	l := p.marks
	r := &l.restore
	var seam []PendingCall
	p.log.Warn("PROBE serveRestore", "sid", sid, "listed", c.listed, "listing", c.listing, "hold", c.hold, "setView", c.setView, "inflight", ownPutInFlight(l.views[sid]), "settle", c.settle, "unhold", c.unhold)
	if c.listed {
		r.listed = true
		for _, s := range c.listing {
			r.unsettled[s] = true
		}
	}
	if c.hold {
		r.held[sid] = true
	}
	if c.setView && !ownPutInFlight(l.views[sid]) {
		if err := p.core.SetMarked(sid, c.view); err != nil {
			p.log.Error("a view the reconcile settled is refused by the core; the session keeps its view", "session", sid, "error", err)
		} else {
			l.setView(sid, c.view)
			l.noteWrittenBack(sid, c.view)
			if c.pending != nil {
				seam = append(seam, PendingCall{Sid: sid, Pos: *c.pending})
			}
			if c.end {
				seam = append(seam, PendingCall{Sid: sid, End: true})
			}
		}
	}
	if c.settle {
		delete(r.unsettled, sid)
	}
	if c.unhold {
		delete(r.held, sid)
	}
	if sid != "" && (c.settle || c.unhold || c.setView) {
		l.viewSettled(sid)
	}
	return seam
}

// ownPutInFlight reports whether v is a view this process's own put holds.
func ownPutInFlight(v protocol.MarkView) bool {
	pv, ok := v.(protocol.PendingView)
	if !ok {
		return false
	}
	_, own := pv.Kind.(marks.PendingOwnPut)
	return own
}

// noteWrittenBack logs session sid's written-back pending view once, when the partition first
// counts it held: the values the operator's end command takes for that mark. l.mu is held.
func (l *marksLoop) noteWrittenBack(sid string, v protocol.MarkView) {
	r := &l.restore
	pv, _ := v.(protocol.PendingView)
	k, written := pv.Kind.(marks.PendingWrittenBack)
	switch {
	case !written:
		delete(r.logged, sid)
	case !r.logged[sid]:
		r.logged[sid] = true
		l.p.log.Warn("marks: write-back pending", "session", sid, "owner", k.Mark.Owner, "actor", k.Mark.Actor,
			"binding_generation", k.Mark.BindingGeneration, "n", k.Mark.N)
	}
}

// postRestore puts c, the reconcile's change of session sid, on the views hand-off.
func (l *marksLoop) postRestore(sid string, c restoreChange) {
	l.post(viewChange{sid: sid, restore: &c})
}

// identities is what one pass of the reconcile read of the mark stores: both stores' identities
// now, the identity each store's record names of the other ("" where the record is missing), the
// envoy_session_marks identity under which partition 0 wrote fanout-identity, which that record also
// names ("" where it names none), the generation reconcile-gen holds (0 where absent) and whether it
// stands, and marks-reconciled, found or not.
type identities struct {
	now, recorded native.MarkIdentities
	fanoutUnder   string
	generation    uint64
	hasGeneration bool
	reconciled    native.MarksReconciled
	hasReconciled bool
}

// changed is which stores' identities changed, a native.MarkHeldChange word, "" for none: a
// missing marks-identity, alone or with fanout-identity, is a change of both stores, and a missing
// fanout-identity alone a change of envoy_fanout. Beside a present marks-identity,
// envoy_session_marks counts unchanged where fanout-identity was written under its current identity,
// whatever marks-identity says: a restore of envoy_fanout rolls marks-identity back, while
// fanout-identity stands in the store that was not restored.
func (ids identities) changed() string {
	missing := ids.recorded.Marks == ""
	writtenUnderNow := ids.fanoutUnder != "" && ids.fanoutUnder == ids.now.Marks
	inMarks := missing || (ids.recorded.Marks != ids.now.Marks && !writtenUnderNow)
	inFanout := missing || ids.recorded.Fanout != ids.now.Fanout
	switch {
	case inMarks && inFanout:
		return native.MarkHeldChangeBoth
	case inMarks:
		return native.MarkHeldChangeMarks
	case inFanout:
		return native.MarkHeldChangeFanout
	}
	return ""
}

// heldBefore is the earlier side of a held session's stored change, changed: the identities the
// records name, all current under none. A store counted changed whose record names its current
// identity, as a missing marks-identity counts envoy_fanout changed too, is named missing there,
// and envoy_session_marks, unchanged under envoy_fanout alone, is named at its current identity,
// which marks-identity need not name where fanout-identity was written under it.
func (ids identities) heldBefore(changed string) native.MarkIdentities {
	if changed == native.MarkHeldChangeNone {
		return ids.now
	}
	before := ids.recorded
	if changed != native.MarkHeldChangeMarks && before.Fanout == ids.now.Fanout {
		before.Fanout = ""
	}
	switch {
	case changed == native.MarkHeldChangeFanout:
		before.Marks = ids.now.Marks
	case before.Marks == ids.now.Marks:
		before.Marks = ""
	}
	return before
}

// open reports whether marks-reconciled names both current identities and the generation
// reconcile-gen holds.
func (ids identities) open() bool {
	m := ids.reconciled
	return ids.hasReconciled && m.MarksStreamID == ids.now.Marks && m.FanoutStreamID == ids.now.Fanout && m.Generation == ids.generation
}

// errIdentityUnreadable is an identity record that is listed and cannot be read, or does not decode:
// it holds the whole reconcile.
type errIdentityUnreadable struct {
	key string
	err error
}

func (e *errIdentityUnreadable) Error() string {
	return fmt.Sprintf("scan: the identity record %s cannot be read: %v", e.key, e.err)
}

func (e *errIdentityUnreadable) Unwrap() error { return e.err }

// readIdentities reads both stores' identities and records at their leaders.
func (l *marksLoop) readIdentities(ctx context.Context, s MarkStore) (identities, error) {
	var ids identities
	read := func(key string, fromMarks bool) (store.FanoutKey, error) {
		if fromMarks {
			return s.ReadMarksKey(ctx, key)
		}
		return s.ReadFanoutKey(ctx, key)
	}
	record := func(key string, fromMarks bool, decode func([]byte) error) error {
		k, err := read(key, fromMarks)
		if err != nil {
			if errors.Is(err, store.ErrKeyUnavailable) {
				return &errIdentityUnreadable{key: key, err: err}
			}
			return err
		}
		if !k.Found {
			return nil
		}
		if err := decode(k.Value); err != nil {
			return &errIdentityUnreadable{key: key, err: err}
		}
		return nil
	}
	if err := record(native.MarksIdentityKey, false, func(value []byte) error {
		rec, err := native.DecodeIdentityRecord(value)
		ids.recorded.Marks = rec.StreamID
		return err
	}); err != nil {
		return identities{}, err
	}
	if err := record(native.FanoutIdentityKey, true, func(value []byte) error {
		rec, err := native.DecodeFanoutIdentityRecord(value)
		ids.recorded.Fanout, ids.fanoutUnder = rec.StreamID, rec.MarksStreamID
		return err
	}); err != nil {
		return identities{}, err
	}
	gen, err := s.ReadMarksKey(ctx, native.ReconcileGenKey)
	if err != nil {
		return identities{}, err
	}
	if gen.Found {
		g, err := native.DecodeReconcileGen(gen.Value)
		if err != nil {
			return identities{}, fmt.Errorf("scan: %s does not decode: %w", native.ReconcileGenKey, err)
		}
		ids.generation, ids.hasGeneration = g.Generation, true
	}
	if rec, err := s.ReadFanoutKey(ctx, native.MarksReconciledKey); err == nil && rec.Found {
		if m, err := native.DecodeMarksReconciled(rec.Value); err == nil {
			ids.reconciled, ids.hasReconciled = m, true
		}
	} else if err != nil && !errors.Is(err, store.ErrKeyUnavailable) {
		return identities{}, err
	}
	for _, read := range []struct {
		stream string
		into   *string
	}{{"KV_" + native.MarksBucket, &ids.now.Marks}, {fanoutStateStream, &ids.now.Fanout}} {
		status, err := l.p.client.StreamStatus(ctx, read.stream, "")
		if err != nil {
			return identities{}, err
		}
		*read.into = status.ID
	}
	return ids, nil
}

// reconcileRun is the reconcile goroutine's own state: whether the activation's listing has been
// served (listed); the sessions left to settle under the run's change, with that change, its
// identities and fence, whether it ran gated, and whether it handed partition 0's restore wake what
// it settled; the gate this activation recorded; the backoff; when the held sessions' read and the
// held.* sweep are due; and each written-back pending view's next leader read.
type reconcileRun struct {
	listed   bool
	left     map[string]bool
	changed  string
	ids      identities
	fence    uint64
	gated    bool
	handed   bool
	restored uint64
	recorded *listenerwire.FanoutGate
	backoff  time.Duration
	sweepAt  time.Time
	heldAt   time.Time
	reread   map[string]*pendingReread
	heldKeys map[string]bool
}

// next is the run's next backoff, from reconcileRetryFirst doubling up to reconcileRetryLast.
func (r *reconcileRun) next() time.Duration {
	r.backoff = min(max(2*r.backoff, reconcileRetryFirst), reconcileRetryLast)
	return r.backoff
}

// gateCurrent reports whether the gate this activation recorded names ids' identities and the
// generation marks-reconciled names.
func (r *reconcileRun) gateCurrent(ids identities) bool {
	g := r.recorded
	return g != nil && g.MarksStreamID == ids.now.Marks && g.FanoutStreamID == ids.now.Fanout && g.ReconcileGen == ids.reconciled.Generation
}

// runReconcile runs the reconcile until ctx ends; the first held.* sweep comes a minute after the
// activation, whose reconcile under a change lists held.* itself.
func (l *marksLoop) runReconcile(ctx context.Context) {
	r := &reconcileRun{left: map[string]bool{}, sweepAt: l.p.clock.Now().Add(heldSweepEvery)}
	for ctx.Err() == nil {
		wait := l.reconcilePass(ctx, r)
		if l.p.clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

// reconcilePass is one pass of the reconcile and answers the wait before the next.
func (l *marksLoop) reconcilePass(ctx context.Context, r *reconcileRun) time.Duration {
	p := l.p
	s, err := l.markStore(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStream):
		// Before the mark stores exist no mark can stand: nothing is held.
		if !r.listed {
			r.listed = true
			l.postRestore("", restoreChange{listed: true})
		}
		l.restore.gated.Store(false)
		l.restore.identifiedNow()
		return time.Minute
	case err != nil:
		return r.next()
	}
	ids, err := l.readIdentities(ctx, s)
	var unreadable *errIdentityUnreadable
	switch {
	case errors.As(err, &unreadable):
		p.log.Warn("an identity record cannot be read; the reconcile and the mark-dependent acts wait and it is read again", "key", unreadable.key, "error", err)
		l.restore.gated.Store(true)
		l.restore.identifiedNow()
		l.reconcileHold(holdReconcilePut, unreadable.key, true)
		return identityReadAgain
	case err != nil:
		if ctx.Err() == nil {
			p.log.Warn("the reconcile could not read the mark stores' identities; it reads them again", "error", err)
		}
		if !l.restore.gated.Load() {
			l.restore.identifiedNow()
		}
		return r.next()
	}
	l.reconcileHold(holdReconcilePut, native.MarksIdentityKey, false)
	l.reconcileHold(holdReconcilePut, native.FanoutIdentityKey, false)
	opened := s.Opened()
	if ids.now.Marks != opened.Marks {
		// The adapter refuses every write once envoy_session_marks' identity moved: a new one opens.
		l.dropStore()
		l.restore.gated.Store(true)
		l.restore.identifiedNow()
		return 0
	}
	if s.Identity() != opened {
		// A new identity of envoy_session_ends, or a raised reconcile-gen, gates nothing, but the
		// adapter refuses every write once it reads one: a new one opens.
		l.dropStore()
		return 0
	}
	open := ids.open()
	wasGated := l.restore.gated.Swap(!open)
	l.restore.identifiedNow()
	changed := ids.changed()
	switch {
	case !r.listed, changed != "" && r.ids.now != ids.now, !open && !r.gateCurrent(ids) && r.stale(ids):
		r.changed, r.gated, r.handed = changed, !open, false
		if changed == "" && !open {
			r.changed = r.changedBefore(ids)
		}
		if err := l.reconcileAll(ctx, s, r, ids); err != nil {
			return r.waitAfter(ctx, p, err)
		}
	}
	if len(r.left) > 0 {
		if err := l.settleLeft(ctx, s, r); err != nil {
			return r.waitAfter(ctx, p, err)
		}
		if len(r.left) > 0 {
			return r.next()
		}
	}
	if r.changed != "" && !r.handed {
		if err := p.restoreWake(ctx, reconcileSettled{
			Changed: r.changed, Before: r.ids.recorded, After: r.ids.now, Generation: r.ids.reconciled.Generation, Restored: r.restored, SettledAt: p.clock.Now(),
		}); err != nil {
			return r.waitAfter(ctx, p, err)
		}
		r.handed = true
	}
	if r.gated && !open && !r.gateCurrent(ids) && !r.stale(ids) {
		if err := l.recordGate(ctx, s, r, ids); err != nil {
			return r.waitAfter(ctx, p, err)
		}
	}
	r.backoff = 0
	if wasGated && open {
		l.refillViews(ctx)
	}
	now := p.clock.Now()
	if !now.Before(r.heldAt) {
		r.heldAt = now.Add(l.settleHeld(ctx, s, changed))
	}
	if !now.Before(r.sweepAt) {
		r.sweepAt = now.Add(heldSweepEvery)
		l.sweepHeld(ctx, s)
	}
	reread := l.rereadPending(ctx, s, r)
	if !open {
		return min(reconcileRetryFirst, reread)
	}
	return min(gateCheckEvery, reread)
}

// pendingReread is when a written-back pending view's record is read again at the leader, and the
// wait after that read.
type pendingReread struct {
	at   time.Time
	wait time.Duration
}

// rereadPending reads again at the leader the record of each session whose view a write-back left
// pending, each with a backoff of its own from one second up to one minute, and settles from it each
// whose deposed write has landed (settlePending); it answers the wait until the next such read.
func (l *marksLoop) rereadPending(ctx context.Context, s MarkStore, r *reconcileRun) time.Duration {
	now := l.p.clock.Now()
	pending := map[string]bool{}
	l.mu.Lock()
	for sid, v := range l.views {
		if pv, ok := v.(protocol.PendingView); ok {
			if _, wb := pv.Kind.(marks.PendingWrittenBack); wb {
				pending[sid] = true
			}
		}
	}
	l.mu.Unlock()
	if r.reread == nil {
		r.reread = map[string]*pendingReread{}
	}
	maps.DeleteFunc(r.reread, func(sid string, _ *pendingReread) bool { return !pending[sid] })
	next := reconcileRetryLast
	for sid := range pending {
		rr := r.reread[sid]
		switch {
		case rr == nil:
			rr = &pendingReread{at: now.Add(reconcileRetryFirst), wait: reconcileRetryFirst}
			r.reread[sid] = rr
		case !now.Before(rr.at):
			l.settlePending(ctx, s, sid)
			rr.wait = min(2*rr.wait, reconcileRetryLast)
			rr.at = now.Add(rr.wait)
		}
		next = min(next, rr.at.Sub(now))
	}
	return next
}

// settlePending settles session sid's written-back pending view where a leader read of its record
// shows that the deposed write landed, the record holding the pending mark's N or a later N of its
// owner: the copy is written from the record, which removes pending, the view is set from the
// record, and the pending view ends (EndPending), so the core decides the mark from that record.
func (l *marksLoop) settlePending(ctx context.Context, s MarkStore, sid string) {
	run := &reconcileRun{}
	read := l.readSession(ctx, s, run, sid)
	if read.transient != nil || read.unreadable != nil || read.c == nil || read.c.Pending == nil {
		return
	}
	// No term: a key holding pending alone that this activation wrote back carries its term, which
	// a plain start's reconcile skips; this read settles that key only by its record.
	act := marks.Reconcile(marks.ReconcileInput{Record: read.rec, Copy: read.c, At: l.p.clock.Now()})
	if act.Pending != nil {
		return
	}
	if err := l.settleAct(ctx, s, run, sid, read, act); err != nil {
		l.p.log.Warn("the record of a written-back pending view shows its deposed write landed, and its copy could not be written from it; it is read again", "session", sid, "error", err)
		return
	}
	l.postRestore(sid, restoreChange{setView: true, view: recordView(read.rec), end: true})
}

// changedBefore is the change a gated reconcile settles under where the identity records match the
// current identities: the change of the run before it, where one was, as after a crash between
// partition 0's identity writes and marks-reconciled; "" otherwise.
func (r *reconcileRun) changedBefore(ids identities) string {
	if r.ids.now == ids.now {
		return r.changed
	}
	return ""
}

// waitAfter is the wait after err, a pass that did not end: a put refused for room holds the
// reconcile_put step.
func (r *reconcileRun) waitAfter(ctx context.Context, p *Partition, err error) time.Duration {
	if ctx.Err() == nil {
		p.log.Warn("the reconcile did not settle every session; it puts and reads again", "error", err)
	}
	return r.next()
}

// dropStore drops the marks store adapter, so the next use opens a new one.
func (l *marksLoop) dropStore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.store, l.fanout = nil, ""
}

// The steps of the reconcile's held series that the partition's reconcile holds at: a refused
// forward write, a listing or read of the reconcile that fails, and an identity record that cannot
// be read (reconcile_put), and a refused fanout-fence put (fence).
const (
	holdReconcilePut = "reconcile_put"
	holdFence        = "fence"
)

// ReconcileHold is one hold of the reconcile as its series names it: the step, and the key where
// one holds it.
type ReconcileHold struct {
	Step, Key string
}

// reconcileHold sets or clears the reconcile's hold at step for key, "" for none.
func (l *marksLoop) reconcileHold(step, key string, held bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reconcileHolds == nil {
		l.reconcileHolds = map[ReconcileHold]bool{}
	}
	h := ReconcileHold{Step: step, Key: key}
	if held {
		l.reconcileHolds[h] = true
	} else {
		delete(l.reconcileHolds, h)
	}
}

// reconcileHoldsLocked are the reconcile's holds now, in order; l.mu is held.
func (l *marksLoop) reconcileHoldsLocked() []ReconcileHold {
	out := slices.Collect(maps.Keys(l.reconcileHolds))
	slices.SortFunc(out, func(a, b ReconcileHold) int {
		if c := strings.Compare(a.Step, b.Step); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}

// stale reports whether ids differ from those the run last listed under.
func (r *reconcileRun) stale(ids identities) bool {
	return r.ids != ids
}

// errNoGeneration is a reconcile under a change that reads no reconcile-gen: partition 0 creates it
// before any other write of the mark core in envoy_session_marks, so the fence waits for it.
var errNoGeneration = errors.New("scan: reconcile-gen does not stand yet; the reconcile puts its fence once partition 0 has created it")

// reconcileAll is the reconcile's listings and the settle of every listed session under r's
// change: under a change, once reconcile-gen stands, the fence first and the record and held.*
// listings of every partition, each at or past the fence; then the partition's own markcopy.* and
// markheld.* keys, a held session's stored change made the union with this one. Each session it
// cannot settle yet stays in r.left; a session that held.* named and markheld.* does not has its
// held.<sid> deleted once it is settled.
func (l *marksLoop) reconcileAll(ctx context.Context, s MarkStore, r *reconcileRun, ids identities) error {
	p := l.p
	sessions, heldKeys := map[string]bool{}, map[string]bool{}
	var fence uint64
	if r.changed != "" {
		if !ids.hasGeneration {
			return errNoGeneration
		}
		var err error
		if fence, err = s.PutFence(ctx); err != nil {
			l.holdFull(holdFence, isFull(err))
			return fmt.Errorf("put %s: %w", native.FanoutFenceKey, err)
		}
		l.holdFull(holdFence, false)
		for _, prefix := range []string{native.MarkRecordKeyPrefix, native.HeldKeyPrefix} {
			listing, err := s.ListMarks(ctx, native.MarksBucket, prefix)
			if err != nil {
				return fmt.Errorf("list %s* of %s: %w", prefix, native.MarksBucket, err)
			}
			if listing.LastSeq < fence {
				return fmt.Errorf("%w: the listing of %s* answered at %d, below the fence %d", store.ErrUndecided, prefix, listing.LastSeq, fence)
			}
			for _, sid := range l.ownSessions(listing, "$KV."+native.MarksBucket+"."+prefix) {
				sessions[sid] = true
				if prefix == native.HeldKeyPrefix {
					heldKeys[sid] = true
				}
			}
		}
	}
	if hook := p.cfg.MarksHooks.BeforeMarkcopyListing; hook != nil {
		hook()
	}
	copies, err := s.ListOwn(ctx, native.MarkCopyKeyPrefix, p.owner.Revision())
	if err != nil {
		return fmt.Errorf("list %s*: %w", native.MarkCopyKeyPrefix, err)
	}
	listed := l.ownSessions(copies, "$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix)
	heldListing, err := s.ListOwn(ctx, native.MarkHeldKeyPrefix, p.owner.Revision())
	if err != nil {
		return fmt.Errorf("list %s*: %w", native.MarkHeldKeyPrefix, err)
	}
	held := l.ownSessions(heldListing, "$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix)
	for _, sid := range held {
		l.postRestore(sid, restoreChange{hold: true})
		if r.changed != "" {
			if err := l.unionHeld(ctx, s, sid, ids, r.changed); err != nil {
				return fmt.Errorf("hold %s under the union of its changes: %w", sid, err)
			}
		}
	}
	for _, sid := range listed {
		sessions[sid] = true
	}
	for _, sid := range held {
		delete(sessions, sid)
	}
	if !r.listed {
		r.listed = true
		l.postRestore("", restoreChange{listed: true, listing: listed})
	}
	r.ids, r.fence, r.restored, r.left, r.heldKeys = ids, fence, 0, sessions, heldKeys
	return l.settleLeft(ctx, s, r)
}

// unionHeld rewrites held session sid's stored change, under a further new identity, to the union
// of the two by compare-and-set at the revision read, and creates its held.<sid> where it is absent.
func (l *marksLoop) unionHeld(ctx context.Context, s MarkStore, sid string, ids identities, changed string) error {
	key, err := s.ReadFanoutKey(ctx, native.MarkHeldKeyPrefix+sid)
	if err != nil || !key.Found {
		return err
	}
	earlier, err := native.DecodeMarkHeld(key.Value)
	if err != nil {
		return err
	}
	if earlier.After != ids.now {
		union := marks.UnionHeldChange(earlier, native.MarkHeld{Changed: changed, Before: ids.recorded, After: ids.now})
		value, err := native.EncodeMarkHeld(union)
		if err != nil {
			return err
		}
		if _, err := l.p.owner.WriteOwnKey(ctx, native.MarkHeldKeyPrefix+sid, value, key.Revision); err != nil {
			return err
		}
	}
	if _, err := s.CreateHeld(ctx, sid); err != nil && !errors.Is(err, bus.ErrSubjectExists) {
		return err
	}
	return nil
}

// ownSessions are the sessions of listing's subjects under prefix that are the partition's.
func (l *marksLoop) ownSessions(listing bus.SubjectListing, prefix string) []string {
	var out []string
	for subject := range listing.Subjects {
		sid, ok := strings.CutPrefix(subject, prefix)
		if !ok || sid == "" || strings.Contains(sid, ".") || native.FanoutPartition(sid, l.p.cfg.Partitions) != l.p.partition {
			continue
		}
		out = append(out, sid)
	}
	slices.Sort(out)
	return out
}

// holdFull keeps whether the reconcile's last put at step was refused for room, and holds step
// while it is.
func (l *marksLoop) holdFull(step string, full bool) {
	l.restore.full.Store(full)
	l.reconcileHold(step, "", full)
}

// isFull reports whether err is a stream's refusal for room: 10077, "maximum bytes exceeded".
func isFull(err error) bool {
	var refusal *jetstream.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == jsStreamStoreFailed && refusal.Description == maxBytesExceeded
}

// The JetStream refusal of a put to a full stream.
const (
	jsStreamStoreFailed = 10077
	maxBytesExceeded    = "maximum bytes exceeded"
)

// sessionRead is what the reconcile read of one session: its record and copy at their leaders,
// each decoded where it holds a value; unreadable where a listed key cannot be read or a record
// does not decode, with why, recordUnread where that key is the record, and undecodable where the
// key answered a value that does not decode; transient where a read failed and is made again.
type sessionRead struct {
	record       store.Record
	copy         store.FanoutKey
	rec          *native.MarkRecord
	c            *native.MarkCopy
	unreadable   error
	recordUnread bool
	undecodable  bool
	transient    error
}

// recordUndecodable reports whether the session's record answered a value that does not decode.
func (r sessionRead) recordUndecodable() bool { return r.recordUnread && r.undecodable }

// readSession reads session sid's record and copy: under a fence, the record as the up-to read
// answered it, read again through the guard where it answered none; the copy through the guard. A
// key listed and unreadable, or a record that does not decode, is unreadable; a copy that does not
// decode beside a record that does is read as no copy, so the copy is written from the record, but
// under a change of envoy_session_marks, whose restored record may be older, it is unreadable too.
func (l *marksLoop) readSession(ctx context.Context, s MarkStore, r *reconcileRun, sid string) sessionRead {
	var read sessionRead
	var err error
	if r.fence != 0 {
		var records map[string]store.Record
		if records, err = s.ReadRecordsUpTo(ctx, []string{sid}, r.fence); err == nil {
			if read.record = records[sid]; !read.record.Found {
				read.record, err = s.Record(ctx, sid)
			}
		}
	} else {
		read.record, err = s.Record(ctx, sid)
	}
	switch {
	case errors.Is(err, store.ErrKeyUnavailable):
		read.unreadable, read.recordUnread = err, true
	case err != nil:
		read.transient = err
		return read
	case read.record.Found:
		rec, err := native.DecodeMarkRecord(read.record.Value)
		if err != nil {
			read.unreadable, read.recordUnread, read.undecodable = fmt.Errorf("%s%s does not decode: %w", native.MarkRecordKeyPrefix, sid, err), true, true
		} else {
			read.rec = &rec
		}
	}
	if read.copy, err = s.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+sid); err != nil {
		if !errors.Is(err, store.ErrKeyUnavailable) {
			read.transient = err
		} else if read.unreadable == nil {
			read.unreadable = err
		}
		return read
	}
	if read.copy.Found {
		c, err := native.DecodeMarkCopy(read.copy.Value)
		switch {
		case err == nil:
			read.c = &c
		case read.unreadable != nil:
		case read.rec == nil || r.changed == native.MarkHeldChangeMarks || r.changed == native.MarkHeldChangeBoth:
			// A record a repair of envoy_session_marks restored may be older than the current copy,
			// which cannot be read, so nothing is written from it.
			read.unreadable, read.undecodable = fmt.Errorf("%s%s does not decode: %w", native.MarkCopyKeyPrefix, sid, err), true
		default:
			l.p.log.Warn("a copy does not decode beside its record; the copy is written from the record", "session", sid, "error", err)
		}
	}
	return read
}

// settleLeft settles each session of r.left it can: one it settles, or holds in markheld.<sid>,
// leaves r.left. The deletes come before every forward write. A read that fails, a key listed that
// cannot be read, or a copy alone that does not decode, at a plain start or takeover, and a write
// that does not land leave the session in r.left, held in memory alone, and hold the reconcile_put
// step until a later pass settles it; a record that does not decode there is held in markheld.<sid>
// under none. Fan-out takes envoy_fanout's mark-family keys as its own only where markFamily says
// so: where they are planted no mark can have stood, so every session settles with no act and none
// is held, an undecodable record among them, which partition 0 names as planted; where that cannot
// be judged, none settles.
func (l *marksLoop) settleLeft(ctx context.Context, s MarkStore, r *reconcileRun) error {
	p := l.p
	switch l.markFamily(ctx) {
	case familyPlanted:
		for sid := range r.left {
			delete(r.left, sid)
			l.settled(sid)
		}
		return nil
	case familyUnknown:
		return errors.New("scan: the marks-on object's read failed while wake-key does not read; the reconcile acts on no mark-family key")
	}
	term, err := l.term(ctx)
	if err != nil {
		l.reconcileHold(holdReconcilePut, "", true)
		return err
	}
	type decided struct {
		sid  string
		read sessionRead
		act  marks.ReconcileAction
	}
	var all []decided
	failing := false
	for _, sid := range slices.Sorted(maps.Keys(r.left)) {
		if l.sessionHeld(sid) {
			delete(r.left, sid)
			continue
		}
		if hook := p.cfg.MarksHooks.BeforeReconcileSession; hook != nil {
			hook(sid)
		}
		read := l.readSession(ctx, s, r, sid)
		switch {
		case read.transient != nil, read.unreadable != nil && r.changed == "" && !read.recordUndecodable():
			p.log.Warn("the reconcile cannot read a listed session yet; its ends wait and it reads it again", "session", sid, "error", cmp.Or(read.transient, read.unreadable))
			failing = true
			continue
		case read.unreadable != nil:
			if err := l.holdSession(ctx, s, r, sid, read); err != nil {
				p.log.Warn("the reconcile could not hold a session it cannot read; it holds it again", "session", sid, "error", err)
				failing = true
				continue
			}
			delete(r.left, sid)
			l.settled(sid)
			continue
		}
		in := marks.ReconcileInput{Record: read.rec, Copy: read.c, Changed: r.changed, Term: term, At: p.clock.Now()}
		if r.changed == native.MarkHeldChangeBoth && read.rec != nil && read.rec.Ended == nil {
			if in.Heads, in.Unattributed, err = l.reconcileHeads(ctx, sid); err != nil {
				failing = true
				continue
			}
		}
		all = append(all, decided{sid: sid, read: read, act: marks.Reconcile(in)})
	}
	var firstErr error
	for _, phase := range []int{0, 1} {
		for _, d := range all {
			if !r.left[d.sid] || (phase == 0) != d.act.DeleteRecord {
				continue
			}
			if err := l.settleAct(ctx, s, r, d.sid, d.read, d.act); err != nil {
				firstErr = cmp.Or(firstErr, err)
				continue
			}
			delete(r.left, d.sid)
			if r.heldKeys[d.sid] {
				if err := l.deleteHeld(ctx, s, d.sid); err != nil {
					p.log.Warn("a settled session's held key could not be deleted; the minute sweep deletes it", "session", d.sid, "error", err)
				}
			}
			l.settled(d.sid)
		}
	}
	l.reconcileHold(holdReconcilePut, "", failing || firstErr != nil)
	return firstErr
}

// settled reports session sid settled: to the hook, and through the hand-off.
func (l *marksLoop) settled(sid string) {
	l.postRestore(sid, restoreChange{settle: true})
	if hook := l.p.cfg.MarksHooks.ReconcileSettled; hook != nil {
		hook(sid)
	}
}

// reconcileHeads are session sid's stored heads, read at envoy_context_records' leader, as end
// (c) weighs them (endCHeads).
func (l *marksLoop) reconcileHeads(ctx context.Context, sid string) ([]marks.HeadState, bool, error) {
	contexts, err := l.sessionContexts(ctx, sid)
	if err != nil {
		return nil, false, err
	}
	return l.endCHeads(ctx, contexts)
}

// settleAct makes act's writes for session sid over read, in the copy rules' order: the record's
// delete, then its forward write or its end (c), then the copy; and settles the session's view.
func (l *marksLoop) settleAct(ctx context.Context, s MarkStore, r *reconcileRun, sid string, read sessionRead, act marks.ReconcileAction) error {
	p := l.p
	rec := read.rec
	if act.DeleteRecord {
		if err := s.DeleteRecordAt(ctx, sid, read.record.Revision); err != nil {
			return fmt.Errorf("delete %s%s at %d: %w", native.MarkRecordKeyPrefix, sid, read.record.Revision, err)
		}
		rec = nil
	}
	copyLast := read.copy.Revision
	revision := read.record.Revision
	if act.DeleteRecord {
		revision = 0
	}
	if act.Forward != nil {
		fwd := *act.Forward
		c := native.MarkCopy{Record: &fwd}
		if act.Copy != nil {
			c = *act.Copy
		}
		copyValue, err := native.EncodeMarkCopy(c)
		var record []byte
		if err == nil {
			record, err = native.EncodeMarkRecord(fwd)
		}
		if err != nil {
			return err
		}
		if fwd.Ended != nil && rec != nil && rec.Ended == nil {
			// The copy's end is in effect only once its record lands, so the mark stands until then.
			l.postRestore(sid, restoreChange{setView: true, view: recordView(rec)})
		}
		out := l.put(ctx, s, store.MarkWrite{Session: sid, Copy: copyValue, CopyLast: copyLast, Record: record, RecordLast: revision})
		switch {
		case out.full:
			l.holdFull(holdReconcilePut, true)
			return fmt.Errorf("the forward write of %s's record was refused for room", sid)
		case out.err != nil:
			return out.err
		case !out.stored:
			return fmt.Errorf("the forward write of %s's record did not settle", sid)
		}
		l.holdFull(holdReconcilePut, false)
		p.log.Info("the reconcile wrote a record forward from its copy", "session", sid, "n", fwd.N, "change", r.changed)
		l.postRestore(sid, restoreChange{setView: true, view: recordView(&fwd)})
		if act.Landed != nil {
			l.answerLanded(ctx, s, sid, *act.Landed)
		}
		return nil
	}
	if act.EndC {
		standing := *rec
		key, err := l.wakeKey(ctx, s)
		if err != nil {
			key = processKey()
		}
		term, err := l.term(ctx)
		if err != nil {
			return err
		}
		if out := l.applyEnd(ctx, s, key, term, sid, standing.Owner, marks.OwnRetirement{}, native.MarkPosition{}, marks.NotPending{}, false,
			marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: standing.BindingGeneration}, nil); out != endDone {
			return fmt.Errorf("the end (c) of %s's restored record did not apply", sid)
		}
		return nil
	}
	c := act.Copy
	restored := r.changed == native.MarkHeldChangeMarks || r.changed == native.MarkHeldChangeBoth
	if restored && rec != nil && rec.Ended == nil && act.Pending == nil {
		flagged := native.MarkCopy{Record: rec, Restored: r.ids.now.Marks}
		if c == nil || (c.Record != nil && c.Record.Version == rec.Version && c.Tombstone == nil) {
			if read.c == nil || read.c.Restored != flagged.Restored || read.c.Record == nil || read.c.Record.Version != rec.Version {
				c = &flagged
			}
		}
		r.restored++
	}
	if c != nil {
		value, err := native.EncodeMarkCopy(*c)
		if err != nil {
			return err
		}
		if _, err := s.WriteBack(ctx, p.owner, sid, value, copyLast); err != nil {
			return fmt.Errorf("write %s%s: %w", native.MarkCopyKeyPrefix, sid, err)
		}
	}
	change := restoreChange{setView: true, view: recordView(rec)}
	if act.Pending != nil {
		pending := *act.Pending
		at := protocol.Position{StreamID: pending.Source.StreamID, Seq: pending.Source.Seq}
		var prior protocol.SettledView
		if rec != nil {
			prior = recordView(rec)
		}
		change.view = protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: pending, Revision: revision}, Prior: prior, Owner: pending.Owner, P: at}
		change.pending = &at
	}
	l.postRestore(sid, change)
	return nil
}

// answerLanded answers e, the end a forward write of session sid landed, on its owner's lane as the
// partition's own write of e answers it, with that answer's id. A keyed end names the end key that
// stood at its position; where neither of its keys stands there any longer, the reconcile answers
// nothing, and the end reader answers that key where it reads it.
func (l *marksLoop) answerLanded(ctx context.Context, s MarkStore, sid string, e marks.LandedEnd) {
	p := l.p
	keys, key := e.Keys(sid), ""
	for _, k := range keys {
		at, err := s.ReadEndKeyAt(ctx, k, e.At.Seq, e.At.StreamID)
		if err != nil {
			p.log.Warn("the reconcile could not read the end key of an end its forward write landed; the end reader answers it", "session", sid, "key", k, "error", err)
			return
		}
		if at.Present {
			key = k
			break
		}
	}
	if keys != nil && key == "" {
		p.log.Warn("no end key stands at the end a forward write landed; the reconcile answers nothing for it", "session", sid, "case", e.Case, "seq", e.At.Seq)
		return
	}
	wake, err := l.wakeKey(ctx, s)
	if err != nil {
		wake = processKey()
	}
	a, end := e.Answer(sid, key)
	job := &markJob{sid: sid, owner: e.Owner}
	l.publish(ctx, job, marks.EndAnswerID(wake, sid, job.lane(), a.Echo.N, end), native.LaneMessage{EndAnswer: &a})
}

// holdSession holds session sid, whose key the reconcile listed and cannot read: markheld.<sid> in
// envoy_fanout, at expectation 0, with the change it is held under, none at a plain start or
// takeover, which holds only a record that does not decode there, then held.<sid> in
// envoy_session_marks; a session already held keeps its markheld.<sid>.
func (l *marksLoop) holdSession(ctx context.Context, s MarkStore, r *reconcileRun, sid string, read sessionRead) error {
	p := l.p
	changed := cmp.Or(r.changed, native.MarkHeldChangeNone)
	held := native.MarkHeld{Changed: changed, Before: r.ids.heldBefore(changed), After: r.ids.now}
	if changed == native.MarkHeldChangeFanout {
		switch {
		case read.rec != nil:
			held.FanoutRecord = native.MarkFanoutRecordFound
		case read.recordUnread:
			held.FanoutRecord = native.MarkFanoutRecordUnread
		default:
			held.FanoutRecord = native.MarkFanoutRecordAbsent
		}
	}
	value, err := native.EncodeMarkHeld(held)
	if err != nil {
		return err
	}
	if hook := p.cfg.MarksHooks.BeforeCreateMarkheld; hook != nil {
		hook(sid)
	}
	if _, err := p.owner.WriteOwnKey(ctx, native.MarkHeldKeyPrefix+sid, value, 0); err != nil && !errors.Is(err, bus.ErrSubjectExists) {
		return err
	}
	if hook := p.cfg.MarksHooks.BeforeCreateHeld; hook != nil {
		hook(sid)
	}
	if _, err := s.CreateHeld(ctx, sid); err != nil && !errors.Is(err, bus.ErrSubjectExists) {
		return err
	}
	p.log.Warn("the reconcile holds a session whose mark state it cannot read", "session", sid, "change", changed, "error", read.unreadable)
	l.postRestore(sid, restoreChange{hold: true})
	// The held read last scheduled may have found none held and waits a minute: this one is due now.
	r.heldAt = time.Time{}
	return nil
}

// holdUndecodable holds session sid, whose record a running owner's decision read and could not
// decode, as a plain start's reconcile holds such a record: in markheld.<sid> under none and in
// held.<sid>, its acts waiting until a read settles it. Where the stack's mark-family keys are
// planted the record is partition 0's planted key and nothing is held, and where that cannot be
// judged nothing is either.
func (l *marksLoop) holdUndecodable(ctx context.Context, s MarkStore, sid string) {
	if !l.configured || l.sessionHeld(sid) || l.markFamily(ctx) != familyOwn {
		return
	}
	ids, err := l.readIdentities(ctx, s)
	if err != nil {
		return
	}
	r := &reconcileRun{ids: ids}
	read := l.readSession(ctx, s, r, sid)
	if !read.recordUndecodable() {
		return
	}
	if err := l.holdSession(ctx, s, r, sid, read); err != nil {
		l.p.log.Warn("the owner could not hold a session whose record does not decode; its next decision holds it", "session", sid, "error", err)
	}
}

// recordGate records the gate in the owner key, with the partition's count of markheld keys.
func (l *marksLoop) recordGate(ctx context.Context, s MarkStore, r *reconcileRun, ids identities) error {
	p := l.p
	listing, err := s.ListOwn(ctx, native.MarkHeldKeyPrefix, p.owner.Revision())
	if err != nil {
		return err
	}
	gate := listenerwire.FanoutGate{
		MarksStreamID: ids.now.Marks, FanoutStreamID: ids.now.Fanout, ReconcileGen: ids.reconciled.Generation,
		HeldSessions: uint64(len(l.ownSessions(listing, "$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix))),
	}
	if err := p.owner.RecordGate(ctx, gate); err != nil {
		return err
	}
	gate.Term = p.owner.Term()
	r.recorded = &gate
	p.log.Info("the partition recorded its gate", "marks", gate.MarksStreamID, "fanout", gate.FanoutStreamID, "generation", gate.ReconcileGen, "held", gate.HeldSessions)
	return nil
}

// refillViews reads every view of the partition's sessions again from their copies, as the
// activation does, and sets each through the hand-off, keeping a view this process's own put holds:
// at the gate's opening.
func (l *marksLoop) refillViews(ctx context.Context) {
	views, err := l.readViews(ctx)
	if err != nil {
		l.p.log.Warn("the owner could not read its marked sessions' copies again at the gate's opening", "error", err)
		return
	}
	for _, sid := range l.markedSessions() {
		if _, ok := views[sid]; !ok {
			l.postRestore(sid, restoreChange{setView: true})
		}
	}
	for sid, v := range views {
		if _, pending := l.view(sid).(protocol.PendingView); pending {
			continue
		}
		l.postRestore(sid, restoreChange{setView: true, view: v})
	}
}

// copyView is the view a copy gives its session at a load of the views: a copy or tombstone that
// holds pending, or a key that holds it alone, gives the written-back mark's pending view, a
// record's copy its record's view, and a tombstone none.
func copyView(c native.MarkCopy) protocol.MarkView {
	if p := c.Pending; p != nil {
		at := protocol.Position{StreamID: p.Source.StreamID, Seq: p.Source.Seq}
		return protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: *p}, Prior: recordView(c.Record), Owner: p.Owner, P: at}
	}
	if v := recordView(c.Record); v != nil {
		return v
	}
	return nil
}

// settleHeld reads each session the partition holds in markheld.<sid> again and settles each that
// reads by its stored change, under a further new identity (changed) first rewriting that change to
// the union of the two; it answers the wait before the next read.
func (l *marksLoop) settleHeld(ctx context.Context, s MarkStore, changed string) time.Duration {
	p := l.p
	listing, err := s.ListOwn(ctx, native.MarkHeldKeyPrefix, p.owner.Revision())
	if err != nil {
		return reconcileRetryFirst
	}
	sessions := l.ownSessions(listing, "$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix)
	if len(sessions) == 0 {
		return identityReadAgain
	}
	for _, sid := range sessions {
		if err := l.settleOneHeld(ctx, s, sid); err != nil {
			p.log.Info("a held session cannot be settled yet; it is read again", "session", sid, "error", err)
		}
	}
	return reconcileRetryFirst
}

// settleOneHeld settles held session sid where its keys read: by its stored change, the settle's
// write first, then held.<sid>'s delete, then markheld.<sid>'s purge, and its end (c) derived again.
func (l *marksLoop) settleOneHeld(ctx context.Context, s MarkStore, sid string) error {
	p := l.p
	key, err := s.ReadFanoutKey(ctx, native.MarkHeldKeyPrefix+sid)
	if err != nil || !key.Found {
		return err
	}
	held, err := native.DecodeMarkHeld(key.Value)
	if err != nil {
		return err
	}
	// A session held under none, at a plain start, settles by the plain-start rules.
	changed := held.Changed
	if changed == native.MarkHeldChangeNone {
		changed = ""
	}
	run := &reconcileRun{changed: changed, ids: identities{recorded: held.Before, now: held.After}}
	read := l.readSession(ctx, s, run, sid)
	switch {
	case read.transient != nil:
		return read.transient
	case read.unreadable != nil:
		return read.unreadable
	}
	term, err := l.term(ctx)
	if err != nil {
		return err
	}
	in := marks.ReconcileInput{Record: read.rec, Copy: read.c, Changed: changed, FanoutRecord: held.FanoutRecord, Term: term, At: p.clock.Now()}
	if changed == native.MarkHeldChangeBoth && read.rec != nil && read.rec.Ended == nil {
		if in.Heads, in.Unattributed, err = l.reconcileHeads(ctx, sid); err != nil {
			return err
		}
	}
	if err := l.settleAct(ctx, s, run, sid, read, marks.Reconcile(in)); err != nil {
		return err
	}
	if err := l.deleteHeld(ctx, s, sid); err != nil {
		return err
	}
	if _, err := p.owner.PurgeOwnKey(ctx, native.MarkHeldKeyPrefix+sid, key.Revision); err != nil {
		return err
	}
	// A held session stays out of r.left, so the listing that named it is answered here.
	l.postRestore(sid, restoreChange{unhold: true, settle: true})
	l.checkEndC(sid)
	return nil
}

// deleteHeld deletes held.<sid> by its one message's sequence, after its leader read.
func (l *marksLoop) deleteHeld(ctx context.Context, s MarkStore, sid string) error {
	key, err := s.ReadMarksKey(ctx, native.HeldKeyPrefix+sid)
	if err != nil || !key.Found {
		return err
	}
	return s.DeleteHeld(ctx, sid, key.Revision)
}

// sweepHeld lists the partition's sessions' held.* keys and settles each that has no
// markheld.<sid> by its record and copy, deleting it once they match.
func (l *marksLoop) sweepHeld(ctx context.Context, s MarkStore) {
	p := l.p
	listing, err := s.ListMarks(ctx, native.MarksBucket, native.HeldKeyPrefix)
	if err != nil {
		return
	}
	for _, sid := range l.ownSessions(listing, "$KV."+native.MarksBucket+"."+native.HeldKeyPrefix) {
		if l.sessionHeld(sid) {
			continue
		}
		key, err := s.ReadFanoutKey(ctx, native.MarkHeldKeyPrefix+sid)
		if err != nil || key.Found {
			continue
		}
		run := &reconcileRun{}
		read := l.readSession(ctx, s, run, sid)
		if read.transient != nil || read.unreadable != nil {
			continue
		}
		term, err := l.term(ctx)
		if err != nil {
			return
		}
		if err := l.settleAct(ctx, s, run, sid, read, marks.Reconcile(marks.ReconcileInput{Record: read.rec, Copy: read.c, Term: term, At: p.clock.Now()})); err != nil {
			continue
		}
		if err := l.deleteHeld(ctx, s, sid); err != nil {
			p.log.Warn("an orphaned held key could not be deleted; the sweep deletes it again", "session", sid, "error", err)
		}
	}
}
