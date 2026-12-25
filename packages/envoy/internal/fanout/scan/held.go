package scan

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
)

// HeldSession is one session an owner holds, as the owner publishes it for the hold gauges at the
// end of each turn (Partition.HeldSessions): the session; HoldAt, when its hold began, the earliest
// hold_at its contexts' hold positions carry, which a new owner recovers from the stored values;
// Source, its hold position, the lowest held source of its contexts; and SourceStoredAt, the
// stored time of the ENVOY_NOTIFICATIONS source Source names, zero until the owner has read it.
// The owner reads that time each time the hold position moves, so once retention has passed the
// held source and the drain's retention gap has moved the position to the stream's first retained
// source, it is that source's; a position read only after retention passed it, as a new owner's
// recovered one can be, reads the first retained source's, and a position of another identity of
// the stream the stream's first source's. Present is whether the session has presence at the
// time Arm.HeldSessions was asked for (store.PresenceReader.Present); an owner publishes none.
type HeldSession struct {
	SID            string
	HoldAt         time.Time
	Source         protocol.Position
	SourceStoredAt time.Time
	Present        bool
}

type heldTime struct {
	source protocol.Position
	at     time.Time
	readAt time.Time
}

// HeldSessions are the sessions the owner held at the end of its last turn, in session order: those
// whose hold stands, its last cause ended or not, until its drain has caught up. It is safe from
// any goroutine, and answers none before the owner's first turn. The slice is the published one,
// which no caller changes.
func (p *Partition) HeldSessions() []HeldSession {
	if held := p.heldView.Load(); held != nil {
		return *held
	}
	return nil
}

func (p *Partition) publishHolds(ctx context.Context) {
	published := p.HeldSessions()
	if len(p.holds) == 0 && len(published) == 0 {
		return
	}
	held := p.heldScratch[:0]
	for sid, h := range p.holds {
		if h.caughtUp {
			continue
		}
		source, at, ok := heldFrom(h)
		if !ok {
			continue
		}
		held = append(held, HeldSession{SID: sid, HoldAt: at, Source: source, SourceStoredAt: p.heldSourceTime(ctx, sid, source)})
	}
	slices.SortFunc(held, func(a, b HeldSession) int { return cmp.Compare(a.SID, b.SID) })
	p.heldScratch = held
	for sid := range p.heldTimes {
		if h, ok := p.holds[sid]; !ok || h.caughtUp {
			delete(p.heldTimes, sid)
		}
	}
	if slices.Equal(held, published) {
		return
	}
	view := slices.Clone(held)
	p.heldView.Store(&view)
}

func heldFrom(h *sessionHold) (protocol.Position, time.Time, bool) {
	var low protocol.Position
	var at time.Time
	found := false
	for _, m := range h.marks {
		if !found || m.position.Seq < low.Seq || m.position.Seq == low.Seq && m.position.StreamID < low.StreamID {
			low = m.position
		}
		if !found || m.at.Before(at) {
			at = m.at
		}
		found = true
	}
	return low, at, found
}

func (p *Partition) heldSourceTime(ctx context.Context, sid string, source protocol.Position) time.Time {
	known, ok := p.heldTimes[sid]
	if ok && known.source == source && (!known.at.IsZero() || p.clock.Now().Before(known.readAt)) {
		return known.at
	}
	seq := source.Seq
	if source.StreamID != p.identity {
		seq = 1
	}
	at, _, err := p.StoredTimeAt(ctx, seq)
	if p.heldTimes == nil {
		p.heldTimes = map[string]heldTime{}
	}
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("the owner could not read the stored time of a held session's source; the second hold gauge leaves the session out until a read answers",
				"session", sid, "seq", source.Seq, "error", err)
		}
		p.heldTimes[sid] = heldTime{source: source, readAt: p.clock.Now().Add(p.retryEvery())}
		return time.Time{}
	}
	p.heldTimes[sid] = heldTime{source: source, at: at}
	return at
}
