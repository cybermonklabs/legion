package protocol

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A marked session's wakes and the age of its oldest unhandled copy. The core keeps, for each
// registered context of a session with a standing or pending mark, the oldest copy a read of
// ENVOY_MAILBOXES found above the context's handled position (OldestWaiting) and the copies it
// decides since. A decided copy's mailbox sequence is not the core's to know: it counts as handled
// once a handled position passes every mailbox position the core knew for its context when it was
// decided, so a handled position that lags only keeps it counted as unhandled.

// OldestWaiting is what a read of ENVOY_MAILBOXES found above a context's handled position: the
// first data copy (WaitingCopy), or none up to the read's tail (NoneWaiting).
type OldestWaiting interface{ isOldestWaiting() }

// WaitingCopy is a waiting copy's mailbox sequence and stored time.
type WaitingCopy struct {
	Seq      uint64
	StoredAt time.Time
}

// NoneWaiting is a context with no data copy above its handled position.
type NoneWaiting struct{}

func (WaitingCopy) isOldestWaiting() {}
func (NoneWaiting) isOldestWaiting() {}

// CopyAge is a marked session's oldest unhandled copy at a time: while its age read after the
// activation lacks an input, Pending, with Age counted from the activation; otherwise the age of
// its oldest waiting copy where one waits (Waiting), and 0 where none does.
type CopyAge struct {
	Session string
	Age     time.Duration
	Pending bool
	Waiting bool
}

// sessionAge is a marked session's copy age: whether its activation's age read is still pending,
// from the activation's time, each context's copies, and when its last mark wake was decided, zero
// for none in this activation.
type sessionAge struct {
	pending  bool
	from     time.Time
	contexts map[string]*contextAge
	lastWake time.Time
}

// contextAge is one context's handled position, whether a read gave it and the oldest waiting copy
// each, the oldest copy a read found (read), and the copies decided since that are not yet counted
// handled (decided): one for each mailbox position they lie above, the earliest of each.
type contextAge struct {
	handled                  uint64
	handledRead, waitingRead bool
	read                     *copyAt
	decided                  []decidedCopy
}

// copyAt is a copy's sequence and stored time.
type copyAt struct {
	seq uint64
	at  time.Time
}

// decidedCopy is a copy the core decided, at its source's sequence, which lies above the mailbox
// position above; known is false until the context's first handled position gives it one.
type decidedCopy struct {
	copyAt
	above uint64
	known bool
}

// HandledPosition gives key, a context of a marked session, its handled mailbox sequence, 0 where
// its position names another ENVOY_MAILBOXES than the current one: the waiting copy it reaches and
// every decided copy it passes count as handled.
func (p *Partition) HandledPosition(key ContextKey, mailboxSeq uint64) {
	c := p.contextAge(key)
	if c == nil {
		return
	}
	if c.read != nil && mailboxSeq >= c.read.seq {
		c.read = nil
	}
	for i := range c.decided {
		if !c.decided[i].known {
			c.decided[i].above, c.decided[i].known = mailboxSeq, true
		}
	}
	c.decided = slices.DeleteFunc(c.decided, func(d decidedCopy) bool { return mailboxSeq > d.above })
	c.handled, c.handledRead = mailboxSeq, true
}

// OldestWaiting gives key, a context of a marked session, what the read of ENVOY_MAILBOXES above
// its handled position found.
func (p *Partition) OldestWaiting(key ContextKey, w OldestWaiting) {
	c := p.contextAge(key)
	if c == nil {
		return
	}
	c.waitingRead = true
	switch w := w.(type) {
	case WaitingCopy:
		c.read = &copyAt{seq: w.Seq, at: w.StoredAt}
		if c.handledRead && c.handled >= w.Seq {
			c.read = nil
		}
	case NoneWaiting:
		c.read = nil
	}
}

// CopyAges is each marked session's CopyAge at now, in session order.
func (p *Partition) CopyAges(now time.Time) []CopyAge {
	out := make([]CopyAge, 0, len(p.ages))
	for _, sid := range slices.Sorted(maps.Keys(p.ages)) {
		if !p.ageSettled(sid) {
			out = append(out, CopyAge{Session: sid, Age: now.Sub(p.ages[sid].from), Pending: true})
			continue
		}
		age := CopyAge{Session: sid}
		if c, ok := p.oldestCopy(sid); ok {
			age.Age, age.Waiting = max(now.Sub(c.at), 0), true
		}
		out = append(out, age)
	}
	return out
}

// contextAge is key's copy age, nil where its session is not marked.
func (p *Partition) contextAge(key ContextKey) *contextAge {
	age := p.ages[key.Session]
	if age == nil {
		return nil
	}
	c := age.contexts[key.Context]
	if c == nil {
		c = &contextAge{}
		age.contexts[key.Context] = c
	}
	return c
}

// ageSettled reports whether sid's age read has every input: each registered context of the
// session has its handled position and its oldest waiting copy.
func (p *Partition) ageSettled(sid string) bool {
	age := p.ages[sid]
	if !age.pending {
		return true
	}
	for _, key := range p.registeredContexts(sid) {
		if c := age.contexts[key.Context]; c == nil || !c.handledRead || !c.waitingRead {
			return false
		}
	}
	age.pending = false
	return true
}

// registeredContexts are sid's registered contexts, in ascending order.
func (p *Partition) registeredContexts(sid string) []ContextKey {
	var out []ContextKey
	for _, key := range p.sessionContexts(sid) {
		if p.state.Contexts[key].Status == listenerwire.FanoutContextStatusRegistered {
			out = append(out, key)
		}
	}
	return out
}

// oldestCopy is the oldest copy waiting at any of sid's registered contexts.
func (p *Partition) oldestCopy(sid string) (copyAt, bool) {
	var oldest copyAt
	found := false
	for _, key := range p.registeredContexts(sid) {
		c := p.ages[sid].contexts[key.Context]
		if c == nil {
			continue
		}
		var candidates []copyAt
		if c.read != nil {
			candidates = append(candidates, *c.read)
		}
		if len(c.decided) > 0 {
			candidates = append(candidates, c.decided[0].copyAt)
		}
		for _, candidate := range candidates {
			if !found || candidate.at.Before(oldest.at) {
				oldest, found = candidate, true
			}
		}
	}
	return oldest, found
}

// markCopied records a copy of src the core decided for key, a context of a marked session.
func (p *Partition) markCopied(key ContextKey, src Source) {
	c := p.contextAge(key)
	d := decidedCopy{copyAt: copyAt{seq: src.Seq, at: src.StoredAt}}
	if c.handledRead {
		d.above, d.known = c.handled, true
		if c.read != nil {
			d.above = max(d.above, c.read.seq)
		}
	}
	if n := len(c.decided); n > 0 && c.decided[n-1].known == d.known && c.decided[n-1].above == d.above {
		return
	}
	c.decided = append(c.decided, d)
}

// copyWakes records each copy of writes for a marked session and owes one copy wake of each such
// session, decided at at.
func (p *Partition) copyWakes(writes []Write, src func(Write) Source, at time.Time) []Write {
	var woken []string
	for _, w := range writes {
		if w.Kind != WriteCopy || p.ages[w.Session] == nil {
			continue
		}
		p.markCopied(ContextKey{Session: w.Session, Context: w.Context}, src(w))
		if !slices.Contains(woken, w.Session) {
			woken = append(woken, w.Session)
		}
	}
	var out []Write
	for _, sid := range woken {
		if c, ok := p.oldestCopy(sid); ok {
			p.ages[sid].lastWake = at
			out = append(out, p.markWake(sid, c, WakeCopy))
		}
	}
	return out
}

// markWakes are the re-wakes and lapse wakes a tick at now owes: for each marked session with a
// copy waiting, a lapse wake where its presence lapsed since the last tick, otherwise a re-wake
// where no mark wake was decided in the last re-wake interval.
func (p *Partition) markWakes(now time.Time) []Write {
	lapsed := p.presenceLapses(now)
	var out []Write
	for _, sid := range slices.Sorted(maps.Keys(p.ages)) {
		c, ok := p.oldestCopy(sid)
		if !ok {
			continue
		}
		age := p.ages[sid]
		kind := WakeRewake
		switch {
		case lapsed[sid]:
			kind = WakeLapse
		case !age.lastWake.IsZero() && now.Sub(age.lastWake) < p.rewake():
			continue
		}
		age.lastWake = now
		out = append(out, p.markWake(sid, c, kind))
	}
	return out
}

// markWake is the mark wake of kind of sid, a session with a standing or pending mark, for its
// oldest waiting copy c.
func (p *Partition) markWake(sid string, c copyAt, kind WakeKind) Write {
	var owner, lane string
	var at Position
	switch v := p.views[sid].(type) {
	case Standing:
		owner, lane, at = v.Record.Owner, v.Record.Lane, Position{StreamID: v.Record.Source.StreamID, Seq: v.Record.Source.Seq}
	case PendingView:
		owner, lane, at = v.Owner, native.OwnerWakePrefix+v.Owner, v.P
		if wb, ok := v.Kind.(marks.PendingWrittenBack); ok {
			owner, lane, at = wb.Mark.Owner, wb.Mark.Lane, Position{StreamID: wb.Mark.Source.StreamID, Seq: wb.Mark.Source.Seq}
		}
	}
	return markWakeWrite(sid, at, MarkWake{Owner: owner, Lane: lane, OldestSeq: c.seq, OldestAt: c.at, PresenceRev: p.presence.puts[sid], WakeKind: kind})
}

// markWakeWrite is the WriteMarkWake of sid for the mark at p, carrying w: the one constructor of a
// mark wake, so none goes without its payload.
func markWakeWrite(sid string, p Position, w MarkWake) Write {
	return Write{Kind: WriteMarkWake, Session: sid, Source: p, MarkWake: &w}
}
