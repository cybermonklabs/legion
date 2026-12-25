package protocol

import (
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire"
)

// Absence: each registered context's clock counts the stream time its session has had no presence
// while an owner is active, from the newest presence record the owner read or the context's
// head's stored time, and only once the owner has read the presence bucket to its tail in its
// activation. A new activation starts each clock again from its first tick, so an owner outage
// pauses it. At the bound (Config.AbsenceBound, AbsenceLimit by default) the context owes its
// owner's retirement request, naming the head key's revision the owner read: the catch-up service
// commits the retirement only while the head key still holds that revision, and the core decides no
// retirement itself.
//
// A marked session's mark view decides whether its contexts owe it: a pending view holds every
// one; beside a standing mark a context past the bound is read (WriteReadReleased) and retires
// only once released (Release); every context of an ended record counts from the later of the
// end's application and the session's last presence (marks.AbsenceFrom).

// Presence takes a presence record of session sid, stored at at, which the owner read.
func (p *Partition) Presence(sid string, at time.Time) {
	if !p.sessionPartition(sid) {
		return
	}
	if prev, ok := p.state.Presence[sid]; ok && !at.After(prev) {
		return
	}
	p.state.Presence[sid] = at
	for _, key := range p.sessionContexts(sid) {
		st := p.state.Contexts[key]
		if st.Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mark, counting := p.marks[key]
		switch {
		case counting && mark.After(at):
			// The clock had counted past the presence: the session has been absent only since it.
			st.Absence = min(st.Absence, mark.Sub(at))
		case counting:
			st.Absence = 0
			p.marks[key] = at
		default:
			st.Absence = 0
		}
		delete(p.owed, key)
		p.state.Contexts[key] = st
	}
}

// PresenceTailRead records that the owner has read the presence bucket to its tail in this
// activation, so the absence clocks may count.
func (p *Partition) PresenceTailRead() {
	p.tailRead = true
}

// Tick advances each registered context's absence clock to now on the active-owner stream-time
// clock, and answers the retirement requests the contexts absent for the bound owe: one for
// each revision of the context's head key the owner read, the release reads of the held contexts
// beside a standing mark, and the marked sessions' re-wakes and lapse wakes. Before the presence
// tail is read, a tick counts nothing and moves each clock's mark to now.
func (p *Partition) Tick(now time.Time) []Write {
	p.now = now
	var out []Write
	for _, key := range p.order {
		st := p.state.Contexts[key]
		if st.Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mark, counting := p.marks[key]
		if !p.tailRead || !counting {
			p.marks[key] = now
			continue
		}
		if now.After(mark) {
			st.Absence += now.Sub(mark)
			p.marks[key] = now
		}
		p.state.Contexts[key] = st
		switch p.absenceDue(key, st, now) {
		case absenceRetires:
			if named, owed := p.owed[key]; !owed || named != st.Revision {
				p.owed[key] = st.Revision
				out = append(out, Write{Kind: WriteRetirement, Session: key.Session, Context: key.Context, Revision: st.Revision, Origin: OriginAbsence})
			}
		case absenceReadsRelease:
			if at, read := p.releaseRead[key]; !read || now.Sub(at) >= p.rewake() {
				p.releaseRead[key] = now
				out = append(out, Write{Kind: WriteReadReleased, Session: key.Session, Context: key.Context, Revision: st.Revision})
			}
		}
	}
	return append(out, p.markWakes(now)...)
}

// absenceDecision is what a registered context's absence owes at a tick.
type absenceDecision int

const (
	absenceOwesNothing absenceDecision = iota
	absenceRetires
	absenceReadsRelease
)

// absenceDue is what key's absence, st's clock, owes at now under its session's mark view: nothing
// before the activation's views load (Config.Marks) or while the view is pending; a release read
// past the bound beside a standing mark until a release, then the retirement once the bound has
// passed since the release's start; and otherwise the retirement once the bound has passed, for an
// ended record counted since its end.
func (p *Partition) absenceDue(key ContextKey, st ContextState, now time.Time) absenceDecision {
	if p.cfg.Marks && !p.marksLoaded {
		return absenceOwesNothing
	}
	absence := st.Absence
	switch v := p.views[key.Session].(type) {
	case PendingView:
		return absenceOwesNothing
	case Ended:
		absence = p.absenceSince(key.Session, absence, v.Record.Ended.At, now)
	case Standing:
		from, released := p.released[key]
		if !released {
			if absence >= p.absenceBound() {
				return absenceReadsRelease
			}
			return absenceOwesNothing
		}
		absence = p.absenceSince(key.Session, absence, from, now)
	}
	if absence >= p.absenceBound() {
		return absenceRetires
	}
	return absenceOwesNothing
}

// absenceSince is a released context's absence at now: its clock, counted no further back than
// the later of from and its session's last presence.
func (p *Partition) absenceSince(sid string, clock time.Duration, from, now time.Time) time.Duration {
	return min(clock, now.Sub(marks.AbsenceFrom(from, p.state.Presence[sid])))
}

// AbsenceRetirementOwed reports whether the absence retirement of key naming revision is still
// owed as of the last tick: key is registered at revision, its absence has passed the bound from
// its count start, and for a session with a standing mark its release still stands under the
// current view. The owner asks it before it sends a queued absence request again.
func (p *Partition) AbsenceRetirementOwed(key ContextKey, revision uint64) bool {
	st, ok := p.state.Contexts[key]
	if !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Revision != revision {
		return false
	}
	return p.absenceDue(key, st, p.now) == absenceRetires
}

// rewake is the core's re-wake interval.
func (p *Partition) rewake() time.Duration {
	if p.cfg.RewakeInterval > 0 {
		return p.cfg.RewakeInterval
	}
	return RewakeInterval
}

// absenceBound is the absence after which a context owes its retirement request.
func (p *Partition) absenceBound() time.Duration {
	if p.cfg.AbsenceBound > 0 {
		return p.cfg.AbsenceBound
	}
	return AbsenceLimit
}

// RetirementOwed reports whether session sid's context cid still owes the retirement request
// naming revision that a tick answered: the core holds the context registered at that revision,
// and no presence of the session came since the request came due. A request no longer owed is
// sent no more.
func (p *Partition) RetirementOwed(sid, cid string, revision uint64) bool {
	key := ContextKey{Session: sid, Context: cid}
	st, ok := p.state.Contexts[key]
	named, owed := p.owed[key]
	return ok && st.Status == listenerwire.FanoutContextStatusRegistered && st.Revision == revision && owed && named == revision
}
