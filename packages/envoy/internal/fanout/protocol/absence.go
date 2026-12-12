package protocol

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// Absence: each registered context's clock counts the stream time its session has had no presence
// while an owner is active, from the newest presence record the owner read or the context's record's
// stored time, and only once the owner has read the presence bucket to its tail in its activation.
// A new activation starts each clock again from its first tick, so an owner outage pauses it. At
// AbsenceLimit the context owes its owner's fenced retirement request, naming the newest record of
// the context's subject, which takes effect only when that record still comes just before it.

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
// clock, and answers the retirement requests the contexts absent for AbsenceLimit owe: one for each
// record of the context's subject they name. Before the presence tail is read, a tick counts
// nothing and moves each clock's mark to now.
func (p *Partition) Tick(now time.Time) []Write {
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
		if named, owed := p.owed[key]; st.Absence >= AbsenceLimit && (!owed || named != st.LastSeq) {
			p.owed[key] = st.LastSeq
			out = append(out, Write{Kind: WriteRetirement, Session: key.Session, Context: key.Context, NamedSeq: st.LastSeq})
		}
		p.state.Contexts[key] = st
	}
	return out
}
