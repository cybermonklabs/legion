package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// HoldHooks are the natslive test seams of an owner's session holds, each nil in production.
type HoldHooks struct {
	// Turn runs on each owner's goroutine once each turn of its run, before the turn decides any
	// source, with the owner's partition: a test calls there the methods that run on that goroutine
	// (HoldSession, EndHoldCause, HoldPosition, SetPending, EndPending and Retire).
	Turn func(ctx context.Context, partition uint32, p *Partition)
	// BeforeHeldRead runs before each read a drain makes of a held source at seq: an error fails the
	// read, and a hook that blocks delays it.
	BeforeHeldRead func(ctx context.Context, partition uint32, seq uint64) error
	// BeforeRederive runs before an activation resolves again the head of session sid's context
	// cid, whose hold position it read: an error fails that resolution's read.
	BeforeRederive func(ctx context.Context, partition uint32, sid, cid string) error
}

type sessionHold struct {
	causes       map[protocol.HoldKey]*holdCause
	marks        map[string]holdMark
	values       map[string]listenerwire.FanoutContextState
	replaced     map[string]uint64
	baseline     map[string]protocol.ContextState
	baselineWire map[string]listenerwire.FanoutContextState
	live         *protocol.Partition
	liveRetry    map[string]protocol.Source
	liveRetryAt  time.Time
	drain        *sessionDrain
	caughtUp     bool
	joinedAt     uint64
	end          *store.EndPhase
	endContexts  []string
	endQueued    bool
}

type endEntry struct {
	ready    bool
	stalled  bool
	sid      string
	end      store.EndPhase
	contexts []string
	cuts     map[string]uint64
	boundary map[string]*boundaryRegistration
}

type boundaryRegistration struct {
	epoch      uint64
	registered bool
	lost       bool
	unreadable bool
	marker     *protocol.ContextState
}

type holdCause struct {
	position protocol.Position
	head     *protocol.Source
	checkAt  time.Time
}

type holdMark struct {
	position protocol.Position
	at       time.Time
}

type sessionDrain struct {
	core     *protocol.Partition
	next     uint64
	queue    []*owed
	held     *heldSource
	reads    <-chan protocol.Source
	ahead    *protocol.Source
	stop     context.CancelFunc
	blocked  *protocol.Source
	start    protocol.Position
	boundary map[string]*boundaryRegistration
}

type pendingView struct {
	pos    protocol.Position
	passed bool
}

func newSessionHold() *sessionHold {
	return &sessionHold{
		causes: map[protocol.HoldKey]*holdCause{}, marks: map[string]holdMark{},
		values: map[string]listenerwire.FanoutContextState{}, replaced: map[string]uint64{},
	}
}

func (h *sessionHold) position() (protocol.Position, bool) {
	var low protocol.Position
	found := false
	for _, ctx := range slices.Sorted(maps.Keys(h.marks)) {
		if m := h.marks[ctx]; !found || m.position.Seq < low.Seq {
			low, found = m.position, true
		}
	}
	return low, found
}

func (h *sessionHold) mark(ctx string, position protocol.Position, at time.Time) {
	m, ok := h.marks[ctx]
	if !ok {
		h.marks[ctx] = holdMark{position: position, at: at}
		return
	}
	if position.Seq < m.position.Seq {
		m.position = position
	}
	if at.Before(m.at) {
		m.at = at
	}
	h.marks[ctx] = m
}

func (p *Partition) heldFor(sid string) bool {
	h := p.holds[sid]
	return h != nil && !h.caughtUp
}

// HoldSession begins cause on session sid's context ctx at position, a source of the partition's
// stream, at the time at: the session's one hold carries it beside its other causes, keyed by
// (cause, ctx), and a cause already standing on ctx keeps its earlier position. The session's
// queued writes not stored yet leave the queue and enter the hold, which then holds from the
// source after the next checkpoint's, or from position where that is earlier, and the session's
// state goes back to the state that checkpoint holds, so they are decided and written again from
// there. It runs on the partition's goroutine.
func (p *Partition) HoldSession(sid string, cause protocol.HoldCause, ctx string, position protocol.Position, at time.Time) {
	p.hold(sid, protocol.HoldKey{Cause: cause, Context: ctx}, position, at, nil)
}

func (p *Partition) hold(sid string, key protocol.HoldKey, position protocol.Position, at time.Time, head *protocol.Source) {
	h := p.holds[sid]
	if h == nil {
		h = newSessionHold()
		p.holds[sid] = h
	}
	h.caughtUp, h.joinedAt = false, 0
	if settled, snap, taken := p.takeQueued(sid); taken {
		p.core.SetSession(sid, snap.state)
		if settled+1 < position.Seq {
			position.Seq = settled + 1
		}
	}
	if c, ok := h.causes[key]; ok {
		if position.Seq < c.position.Seq {
			c.position = position
		}
	} else {
		h.causes[key] = &holdCause{position: position, head: head, checkAt: p.clock.Now().Add(p.retryEvery())}
	}
	h.mark(key.Context, position, at)
	p.log.Info("a session is held", "session", sid, "cause", key.Cause, "context", key.Context, "seq", position.Seq)
}

func (p *Partition) takeQueued(sid string) (uint64, snapshot, bool) {
	settled, snap := p.checkpointState()
	taken := false
	for _, o := range p.queue {
		if o.backfill != nil && slices.ContainsFunc(o.writes[o.stored:], func(w protocol.Write) bool { return w.Session == sid }) {
			o.backfill, o.writes, taken = nil, o.writes[:o.stored], true
			continue
		}
		kept := o.writes[:o.stored]
		for _, w := range o.writes[o.stored:] {
			if w.Session == sid {
				taken = true
				continue
			}
			kept = append(kept, w)
		}
		o.writes = kept
	}
	return settled, snap, taken
}

// EndHoldCause ends cause on session sid's context ctx. A cause that ends while another stands
// changes neither the hold position nor its start; once the last ends, the session's held copies
// and markers are written again from the hold position on, in order. It runs on the partition's
// goroutine.
func (p *Partition) EndHoldCause(sid string, cause protocol.HoldCause, ctx string) {
	p.endCause(sid, protocol.HoldKey{Cause: cause, Context: ctx}, 0)
}

func (p *Partition) endCause(sid string, key protocol.HoldKey, replacedAt uint64) {
	h := p.holds[sid]
	if h == nil {
		return
	}
	if _, ok := h.causes[key]; !ok {
		return
	}
	delete(h.causes, key)
	if replacedAt != 0 {
		h.replaced[key.Context] = replacedAt
	}
	p.log.Info("a session hold's cause ended", "session", sid, "cause", key.Cause, "context", key.Context, "causes", len(h.causes))
}

// HeldSession reports whether session sid is held, so a rebuild's end phase goes into its
// mailboxes at its hold's release (store.RebuildArm).
func (p *Partition) HeldSession(sid string) bool { return p.heldFor(sid) }

// OweEndPhase takes end, a rebuild's end phase, for each held session's mailboxes, which its drain
// writes at end.Boundary in source order: the session's held copies up to the boundary, the
// registration marker of each context's registration in force there, with the pair it resolves
// to by then, a rebuild_complete marker of each recovery id, then its later copies. The contexts'
// values carry it (FanoutContextState's rebuild_end fields) until the batch after it is stored. Each
// session of unmarked, a registered context whose state cannot give its marker, is held from the
// source after the boundary, with an error naming the context, and takes the end phase the same
// way once its state can give the marker (store.RebuildArm).
func (p *Partition) OweEndPhase(_ context.Context, end store.EndPhase, unmarked []protocol.ContextKey) error {
	for _, key := range unmarked {
		p.log.Error("a registered context's stored state cannot give its registration marker; its session is held, and its mailbox gets no rebuild_complete without the marker",
			"session", key.Session, "context", key.Context, "boundary", end.Boundary.Seq)
		p.holdFrom(key.Session, key.Context, protocol.Position{StreamID: end.Boundary.StreamID, Seq: end.Boundary.Seq + 1})
	}
	state := p.core.State()
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		if h.caughtUp {
			continue
		}
		var contexts []string
		for key, st := range state.Contexts {
			if key.Session == sid && st.Status == listenerwire.FanoutContextStatusRegistered {
				contexts = append(contexts, key.Context)
			}
		}
		for cid := range h.values {
			if !slices.Contains(contexts, cid) {
				contexts = append(contexts, cid)
			}
		}
		slices.Sort(contexts)
		owed := end
		h.end, h.endContexts, h.endQueued = &owed, contexts, false
	}
	return nil
}

func (p *Partition) holdFrom(sid, ctx string, position protocol.Position) {
	h := p.holds[sid]
	if h == nil {
		h = newSessionHold()
		p.holds[sid] = h
	}
	h.caughtUp, h.joinedAt = false, 0
	if settled, snap, taken := p.takeQueued(sid); taken {
		p.core.SetSession(sid, snap.state)
		if settled+1 < position.Seq {
			position.Seq = settled + 1
		}
	}
	h.mark(ctx, position, p.clock.Now())
	p.log.Info("a session is held", "session", sid, "context", ctx, "seq", position.Seq)
}

func (p *Partition) queueEnd(sid string, h *sessionHold, d *sessionDrain) {
	e := &endEntry{
		sid: sid, end: *h.end, contexts: h.endContexts, cuts: map[string]uint64{},
		boundary: map[string]*boundaryRegistration{},
	}
	state := d.core.State()
	for _, cid := range e.contexts {
		key := protocol.ContextKey{Session: sid, Context: cid}
		if st, ok := state.Contexts[key]; ok {
			if st.Status == listenerwire.FanoutContextStatusRegistered {
				e.cuts[cid] = st.Cut
			}
			continue
		}
		if b, ok := d.boundary[cid]; ok {
			copied := *b
			e.boundary[cid] = &copied
		}
	}
	o := &owed{src: protocol.Source{StreamID: p.identity, Seq: e.end.Boundary.Seq}, end: e}
	d.queue = append(d.queue, o)
	h.endQueued = true
	p.fillEnd(o, d)
}

func (p *Partition) fillEnd(o *owed, d *sessionDrain) {
	e := o.end
	if e.ready {
		return
	}
	state := d.core.State()
	var markers []store.Marker
	var mailboxes []string
	for _, cid := range e.contexts {
		if b, ok := e.boundary[cid]; ok {
			if b.unreadable {
				if !e.stalled {
					e.stalled = true
					p.log.Error("a held session's end phase waits: its context's boundary registration metadata could not be proven",
						"session", e.sid, "context", cid, "boundary", e.end.Boundary.Seq)
				}
				return
			}
			if !b.registered {
				continue
			}
			mailbox, err := native.SessionMailboxSubject(e.sid, cid)
			if err != nil {
				continue
			}
			mailboxes = append(mailboxes, mailbox)
			if b.marker == nil || b.marker.CutStreamID == e.end.Boundary.StreamID && b.marker.Cut > e.end.Boundary.Seq {
				continue
			}
			m, has := store.RegistrationMarker(*b.marker, mailbox, e.end.RecoveryIDs)
			if !has {
				if !e.stalled {
					e.stalled = true
					p.log.Error("a held session's end phase waits: its context's state cannot give the registration marker of its registration in force at the boundary",
						"session", e.sid, "context", cid, "boundary", e.end.Boundary.Seq)
				}
				return
			}
			markers = append(markers, m)
			continue
		}
		st, ok := state.Contexts[protocol.ContextKey{Session: e.sid, Context: cid}]
		if !ok || st.Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(e.sid, cid)
		if err != nil {
			continue
		}
		mailboxes = append(mailboxes, mailbox)
		cut, registered := e.cuts[cid]
		if !registered || st.Cut != cut || st.CutStreamID == e.end.Boundary.StreamID && st.Cut > e.end.Boundary.Seq {
			continue
		}
		m, has := store.RegistrationMarker(st, mailbox, e.end.RecoveryIDs)
		if !has {
			if !e.stalled {
				e.stalled = true
				p.log.Error("a held session's end phase waits: its context's state cannot give the registration marker of its registration in force at the boundary",
					"session", e.sid, "context", cid, "boundary", e.end.Boundary.Seq)
			}
			return
		}
		markers = append(markers, m)
	}
	if p.cfg.RecipientCursor {
		slices.SortFunc(markers, func(a, b store.Marker) int {
			return cmp.Compare(store.MailboxHash(a.Mailbox), store.MailboxHash(b.Mailbox))
		})
		slices.SortFunc(mailboxes, func(a, b string) int {
			return cmp.Compare(store.MailboxHash(a), store.MailboxHash(b))
		})
	}
	for _, id := range e.end.RecoveryIDs {
		for _, mailbox := range mailboxes {
			markers = append(markers, store.Marker{Kind: native.MarkerRebuildComplete, Mailbox: mailbox, RecoveryID: id})
		}
	}
	o.markers, e.ready = markers, true
}

func (p *Partition) noteBoundary(ctx context.Context, d *sessionDrain, key protocol.ContextKey, src protocol.Source) error {
	if d.boundary == nil {
		d.boundary = map[string]*boundaryRegistration{}
	}
	b := d.boundary[key.Context]
	if b == nil {
		b = &boundaryRegistration{}
		if st, ok := d.core.Context(key); ok {
			b.epoch = st.Epoch
			b.registered = st.Status == listenerwire.FanoutContextStatusRegistered
			b.lost = st.Status == protocol.StatusLost
			if b.registered {
				if st.CutStreamID == "" {
					b.unreadable = true
				} else {
					copied := st
					b.marker = &copied
				}
			}
		}
		d.boundary[key.Context] = b
	}
	rec, err := p.heads.Head(ctx, src)
	if errors.Is(err, store.ErrHeadRefused) {
		return nil
	}
	if err != nil {
		return err
	}
	if rec == nil || rec.Head == nil || rec.Epoch < b.epoch {
		return nil
	}
	head := rec.Head
	b.epoch = rec.Epoch
	if head.Lost != "" {
		b.registered, b.lost, b.marker = false, true, nil
		return nil
	}
	if b.lost && head.Change.Kind != listenerwire.CatchupChangeRegistration {
		return nil
	}
	b.lost = false
	if head.Status != listenerwire.CatchupStatusRegistered {
		b.registered, b.marker = false, nil
		return nil
	}
	b.registered = true
	rev := rec.Revision
	if head.Registration.Identity.Revision != nil {
		rev = *head.Registration.Identity.Revision
	}
	if b.marker != nil && (head.Registration.Identity.Origin != b.marker.RegistrationOrigin || rev != b.marker.RegistrationRevision) {
		b.marker = nil
	}
	return nil
}

// HoldPosition is session sid's lowest held source: the lowest hold position of its contexts,
// stored or not, which an activation reads from the stored ones before its first decision. It is
// false only where the session has neither a live hold nor a stored hold position, so it answers a
// stored position until the checkpoint batch that drops it, also while the session's drain runs
// after its last cause has ended. It runs on the partition's goroutine.
func (p *Partition) HoldPosition(sid string) (protocol.Position, bool) {
	h := p.holds[sid]
	if h == nil {
		return protocol.Position{}, false
	}
	return h.position()
}

// SetPending makes session sid pending for a mark at source pos: until EndPending, its absence
// retirement requests wait, while the retire step's (Retire) still publish, and the checkpoint
// does not pass pos until the partition's window holds Config.Batch sources above its checkpoint,
// where it passes pos, calls Config.BatchBoundReached with sid, and the session stays pending. A
// pos the checkpoint may pass already, at or below the partition's settled source or of another
// identity of its stream, as a reconcile's write-back after the bound gives, holds no checkpoint
// and calls no hook. A session already pending keeps the lower of the two positions while the
// checkpoint has not passed it. The view is not stored. It runs on the partition's goroutine, from
// within a hook the owner calls there too.
func (p *Partition) SetPending(sid string, pos protocol.Position) {
	passed := pos.StreamID != p.identity || pos.Seq <= p.settled
	if v, ok := p.pending[sid]; ok && !v.passed && (passed || v.pos.Seq <= pos.Seq) {
		return
	}
	p.pending[sid] = &pendingView{pos: pos, passed: passed}
}

// EndPending ends session sid's pending view: its absence retirement requests publish again from
// the next absence check, and the checkpoint passes its mark's source. It runs on the partition's
// goroutine, from within a hook the owner calls there too.
func (p *Partition) EndPending(sid string) {
	delete(p.pending, sid)
}

func (p *Partition) barrier(seq uint64) bool {
	for _, v := range p.pending {
		if !v.passed && v.pos.Seq <= seq {
			return true
		}
	}
	return false
}

func (p *Partition) settles(seq uint64) bool {
	if !p.barrier(seq) {
		return true
	}
	if p.uncommitted() < p.batch() {
		return false
	}
	var reached []string
	for sid, v := range p.pending {
		if !v.passed && v.pos.Seq <= seq {
			v.passed = true
			reached = append(reached, sid)
		}
	}
	if bound := p.cfg.BatchBoundReached; bound != nil {
		for _, sid := range slices.Sorted(slices.Values(reached)) {
			bound(sid)
		}
	}
	return true
}

// Retire is the retire step of session sid on this partition, on the partition's goroutine: it
// publishes, through the absence retirement path under the copy fence, the retirement request of
// each of the session's contexts that the partition's heads view holds registered, whether or not
// the session is pending, and once that view holds none of them registered, it calls the
// replica's retire-end hook (Config.RetireEnd) with the session. It reports done only once the view
// holds no context of the session registered and the hook reports done; a context still
// registered, a hook that reports not done and a request the stream refused leave it not done, for
// its caller to take the step again.
func (p *Partition) Retire(ctx context.Context, sid string) (bool, error) {
	state := p.CurrentState()
	held, registered := false, false
	for _, key := range slices.SortedFunc(maps.Keys(state.Contexts), compareContextKeys) {
		if key.Session != sid {
			continue
		}
		held = true
		st := state.Contexts[key]
		if st.LivePending {
			registered = true
			continue
		}
		if st.Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		registered = true
		if _, err := p.owner.RequestRetirement(ctx, sid, key.Context, st.Revision); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return false, stop
			}
			return false, err
		}
	}
	if !held || registered {
		return !held, nil
	}
	if end := p.cfg.RetireEnd; end != nil {
		return end(ctx, sid)
	}
	return true, nil
}

func (p *Partition) holdHead(ctx context.Context, src protocol.Source, cls protocol.Classification, why error) error {
	key := protocol.ContextKey{Session: cls.Session, Context: cls.Context}
	var value *listenerwire.FanoutContextState
	if _, ok := p.core.Context(key); !ok && !p.heldValue(cls.Session, cls.Context) {
		v, ok, err := listenerwire.FanoutContextState{}, false, why
		if !errors.Is(why, store.ErrUnknownEpoch) {
			v, ok, err = p.heads.UnresolvedValue(ctx, src)
		}
		if err != nil || !ok {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			v = listenerwire.FanoutContextState{Accepted: []string{}, Follows: []string{}}
		}
		value = &v
	}
	p.log.Warn("the owner could not resolve a head; its session is held from it", "seq", src.Seq, "subject", src.Subject, "error", why)
	p.hold(cls.Session, protocol.HoldKey{Cause: protocol.HoldUnavailable, Context: cls.Context}, src.Position(), p.clock.Now(), &src)
	if value != nil {
		p.holds[cls.Session].values[cls.Context] = *value
	}
	if err := p.observeHeld(ctx, src, p.holds[cls.Session]); err != nil {
		return err
	}
	p.enqueue(&owed{src: src})
	return nil
}

func (p *Partition) heldValue(sid, ctx string) bool {
	h := p.holds[sid]
	if h == nil {
		return false
	}
	_, ok := h.values[ctx]
	return ok
}

func (p *Partition) quarantineHydration() error {
	state := p.core.State()
	for _, key := range slices.SortedFunc(maps.Keys(state.Contexts), compareContextKeys) {
		if !state.Contexts[key].Unhydrated {
			continue
		}
		h := p.holds[key.Session]
		if h == nil {
			h = newSessionHold()
			p.holds[key.Session] = h
		}
		h.caughtUp, h.joinedAt = false, 0
		if err := p.pinSession(key.Session, h); err != nil {
			return err
		}
		cause := protocol.HoldKey{Cause: protocol.HoldHydration, Context: key.Context}
		if _, standing := h.causes[cause]; !standing {
			c := &holdCause{checkAt: p.clock.Now().Add(p.retryEvery())}
			if m, ok := h.marks[key.Context]; ok {
				c.position = m.position
			}
			h.causes[cause] = c
		}
		p.log.Warn("a saved context recovered without its authority or topic text; its session copies nothing until hydration verifies",
			"session", key.Session, "context", key.Context)
	}
	return nil
}

func (p *Partition) positionHydration(src protocol.Source) {
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		for _, key := range slices.SortedFunc(maps.Keys(h.causes), compareHoldKeys) {
			c := h.causes[key]
			if key.Cause != protocol.HoldHydration || c.position.Seq != 0 {
				continue
			}
			c.position = src.Position()
			h.mark(key.Context, c.position, p.clock.Now())
		}
	}
}

func (p *Partition) hydrate(ctx context.Context, key protocol.ContextKey) (bool, error) {
	h := p.holds[key.Session]
	st, ok := p.core.Context(key)
	if h != nil && h.baseline != nil {
		st, ok = h.baseline[key.Context]
	}
	if !ok || !st.Unhydrated {
		return true, nil
	}
	hydrated, err := p.heads.Hydrate(ctx, key.Session, key.Context, st)
	if err != nil {
		if stop := p.stopped(ctx); stop != nil {
			return false, stop
		}
		return false, nil
	}
	p.core.HydrateContext(key, hydrated)
	if h != nil {
		h.baseline[key.Context] = hydrated
		if h.live != nil {
			h.live.HydrateContext(key, hydrated)
		}
		if h.drain != nil {
			h.drain.core.HydrateContext(key, hydrated)
		}
	}
	apply := func(s *snapshot) {
		if s == nil {
			return
		}
		before, exists := s.state.Contexts[key]
		if exists && before.Change == hydrated.Change && before.Revision == hydrated.Revision && before.Epoch == hydrated.Epoch {
			before.Scope, before.Topics, before.Unhydrated = hydrated.Scope, hydrated.Topics, false
			s.state.Contexts[key] = before
		}
	}
	if p.held != nil {
		apply(p.held.before)
	}
	for _, o := range p.queue {
		apply(o.before)
	}
	if p.kept != nil {
		apply(&p.kept.state)
	}
	return true, nil
}

func (p *Partition) decideHeldHead(ctx context.Context, src protocol.Source, cls protocol.Classification, h *sessionHold) error {
	key := protocol.HoldKey{Cause: protocol.HoldUnavailable, Context: cls.Context}
	_, standing := h.causes[key]
	var known *protocol.ContextState
	if st, ok := p.core.Context(protocol.ContextKey{Session: cls.Session, Context: cls.Context}); ok {
		known = &st
	}
	rec, err := p.heldRecord(ctx, src, known)
	if err == nil && rec != nil {
		src.Context = rec
		if err := p.observeHeld(ctx, src, h); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, store.ErrHeadRefused) {
		if observeErr := p.observeHeld(ctx, src, h); observeErr != nil {
			return observeErr
		}
	}
	switch {
	case errors.Is(err, store.ErrHeadRefused):
	case err != nil:
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		if _, hydrating := h.causes[protocol.HoldKey{Cause: protocol.HoldHydration, Context: cls.Context}]; hydrating {
			p.enqueue(&owed{src: src})
			return nil
		}
		if !standing {
			return p.holdHead(ctx, src, cls, err)
		}
	case rec != nil && rec.IsRegistration() && standing:
		p.endCause(cls.Session, key, src.Seq)
	}
	p.enqueue(&owed{src: src})
	return nil
}

func (p *Partition) resolveHead(ctx context.Context, src protocol.Source) (bool, error) {
	cls := protocol.Classify(src.Subject)
	var known *protocol.ContextState
	if st, ok := p.core.Context(protocol.ContextKey{Session: cls.Session, Context: cls.Context}); ok {
		known = &st
	}
	rec, err := p.heldRecord(ctx, src, known)
	switch {
	case errors.Is(err, store.ErrHeadRefused) || err == nil && rec == nil:
		return true, nil
	case err != nil:
		return false, p.stopped(ctx)
	}
	if err := p.heads.Resolve(ctx, p.client, p.clock.Now, src, rec); err != nil {
		return false, p.stopped(ctx)
	}
	if p.confirms(cls, known, *rec, src.Seq) {
		if _, err := p.owner.ConfirmRegistration(ctx, src, *rec, p.heads.Epoch()); err != nil {
			return false, p.stopped(ctx)
		}
	}
	return true, nil
}

func (p *Partition) holdTurn(ctx context.Context) error {
	if turn := p.cfg.HoldHooks.Turn; turn != nil {
		turn(ctx, p.partition, p)
	}
	now := p.clock.Now()
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		if !now.Before(h.liveRetryAt) {
			for _, cid := range slices.Sorted(maps.Keys(h.liveRetry)) {
				if err := p.observeHeld(ctx, h.liveRetry[cid], h); err != nil {
					return err
				}
			}
			h.liveRetryAt = now.Add(p.retryEvery())
		}
		for _, key := range slices.SortedFunc(maps.Keys(h.causes), compareHoldKeys) {
			c := h.causes[key]
			if now.Before(c.checkAt) {
				continue
			}
			var resolved bool
			var err error
			switch {
			case key.Cause == protocol.HoldHydration:
				resolved, err = p.hydrate(ctx, protocol.ContextKey{Session: sid, Context: key.Context})
			case c.head != nil:
				resolved, err = p.resolveHead(ctx, *c.head)
			default:
				continue
			}
			if err != nil {
				return err
			}
			if resolved {
				p.endCause(sid, key, 0)
			} else {
				c.checkAt = now.Add(p.retryEvery())
			}
		}
		if h.drainable() && !h.caughtUp {
			if err := p.drainSession(ctx, sid, h); err != nil {
				return err
			}
		}
	}
	return nil
}

func compareHoldKeys(a, b protocol.HoldKey) int {
	return cmp.Or(cmp.Compare(a.Context, b.Context), cmp.Compare(a.Cause, b.Cause))
}

func compareContextKeys(a, b protocol.ContextKey) int {
	return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
}

func (p *Partition) liveThrough() uint64 {
	if p.held != nil {
		return p.held.src.Seq - 1
	}
	return p.decided()
}

func (p *Partition) drainSession(ctx context.Context, sid string, h *sessionHold) error {
	d := h.drain
	if d == nil {
		start, ok := h.position()
		if !ok && len(h.causes) != 0 {
			return nil
		}
		if !ok {
			if h.end == nil {
				h.caughtUp, h.joinedAt = true, p.decided()
				return nil
			}
			start = protocol.Position{StreamID: h.end.Boundary.StreamID, Seq: h.end.Boundary.Seq + 1}
		}
		core, err := p.core.ForkSession(sid, protocol.Position{StreamID: p.identity, Seq: start.Seq - 1})
		if err != nil {
			return err
		}
		if h.baseline != nil {
			state := core.State()
			clear(state.Contexts)
			for cid, st := range h.baseline {
				st.LivePending = false
				state.Contexts[protocol.ContextKey{Session: sid, Context: cid}] = st
			}
			core.SetSession(sid, state)
		}
		d = &sessionDrain{core: core, next: start.Seq, start: start}
		p.readHeld(d, start.Seq)
		h.drain = d
	}
	if err := p.storeDrain(ctx, h); err != nil {
		return err
	}
	if d.blocked != nil {
		floor, err := p.cw.RetentionFloor(ctx)
		if err != nil {
			return p.stopped(ctx)
		}
		if floor >= d.blocked.Seq {
			d.stop()
			d.ahead, d.blocked = nil, nil
			p.readHeld(d, d.next)
		}
	}
	through := p.liveThrough()
	for h.drainable() && len(d.queue) < p.batch() && d.next <= through {
		if d.held != nil {
			done, err := p.drainResolve(ctx, d)
			if err != nil {
				return err
			}
			if !done {
				break
			}
			continue
		}
		src, ok := d.take(through)
		if !ok {
			break
		}
		if src.Seq > d.next {
			if err := p.retentionGap(d, src.Seq); err != nil {
				return err
			}
		}
		d.next = src.Seq
		if p.needsHydration(sid, h, d, src) {
			d.ahead, d.blocked = &src, &src
			break
		}
		d.blocked = nil
		if h.end != nil && !h.endQueued && src.Seq > h.end.Boundary.Seq {
			p.queueEnd(sid, h, d)
		}
		if err := p.drainDecide(ctx, sid, h, d, src); err != nil {
			return err
		}
		p.endSupersededHydration(sid, h, d)
		for _, o := range d.queue {
			if o.end != nil {
				p.fillEnd(o, d)
			}
		}
	}
	if h.end != nil && !h.endQueued && len(h.causes) == 0 && d.held == nil && d.next > through && through >= h.end.Boundary.Seq {
		p.queueEnd(sid, h, d)
	}
	if err := p.storeDrain(ctx, h); err != nil {
		return err
	}
	if len(h.causes) == 0 && d.next > through && len(d.queue) == 0 && d.held == nil && h.end == nil {
		p.core.JoinSession(sid, d.core)
		h.baseline, h.baselineWire = nil, nil
		d.stop()
		h.drain, h.caughtUp, h.joinedAt = nil, true, p.decided()
		p.log.Info("a session's drain has caught up; the session leaves its hold", "session", sid, "through", through)
	}
	return nil
}

func (d *sessionDrain) take(through uint64) (protocol.Source, bool) {
	if d.ahead == nil {
		select {
		case src := <-d.reads:
			d.ahead = &src
		default:
			return protocol.Source{}, false
		}
	}
	if d.ahead.Seq > through {
		return protocol.Source{}, false
	}
	src := *d.ahead
	d.ahead = nil
	return src, true
}

func (p *Partition) readHeld(d *sessionDrain, seq uint64) {
	ctx, cancel := context.WithCancel(p.running)
	reads := make(chan protocol.Source, p.batch())
	d.reads, d.stop = reads, cancel
	identity := p.identity
	p.runs.Add(1)
	go func() {
		defer p.runs.Done()
		for ctx.Err() == nil {
			if hook := p.cfg.HoldHooks.BeforeHeldRead; hook != nil {
				if err := hook(ctx, p.partition, seq); err != nil {
					_ = p.clock.Sleep(ctx, p.retryEvery())
					continue
				}
			}
			msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", seq)
			err = store.CountUnreadable(p.cfg.Unreadable, bus.Stream, err)
			if err != nil {
				if !errors.Is(err, bus.ErrNoMessage) && ctx.Err() == nil {
					p.log.Warn("a drain could not read a held source; it reads again", "seq", seq, "error", err)
				}
				_ = p.clock.Sleep(ctx, p.retryEvery())
				continue
			}
			src := protocol.Source{StreamID: identity, Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}
			select {
			case reads <- src:
				seq = msg.Sequence + 1
			case <-ctx.Done():
			}
		}
	}()
}

func (p *Partition) retentionGap(d *sessionDrain, first uint64) error {
	gap := &owed{src: protocol.Source{StreamID: p.identity, Seq: d.next}, retained: first, writer: listenerwire.FanoutWriterKindDrain, writerStart: d.start}
	state := d.core.State()
	for _, key := range slices.SortedFunc(maps.Keys(state.Contexts), compareContextKeys) {
		if state.Contexts[key].Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return err
		}
		gap.writes = append(gap.writes, protocol.Write{
			Kind: protocol.WriteMarker, Marker: native.GapKindRetention, Session: key.Session, Context: key.Context,
			Mailbox: mailbox, Source: protocol.Position{StreamID: p.identity, Seq: d.next},
		})
	}
	d.queue = append(d.queue, gap)
	if p.cfg.RecipientCursor {
		store.OrderRecipients(gap.writes)
	}
	return nil
}

func (p *Partition) drainDecide(ctx context.Context, sid string, h *sessionHold, d *sessionDrain, src protocol.Source) error {
	if p.cfg.Omit != nil && p.cfg.Omit(src.Subject, src.Seq) {
		d.next = src.Seq + 1
		return nil
	}
	cls := protocol.Classify(src.Subject)
	if cls.Class == protocol.ClassContextRecord {
		if cls.Session != sid {
			d.next = src.Seq + 1
			return nil
		}
		key := protocol.ContextKey{Session: sid, Context: cls.Context}
		if at, ok := h.replaced[cls.Context]; ok && src.Seq < at {
			if h.end != nil && !h.endQueued && src.Seq <= h.end.Boundary.Seq {
				if err := p.noteBoundary(ctx, d, key, src); err != nil {
					if stop := p.stopped(ctx); stop != nil {
						return stop
					}
					d.ahead = &src
					p.log.Warn("the held boundary registration metadata could not be read; the drain reads it again",
						"session", sid, "context", cls.Context, "seq", src.Seq, "error", err)
					return nil
				}
			}
			d.core.ForgetContext(key)
			d.next = src.Seq + 1
			return nil
		}
		var known *protocol.ContextState
		if st, ok := d.core.Context(key); ok {
			known = &st
		}
		rec, err := p.heldRecord(ctx, src, known)
		if err == nil && rec != nil {
			err = p.heads.Resolve(ctx, p.client, p.clock.Now, src, rec)
		}
		if err == nil && rec != nil && p.confirms(cls, known, *rec, src.Seq) {
			rec, err = p.owner.ConfirmRegistration(ctx, src, *rec, p.heads.Epoch())
		}
		switch {
		case errors.Is(err, store.ErrHeadRefused):
			rec = nil
		case err != nil:
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			d.ahead = &src
			p.hold(sid, protocol.HoldKey{Cause: protocol.HoldUnavailable, Context: cls.Context}, src.Position(), p.clock.Now(), &src)
			return nil
		}
		src.Context = rec
	}
	src.ControlStreamID = p.control
	var result protocol.Result
	var err error
	if protocol.OnWriterLane(cls) {
		if result, err = store.DecideLaneSource(ctx, store.LaneBlocks{Client: p.client}, d.core, src); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			d.ahead = &src
			return nil
		}
	} else if result, err = d.core.Step(src); err != nil {
		return err
	}
	d.next = src.Seq + 1
	if result.Pending != nil {
		d.held = &heldSource{src: src}
		return nil
	}
	d.queue = append(d.queue, drainOwed(src, result, nil, d.start))
	if p.cfg.RecipientCursor {
		store.OrderRecipients(d.queue[len(d.queue)-1].writes)
	}
	return nil
}

func (p *Partition) drainResolve(ctx context.Context, d *sessionDrain) (bool, error) {
	result, done, err := p.readFor(ctx, d.core, d.held)
	if err != nil || !done {
		return false, err
	}
	d.queue = append(d.queue, drainOwed(d.held.src, result, d.held.backfill, d.start))
	if p.cfg.RecipientCursor {
		store.OrderRecipients(d.queue[len(d.queue)-1].writes)
	}
	d.held = nil
	return true, nil
}

func drainOwed(src protocol.Source, result protocol.Result, backfill *store.Backfill, start protocol.Position) *owed {
	o := &owed{src: src, backfill: backfill, writer: listenerwire.FanoutWriterKindDrain, writerStart: start}
	for _, w := range result.Writes {
		if w.Kind == protocol.WriteCopy || w.Kind == protocol.WriteMarker {
			o.writes = append(o.writes, w)
		}
	}
	return o
}

func (p *Partition) storeDrain(ctx context.Context, h *sessionHold) error {
	d := h.drain
	retry := !p.clock.Now().Before(p.retryAt)
	for len(d.queue) > 0 {
		o := d.queue[0]
		if p.controlHeld && o.src.Seq > p.controlAfter || o.refusal != nil && !retry {
			break
		}
		if err := p.store(ctx, o); err != nil {
			return err
		}
		if !o.settled() {
			break
		}
		if o.end != nil {
			h.end, h.endContexts, h.endQueued = nil, nil, false
		}
		if o.retained != 0 {
			for ctx, m := range h.marks {
				if m.position.Seq < o.retained {
					m.position.Seq = o.retained
					h.marks[ctx] = m
				}
			}
		}
		d.queue[0] = nil
		d.queue = d.queue[1:]
	}
	return nil
}

func (p *Partition) stopDrains() {
	for _, h := range p.holds {
		if h.drain != nil {
			h.drain.stop()
			h.drain = nil
		}
	}
}

func (p *Partition) markValue(value *listenerwire.FanoutContextState, key protocol.ContextKey, through uint64) {
	value.HoldStreamID, value.HoldSeq, value.HoldAt = "", nil, time.Time{}
	value.RebuildEndStreamID, value.RebuildEndSeq, value.RebuildEndRecoveryIDs = "", nil, nil
	h := p.holds[key.Session]
	if h == nil || h.caughtUp && through >= h.joinedAt {
		return
	}
	if h.end != nil && slices.Contains(h.endContexts, key.Context) {
		boundary := h.end.Boundary.Seq
		value.RebuildEndStreamID, value.RebuildEndSeq, value.RebuildEndRecoveryIDs = h.end.Boundary.StreamID, &boundary, slices.Clone(h.end.RecoveryIDs)
	}
	m, ok := h.marks[key.Context]
	if !ok {
		return
	}
	seq := m.position.Seq
	value.HoldStreamID, value.HoldSeq, value.HoldAt = m.position.StreamID, &seq, m.at
}

// lowestHeld is the lowest hold position among the partition's held sessions that a batch through
// through still carries in its contexts' values (markValue): a session's positions count from its
// hold's start until the batch after its drain has caught up and through passes the drain's join,
// so a draining session stays covered until the commit that settles its drain.
func (p *Partition) lowestHeld(through uint64) (protocol.Position, bool) {
	var low protocol.Position
	found := false
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		if h.caughtUp && through >= h.joinedAt {
			continue
		}
		if position, ok := h.position(); ok && (!found || position.Seq < low.Seq) {
			low, found = position, true
		}
	}
	return low, found
}

func (p *Partition) dropJoined(through uint64) {
	for sid, h := range p.holds {
		if h.caughtUp && through >= h.joinedAt {
			delete(p.holds, sid)
		}
	}
}

func (p *Partition) storedHold(sid, ctx string, value listenerwire.FanoutContextState) bool {
	unresolved := value.Cut == nil
	if value.HoldSeq == nil && value.RebuildEndSeq == nil {
		return unresolved
	}
	h := p.holds[sid]
	if h == nil {
		h = newSessionHold()
		p.holds[sid] = h
	}
	if value.RebuildEndSeq != nil {
		h.end = &store.EndPhase{
			Boundary:    protocol.Position{StreamID: value.RebuildEndStreamID, Seq: *value.RebuildEndSeq},
			RecoveryIDs: slices.Clone(value.RebuildEndRecoveryIDs),
		}
		if !slices.Contains(h.endContexts, ctx) {
			h.endContexts = append(h.endContexts, ctx)
			slices.Sort(h.endContexts)
		}
	}
	if value.HoldSeq == nil {
		return unresolved
	}
	h.mark(ctx, protocol.Position{StreamID: value.HoldStreamID, Seq: *value.HoldSeq}, value.HoldAt)
	if unresolved {
		h.values[ctx] = value
	}
	return unresolved
}

func (p *Partition) rederive(ctx context.Context, through uint64) error {
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		for _, cid := range slices.Sorted(maps.Keys(h.marks)) {
			if err := p.rederiveContext(ctx, sid, cid, h, through); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Partition) rederiveContext(ctx context.Context, sid, cid string, h *sessionHold, through uint64) error {
	if err := p.pinSession(sid, h); err != nil {
		return err
	}
	key := protocol.HoldKey{Cause: protocol.HoldUnavailable, Context: cid}
	delete(h.causes, key)
	delete(h.replaced, cid)
	if hook := p.cfg.HoldHooks.BeforeRederive; hook != nil {
		if err := hook(ctx, p.partition, sid, cid); err != nil {
			return fmt.Errorf("scan: %w: resolve %s/%s's held head again: %w", store.ErrUndecided, sid, cid, err)
		}
	}
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return err
	}
	mark := h.marks[cid]
	ck := protocol.ContextKey{Session: sid, Context: cid}
	floor, err := p.cw.RetentionFloor(ctx)
	if err != nil {
		return err
	}
	h.live.SetLivePending(ck, floor >= mark.position.Seq)
	derived := false
	for seq := mark.position.Seq; seq <= through; {
		msg, err := p.client.NextBySubject(ctx, bus.Stream, subject, seq)
		err = store.CountUnreadable(p.cfg.Unreadable, bus.Stream, err)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return nil
		case err != nil:
			return fmt.Errorf("scan: %w: read %s's held head at %d again: %w", store.ErrUndecided, subject, seq, err)
		case msg.Sequence > through:
			return nil
		}
		src := p.sourceOf(msg.Sequence, msg.Subject, msg.Time, msg.Header, msg.Data)
		seq = msg.Sequence + 1
		if err := p.observeHeld(ctx, src, h); err != nil {
			return err
		}
		if _, hydrating := h.causes[protocol.HoldKey{Cause: protocol.HoldHydration, Context: cid}]; hydrating {
			continue
		}
		if derived {
			continue
		}
		if _, standing := h.causes[key]; !standing {
			resolved, err := p.resolveHead(ctx, src)
			if err != nil {
				return err
			}
			if resolved {
				derived = true
				continue
			}
			h.causes[key] = &holdCause{position: mark.position, head: &src, checkAt: p.clock.Now().Add(p.retryEvery())}
			continue
		}
		if rec, err := p.heads.Record(ctx, src, nil); err == nil && rec != nil && rec.IsRegistration() {
			p.endCause(sid, key, src.Seq)
			derived = true
		}
	}
	return nil
}
