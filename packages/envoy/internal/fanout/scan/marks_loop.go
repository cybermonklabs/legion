package scan

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The marks loop: a partition's mark state (marksLoop), which the Partition holds in one field.
// The partition's goroutine decides each mark source with its core and hands the mark's reads,
// writes and answer to the loop, which makes them off that goroutine, one goroutine for each mark,
// so a write that waits never holds a copy. The loop changes neither the core nor part (2) itself:
// each outcome goes on its views hand-off, a queue under its mutex that a post never blocks on, and
// the partition's goroutine serves it (Partition.serveMarks) at the start of CheckAbsence, of each
// Turn and of each pass of Run, and before it decides a source, so protocol.Partition and part (2)
// are only ever called there.

// HoldPositions is the session hold as the mark step reads it: the position of the first source of
// session sid that the hold keeps unstored, false where it holds none.
type HoldPositions interface {
	HoldPosition(sid string) (protocol.Position, bool)
}

// PendingSeam is the partition's pending seam: SetPending holds session sid's checkpoint below pos
// and its absence retirements while its mark is pending, and EndPending ends both. The mark step
// calls SetPending on the partition's goroutine when the core decides a mark, and EndPending there
// once the mark's write has settled or the mark is decided with no write.
type PendingSeam interface {
	SetPending(sid string, pos protocol.Position)
	EndPending(sid string)
}

// PendingCall is one call a RecordingPendingSeam took: SetPending of Sid at Pos, or, with End,
// EndPending of Sid.
type PendingCall struct {
	Sid string
	Pos protocol.Position
	End bool
}

// RecordingPendingSeam is the PendingSeam of a MarksLoopConfig that names none: it holds nothing
// and records each call, safe from any goroutine.
type RecordingPendingSeam struct {
	mu    sync.Mutex
	calls []PendingCall
}

// SetPending records the call.
func (r *RecordingPendingSeam) SetPending(sid string, pos protocol.Position) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, PendingCall{Sid: sid, Pos: pos})
}

// EndPending records the call.
func (r *RecordingPendingSeam) EndPending(sid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, PendingCall{Sid: sid, End: true})
}

// Calls are the calls recorded so far, in order.
func (r *RecordingPendingSeam) Calls() []PendingCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// noHolds is the HoldPositions of a MarksLoopConfig that names none: it holds nothing.
type noHolds struct{}

func (noHolds) HoldPosition(string) (protocol.Position, bool) { return protocol.Position{}, false }

// MarksLoopConfig is the marks loop's configuration (Config.Marks), distinct from the marks store
// adapter's (store.MarksConfig).
type MarksLoopConfig struct {
	// Setting is ENVOY_FANOUT_MARKS: off, every mark is refused off and the start guard probes
	// nothing.
	Setting bool
	// OwnerLanes are the owner tokens ENVOY_FANOUT_OWNER_LANES lists: a mark of any other owner is
	// refused off, since that owner would get no restore wake.
	OwnerLanes []string
	// Holds is the session hold's positions; nil holds nothing.
	Holds HoldPositions
	// Pending is part (2)'s seam; nil records the calls in a RecordingPendingSeam.
	Pending PendingSeam
	// Bind, where set, takes each partition before its acquisition's first step, and the loop holds
	// and pends through what it answers in place of Holds and Pending: the service binds each
	// partition's own session hold and pending seam (Partition.HoldPosition, SetPending, EndPending)
	// and finds the partition of a session from what it took.
	Bind func(partition uint32, p *Partition) (HoldPositions, PendingSeam)
	// StoreHooks are the marks store adapter's test seams (store.MarksConfig.Hooks).
	StoreHooks store.MarkWriteHooks
	// RewakeInterval is the core's re-wake interval (protocol.Config.RewakeInterval), zero for the
	// spec's.
	RewakeInterval time.Duration
	// EndKeyKeep, EndedStreamAge and TombstoneKeep are the ends step's keeps: an end key's after
	// its answer and an (a) or (b) record's after the write that ended it, a (c) or (m) record's
	// after its end's write, and a tombstone's after its record's deletion; each zero for its
	// default (DefaultEndKeyKeep, DefaultEndedStreamAge, DefaultTombstoneKeep).
	EndKeyKeep, EndedStreamAge, TombstoneKeep time.Duration
	// EndReaderHooks are the end reader's test seams (store.EndReaderHooks).
	EndReaderHooks store.EndReaderHooks
	// MarksOnObject reads the stack's marks-on object, ENVOY_MARKS_ON_OBJECT's
	// (marksobject.New): nil is a failed read, as an empty setting is.
	MarksOnObject MarksObject
	// UnreadablePurgeAfter is how long partition 0 holds an unreadable identity record of
	// envoy_fanout or wake-key before it purges it, RestoredRecordWindow the restored-record window
	// and RepairReportPoll partition 0's poll of the partitions' repair counts; each zero for its
	// default (DefaultUnreadablePurgeAfter, topology.RestoredRecordWindow,
	// topology.RepairReportPoll).
	UnreadablePurgeAfter, RestoredRecordWindow, RepairReportPoll time.Duration
}

// MarkStore is the marks store adapter as the mark step reads and writes through it (store.Marks):
// MarksHooks.MarkStore wraps it for a test's fake answers.
type MarkStore interface {
	Record(ctx context.Context, sid string) (store.Record, error)
	Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error)
	PutRecordAgain(ctx context.Context, owner *store.Owner, w store.MarkWrite, expected uint64) (store.WriteResult, error)
	WriteBack(ctx context.Context, owner *store.Owner, sid string, copy []byte, last uint64) (uint64, error)
	EndKey(ctx context.Context, owner, sid string) (store.EndKeyRead, error)
	ReadFanoutKey(ctx context.Context, key string) (store.FanoutKey, error)
	Identity() store.MarksIdentity
	Opened() store.MarksIdentity
	EndBlock(ctx context.Context, seq uint64) ([]byte, error)
	ReadEndKeyAt(ctx context.Context, key string, seq uint64, streamID string) (store.EndKeyAt, error)
	DeleteEndKeyAt(ctx context.Context, d store.EndKeyDelete) error
	ListOwnAnswered(ctx context.Context, minSeq uint64) (bus.SubjectListing, error)
	ReadMarksKey(ctx context.Context, key string) (store.FanoutKey, error)
	RecordStoredAt(ctx context.Context, seq uint64) (time.Time, error)
	Delete(ctx context.Context, owner *store.Owner, d store.MarkDelete) error
	ReadEndKey(ctx context.Context, key string) store.EndKeyRead
	ListMarks(ctx context.Context, bucket, prefix string) (bus.SubjectListing, error)
	ListOwn(ctx context.Context, prefix string, minSeq uint64) (bus.SubjectListing, error)
	PutFence(ctx context.Context) (uint64, error)
	ReadRecordsUpTo(ctx context.Context, sids []string, upTo uint64) (map[string]store.Record, error)
	CreateHeld(ctx context.Context, sid string) (uint64, error)
	DeleteHeld(ctx context.Context, sid string, seq uint64) error
	DeleteRecordAt(ctx context.Context, sid string, seq uint64) error
}

// GateAnswer is what MarksGate.MarksOn answers: exactly one of On, Off and Held.
type GateAnswer interface{ isGateAnswer() }

// On is a mark that may apply.
type On struct{}

// Off is a mark refused off, for Reason.
type Off struct{ Reason string }

// Held is a mark that waits under a hold and gets no answer until it ends: the owner's retry of the
// same N decides it then. Full is a hold of the reconcile's gate whose last put was refused for room,
// under which a mark is refused full.
type Held struct{ Full bool }

func (On) isGateAnswer()   {}
func (Off) isGateAnswer()  {}
func (Held) isGateAnswer() {}

// The reasons of an Off.
const (
	offSetting    = "ENVOY_FANOUT_MARKS is off"
	offGuard      = "the start guard's probe has not answered"
	offUndeclared = "ENVOY_FANOUT_OWNER_LANES does not list the mark's owner"
	offNoBuckets  = "the mark stores do not exist"
)

// MarksGate answers whether a mark may apply: the setting is on, the start guard has had a valid
// reply to its probe, wake-key reads as fan-out's own, the mark stores open and the reconcile's gate
// is open (marks_restore.go: marks-reconciled names both stores' current identities and the
// generation reconcile-gen holds). Off answers the setting, the guard and, only in the branch before
// the buckets exist, their absence; every other case where the mark state cannot be read answers
// Held, a shut gate whose last put was refused for room Held{Full: true}.
type MarksGate struct {
	loop *marksLoop
}

// MarksOn answers the gate now; it reads the mark stores and wake-key past the setting and the
// guard, and waits for the reconcile's first read of the identities.
func (g MarksGate) MarksOn(ctx context.Context) GateAnswer {
	if off, refused := g.loop.offBeforeState(""); refused {
		return off
	}
	answer := g.loop.markState(ctx)
	g.loop.noteMarkState(answer)
	if answer != (On{}) {
		return answer
	}
	if g.loop.gateHeld(ctx) {
		return Held{Full: g.loop.restore.full.Load()}
	}
	return On{}
}

// MarksGate is the partition's marks gate.
func (p *Partition) MarksGate() MarksGate { return p.marks.gate }

// MarkView is session sid's view as the partition last set it, nil for an unmarked session: safe
// from any goroutine.
func (p *Partition) MarkView(sid string) protocol.MarkView { return p.marks.view(sid) }

// processKey is the key of an answer where wake-key does not read: 32 random bytes the process
// draws once, so no wake-key is created to key an answer.
var processKey = sync.OnceValue(func() []byte {
	key := make([]byte, native.WakeKeyBytes)
	_, _ = rand.Read(key)
	return key
})

// viewChange is one change of the core or of part (2) that the views hand-off carries to the
// partition's goroutine: set, the session's view to view (SetMarked); waiting, a context's oldest
// waiting copy; pending, SetPending of the session at that position, as a written-back view comes
// with; end, EndPending of the session.
type viewChange struct {
	sid     string
	set     bool
	view    protocol.MarkView
	key     protocol.ContextKey
	waiting protocol.OldestWaiting
	pending *protocol.Position
	end     bool
	// released is a release read's result (Partition.readReleased).
	released *releaseRead
	// heads asks for the session's contexts in the heads view, and retire queues an end's
	// retirement request that failed, for the next check of absence (marks_ends.go).
	heads  *headsRequest
	retire *protocol.Write
	// restore is a change of the reconcile (marks_restore.go).
	restore *restoreChange
	// endCWait is whether the session's end (c) waits on an authority read (marks_frontier.go).
	endCWait *bool
}

// storedCopy is a copy the partition stored since its activation: its source and its mailbox
// sequence.
type storedCopy struct {
	source  protocol.Position
	mailbox uint64
}

// answerWait is a mark's answer waiting for the partition: until the partition has settled the
// mark's source, so every copy below it is stored, and the session hold holds no source of the
// session below it.
type answerWait struct {
	sid   string
	p     protocol.Position
	ready chan struct{}
}

// marksLoop is a partition's mark state: its marks store adapter, the session hold's positions,
// part (2)'s seam, the start guard, the views hand-off with the views it last set, the copies the
// partition stored since its activation, each in-flight mark's job, each mark waiting on its
// session's own put and each answer waiting for the partition.
type marksLoop struct {
	p          *Partition
	configured bool
	cfg        MarksLoopConfig
	holds      HoldPositions
	pending    PendingSeam
	guard      *store.StartGuard
	gate       MarksGate
	// deferred are the marks that wait on their session's own put, in source order by session
	// (stepDeferred); only the partition's goroutine reads or writes them.
	deferred map[string][]deferredMark

	mu sync.Mutex
	// store is the marks store adapter, nil until it opens; fanout is envoy_fanout's identity, ""
	// until read.
	store  MarkStore
	fanout string
	// views are the views the partition set on its core, which MarkPending reads from any
	// goroutine; changes is the hand-off's queue.
	views   map[string]protocol.MarkView
	changes []viewChange
	copies  map[protocol.ContextKey][]storedCopy
	jobs    map[string]*markJob
	waits   []*answerWait
	// decoded are the verified decodes of contexts whose heads view held none, by session and
	// context id; fence is the no-head listing's fence of envoy_context_records.
	decoded map[protocol.ContextKey]native.ContextAuthority
	fence   native.MarkPosition
	// loaded is whether the activation has set the views from the partition's copies; ageRead
	// whether the oldest waiting reads after the handled replay are done, and ageReading whether
	// they are under way.
	loaded     bool
	ageRead    bool
	ageReading atomic.Bool
	// ends is the ends step's state (marks_ends.go).
	ends endsState
	// ages is the core's last reading of the marked sessions' copy ages (marks_stats.go).
	ages copyAgesReading
	// zero is partition 0's tasks' state and every partition's repair report (marks_zero.go).
	zero zeroState
	// restore is the reconcile's state and reconcileHolds its holds (marks_restore.go).
	restore        reconcileState
	reconcileHolds map[ReconcileHold]bool
	// retires are retire's ends (m) by session, each started by RetireEnd (marks_moveback.go).
	retires map[string]*retireJob
	// frontier is the partition's ends frontier (marks_frontier.go).
	frontier frontierState
	// standing is the standing marks of views, published at each change of one (marks_stats.go).
	standing atomic.Pointer[[]StandingMark]
	// heldWakes are the mark wakes held while wake-key does not read (marks_wakes.go).
	heldWakes heldWakes
}

// newMarksLoop is p's marks loop of cfg, nil for a partition with no marks configuration, which
// refuses every mark off.
func newMarksLoop(p *Partition, cfg *MarksLoopConfig) *marksLoop {
	l := &marksLoop{
		p: p, holds: noHolds{}, pending: &RecordingPendingSeam{},
		views: map[string]protocol.MarkView{}, copies: map[protocol.ContextKey][]storedCopy{}, jobs: map[string]*markJob{},
		decoded: map[protocol.ContextKey]native.ContextAuthority{}, deferred: map[string][]deferredMark{},
	}
	l.gate = MarksGate{loop: l}
	if cfg != nil {
		l.configured, l.cfg = true, *cfg
		if cfg.Holds != nil {
			l.holds = cfg.Holds
		}
		if cfg.Pending != nil {
			l.pending = cfg.Pending
		}
		if cfg.Bind != nil {
			l.holds, l.pending = cfg.Bind(p.partition, p)
		}
	}
	l.guard = store.NewStartGuard(p.client, l.cfg.Setting, p.clock, p.log)
	return l
}

// start runs the start guard beside the partition's steps until the partition halts.
func (l *marksLoop) start() {
	l.p.runs.Go(func() { l.guard.Run(l.p.running) })
}

// offBeforeState is the answer that reads no mark state: off where the setting is off, the start
// guard has not answered, or owner, where not empty, is not in OwnerLanes.
func (l *marksLoop) offBeforeState(owner string) (Off, bool) {
	switch {
	case !l.cfg.Setting:
		return Off{Reason: offSetting}, true
	case !l.guard.Answered():
		return Off{Reason: offGuard}, true
	case owner != "" && !slices.Contains(l.cfg.OwnerLanes, owner):
		return Off{Reason: offUndeclared}, true
	}
	return Off{}, false
}

// awaitsProbe reports whether off is the start guard's while its first probe has no result yet: the
// mark step hands such a mark to its job, which waits for that result before the gate decides, so
// a mark an activation replays before its guard has probed is answered from its record, never
// refused off for a probe not yet sent.
func (l *marksLoop) awaitsProbe(off Off) bool {
	if off.Reason != offGuard {
		return false
	}
	select {
	case <-l.guard.Probed():
		return false
	default:
		return true
	}
}

// markStore is the partition's marks store adapter, opened on the replica's pinned connection
// where it is not yet, and wrapped by MarksHooks.MarkStore.
func (l *marksLoop) markStore(ctx context.Context) (MarkStore, error) {
	l.mu.Lock()
	s := l.store
	l.mu.Unlock()
	if s != nil {
		return s, nil
	}
	p := l.p
	opened, err := store.OpenMarks(ctx, p.cfg.Pinned, store.MarksConfig{
		Partition: p.partition, Partitions: p.cfg.Partitions, Clock: p.cfg.Clock, Logger: p.log, Unreadable: p.cfg.Unreadable, Hooks: l.cfg.StoreHooks,
	})
	if err != nil {
		return nil, err
	}
	s = opened
	if wrap := p.cfg.MarksHooks.MarkStore; wrap != nil {
		s = wrap(p.partition, s)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.store == nil {
		l.store = s
	}
	return l.store, nil
}

// wakeKey is wake-key's random bytes, read at envoy_fanout's leader.
func (l *marksLoop) wakeKey(ctx context.Context, s MarkStore) ([]byte, error) {
	read, err := s.ReadFanoutKey(ctx, native.WakeKeyKey)
	if err != nil {
		return nil, err
	}
	if !read.Found {
		return nil, fmt.Errorf("scan: envoy_fanout holds no %s", native.WakeKeyKey)
	}
	value, err := native.DecodeWakeKeyValue(read.Value)
	if err != nil {
		return nil, err
	}
	return value.Key[:], nil
}

// term is the term a record written now carries: the owner key's counter with envoy_fanout's
// identity, read at its leader once.
func (l *marksLoop) term(ctx context.Context) (native.MarkTerm, error) {
	l.mu.Lock()
	fanout := l.fanout
	l.mu.Unlock()
	if fanout == "" {
		status, err := l.p.client.StreamStatus(ctx, fanoutStateStream, "")
		if err != nil {
			return native.MarkTerm{}, err
		}
		if status.ID == "" {
			return native.MarkTerm{}, fmt.Errorf("scan: envoy_fanout's stream carries no identity (%s)", bus.StreamIDMetadataKey)
		}
		fanout = status.ID
		l.mu.Lock()
		l.fanout = fanout
		l.mu.Unlock()
	}
	return native.MarkTerm{Counter: l.p.owner.Term(), StreamID: fanout}, nil
}

// post puts changes on the views hand-off.
func (l *marksLoop) post(changes ...viewChange) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.changes = append(l.changes, changes...)
}

// MarkPending is session sid's pending view's write as the partition last set it, NotPending where
// none holds it, and ReconcileUnsettled where the reconcile has not settled the session: safe from
// any goroutine.
func (p *Partition) MarkPending(sid string) marks.Pending {
	l := p.marks
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsettledLocked(sid) {
		return marks.ReconcileUnsettled{}
	}
	if v, ok := l.views[sid].(protocol.PendingView); ok {
		return v.Kind
	}
	return marks.NotPending{}
}

// BatchBoundReached is the pending seam's call at the batch bound, from any goroutine: the
// in-flight mark of session sid is settled with no answer, and the session stays pending until its
// put settles, when EndPending comes.
func (p *Partition) BatchBoundReached(sid string) {
	l := p.marks
	l.mu.Lock()
	job := l.jobs[sid]
	l.mu.Unlock()
	if job != nil {
		job.bound.Store(true)
	}
}

// serveMarks serves the views hand-off on the partition's goroutine: each change of the core goes
// on the current core and in the views MarkPending reads, under the loop's mutex, and each
// EndPending goes to part (2); then each mark that waited on an own put now settled is taken
// (stepDeferred), and each answer the partition no longer holds back is let go.
func (p *Partition) serveMarks() {
	l := p.marks
	if hold := p.cfg.MarksHooks.HoldViews; hold != nil {
		hold(p.partition)
	}
	l.mu.Lock()
	changes := l.changes
	l.changes = nil
	var seam []PendingCall
	for _, c := range changes {
		switch {
		case c.set:
			if err := p.core.SetMarked(c.sid, c.view); err != nil {
				p.log.Error("a mark's outcome names a view the core refuses; the session keeps its view", "session", c.sid, "error", err)
			} else {
				l.setView(c.sid, c.view)
				l.viewSettled(c.sid)
			}
		case c.waiting != nil:
			p.core.OldestWaiting(c.key, c.waiting)
		case c.released != nil:
			p.grantRelease(c)
		case c.heads != nil:
			c.heads.answer(p.core.State())
		case c.retire != nil:
			p.retirements = append(p.retirements, *c.retire)
		}
		if c.restore != nil {
			seam = append(seam, p.serveRestore(c.sid, c.restore)...)
		}
		if c.pending != nil {
			seam = append(seam, PendingCall{Sid: c.sid, Pos: *c.pending})
		}
		if c.end {
			seam = append(seam, PendingCall{Sid: c.sid, End: true})
		}
		if c.endCWait != nil {
			l.serveEndCWait(c.sid, *c.endCWait)
		}
	}
	waits := l.waits[:0]
	var ready []*answerWait
	for _, w := range l.waits {
		if p.answerable(w) {
			ready = append(ready, w)
		} else {
			waits = append(waits, w)
		}
	}
	l.waits = waits
	l.mu.Unlock()
	for _, call := range seam {
		if call.End {
			l.pending.EndPending(call.Sid)
		} else {
			l.pending.SetPending(call.Sid, call.Pos)
		}
	}
	p.stepDeferred()
	for _, w := range ready {
		close(w.ready)
	}
}

// setView keeps v as sid's view, and publishes the standing marks again where it changes sid's;
// l.mu is held.
func (l *marksLoop) setView(sid string, v protocol.MarkView) {
	{
		kind := ""
		if pv, ok := v.(protocol.PendingView); ok {
			kind = fmt.Sprintf("%T", pv.Kind)
		}
		_, f1, n1, _ := runtime.Caller(1)
		_, f2, n2, _ := runtime.Caller(2)
		l.p.log.Warn("PROBE setView", "sid", sid, "view", fmt.Sprintf("%T", v), "kind", kind, "at", fmt.Sprintf("%s:%d<%s:%d", filepath.Base(f1), n1, filepath.Base(f2), n2))
	}
	l.noteView(sid, v)
	before, wasStanding := standingRecord(l.views[sid])
	if v == nil {
		delete(l.views, sid)
	} else {
		l.views[sid] = v
	}
	if after, standing := standingRecord(v); standing != wasStanding || !after.MarkedAt.Equal(before.MarkedAt) {
		l.publishStanding()
	}
}

// answerable reports whether w's answer may go: the partition has settled the mark's source, and
// the session hold holds no source of the session below it.
func (p *Partition) answerable(w *answerWait) bool {
	if w.p.StreamID == p.identity && p.settled < w.p.Seq {
		return false
	}
	held, ok := p.marks.holds.HoldPosition(w.sid)
	return !ok || held.StreamID != w.p.StreamID || held.Seq >= w.p.Seq
}

// awaitAnswerable waits until the partition lets sid's answer at p go (answerable), or ctx ends.
func (l *marksLoop) awaitAnswerable(ctx context.Context, sid string, p protocol.Position) error {
	w := &answerWait{sid: sid, p: p, ready: make(chan struct{})}
	l.mu.Lock()
	l.waits = append(l.waits, w)
	l.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// noteCopy keeps a copy of src the partition stored in key's mailbox at mailbox.
func (l *marksLoop) noteCopy(key protocol.ContextKey, src protocol.Position, mailbox uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.copies[key] = append(l.copies[key], storedCopy{source: src, mailbox: mailbox})
}

// pruneCopies drops each kept copy below the last one of its context at or below through, which a
// committed checkpoint passed: a mark decided later lies above it, or is a replay, whose answer reads
// its mailbox again.
func (l *marksLoop) pruneCopies(through uint64) {
	if keep := l.p.cfg.MarksHooks.KeepCopies; keep != nil && keep(l.p.partition) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, copies := range l.copies {
		i := 0
		for i+1 < len(copies) && copies[i+1].source.Seq <= through {
			i++
		}
		if i > 0 {
			l.copies[key] = slices.Clone(copies[i:])
		}
	}
}

// ownCopyBelow is the mailbox sequence of the last copy the partition stored in key's mailbox since
// its activation whose source is below p, false for none.
func (l *marksLoop) ownCopyBelow(key protocol.ContextKey, p protocol.Position) (uint64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	copies := l.copies[key]
	for i := len(copies) - 1; i >= 0; i-- {
		if c := copies[i]; c.source.StreamID == p.StreamID && c.source.Seq < p.Seq {
			return c.mailbox, true
		}
	}
	return 0, false
}

// loadViews sets each marked view of the partition's sessions on core from their copies in
// envoy_fanout (markcopy.<sid>), then MarksLoaded, so its contexts may owe absence retirements: at
// the activation, before the rebuild decides any source. A read that fails loads nothing, and
// CheckAbsence loads again; until then no context owes an absence retirement.
func (l *marksLoop) loadViews(ctx context.Context) {
	if !l.configured || l.loaded {
		return
	}
	p := l.p
	views, err := l.readViews(ctx)
	if err != nil {
		p.log.Warn("the owner could not read its marked sessions' copies; no context owes an absence retirement until it reads them", "error", err)
		return
	}
	l.mu.Lock()
	for sid, v := range views {
		if err := p.core.SetMarked(sid, v); err != nil {
			p.log.Error("a marked session's copy names a view the core refuses; the session is held unmarked", "session", sid, "error", err)
			continue
		}
		l.setView(sid, v)
	}
	l.loaded = true
	l.mu.Unlock()
	p.core.MarksLoaded(p.clock.Now())
}

// readViews reads the view of each of the partition's sessions whose copy envoy_fanout holds, at
// its leader on the partition's connection, so it reads no mark store whatever the setting: a
// record's copy is its record's view, a copy that holds pending a written-back pending view
// (copyView), and a tombstone none. A copy that is listed and cannot be read, or does not decode,
// is left to the reconcile, which holds its session.
func (l *marksLoop) readViews(ctx context.Context) (map[string]protocol.MarkView, error) {
	p := l.p
	prefix := "$KV." + topology.FanoutStateBucket + "." + native.MarkCopyKeyPrefix
	listing, err := p.client.ListOwnKeys(ctx, fanoutStateStream, prefix+">", p.owner.Revision())
	if err != nil {
		return nil, err
	}
	views := map[string]protocol.MarkView{}
	for subject := range listing.Subjects {
		sid := strings.TrimPrefix(subject, prefix)
		if native.FanoutPartition(sid, p.cfg.Partitions) != p.partition {
			continue
		}
		msg, found, err := store.ReadLast(ctx, p.client, p.log, p.cfg.Unreadable, fanoutStateStream, subject, native.MarkCopyKeyPrefix+sid)
		switch {
		case errors.Is(err, store.ErrKeyUnavailable):
			continue
		case err != nil:
			return nil, err
		}
		if !found || nats.Header(msg.Header).Get(kvOperationHeader) != "" {
			continue
		}
		c, err := native.DecodeMarkCopy(msg.Data)
		if err != nil {
			p.log.Warn("a marked session's copy does not decode; the reconcile settles it", "session", sid, "error", err)
			continue
		}
		if v := copyView(c); v != nil {
			views[sid] = v
		}
	}
	return views, nil
}

// fanoutStateStream is envoy_fanout's stream.
const fanoutStateStream = "KV_" + topology.FanoutStateBucket

// kvOperationHeader is the header of a key-value delete or purge marker.
const kvOperationHeader = "KV-Operation"

// recordView is rec's view: Standing, Ended, or nil for none.
func recordView(rec *native.MarkRecord) protocol.SettledView {
	switch {
	case rec == nil:
		return nil
	case rec.Ended != nil:
		return protocol.Ended{Record: *rec}
	}
	return protocol.Standing{Record: *rec}
}

// restoreViews sets each view the partition last set on core, a core built in place of the one it
// set them on, then MarksLoaded: a recovery in place keeps every marked session.
func (l *marksLoop) restoreViews(core *protocol.Partition) {
	if !l.configured {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for sid, v := range l.views {
		if err := core.SetMarked(sid, v); err != nil {
			l.p.log.Error("a marked view the recovery sets again is refused by the new core", "session", sid, "error", err)
		}
	}
	if l.loaded {
		core.MarksLoaded(l.p.clock.Now())
	}
	l.ageRead = false
}

// markedSessions are the sessions the partition holds a view of.
func (l *marksLoop) markedSessions() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.views))
	for sid := range l.views {
		out = append(out, sid)
	}
	slices.Sort(out)
	return out
}

// view is sid's view as the partition last set it.
func (l *marksLoop) view(sid string) protocol.MarkView {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.views[sid]
}
