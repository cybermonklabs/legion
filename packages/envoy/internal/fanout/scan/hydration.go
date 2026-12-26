package scan

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func (p *Partition) pinSession(sid string, h *sessionHold) error {
	if h.baseline != nil {
		return nil
	}
	state := p.core.State()
	live, err := p.core.ForkSession(sid, state.Applied)
	if err != nil {
		return err
	}
	h.baseline = map[string]protocol.ContextState{}
	h.baselineWire = map[string]listenerwire.FanoutContextState{}
	for key, st := range state.Contexts {
		if key.Session != sid {
			continue
		}
		h.baseline[key.Context] = st
		value, ok := store.ContextStateValue(st, state.Presence[sid])
		if saved, exists := p.saved.contexts[key]; exists && ok {
			value.Unknown = saved.Unknown
			value.WriterKind, value.WriterStreamID, value.WriterStartSeq = saved.WriterKind, saved.WriterStreamID, saved.WriterStartSeq
			value.WriterMailboxStreamID, value.WriterFirstSeq, value.WriterLastSeq = saved.WriterMailboxStreamID, saved.WriterFirstSeq, saved.WriterLastSeq
			value.WriterSettledAt = saved.WriterSettledAt
		}
		if ok {
			h.baselineWire[key.Context] = value
		}
	}
	h.live = live
	for cid := range h.values {
		h.live.SetLivePending(protocol.ContextKey{Session: sid, Context: cid}, true)
	}
	return nil
}

func (h *sessionHold) drainable() bool {
	for key := range h.causes {
		if key.Cause != protocol.HoldHydration {
			return false
		}
	}
	return true
}

func (p *Partition) heldRecord(ctx context.Context, src protocol.Source, known *protocol.ContextState) (*protocol.ContextRecord, error) {
	rec, err := p.heads.Head(ctx, src)
	if err != nil || rec == nil || rec.Head == nil || rec.Head.Status != listenerwire.CatchupStatusRegistered || rec.Head.Lost != "" {
		return rec, err
	}
	return p.heads.Record(ctx, src, known)
}

func (p *Partition) observeHeld(ctx context.Context, src protocol.Source, h *sessionHold) error {
	cls := protocol.Classify(src.Subject)
	if err := p.pinSession(cls.Session, h); err != nil {
		return err
	}
	key := protocol.ContextKey{Session: cls.Session, Context: cls.Context}
	rec := src.Context
	var err error
	if rec == nil {
		rec, err = p.heads.Head(ctx, src)
	}
	if errors.Is(err, store.ErrHeadRefused) || err == nil && (rec == nil || rec.Head == nil) {
		return nil
	}
	if err == nil && rec.Head.Status == listenerwire.CatchupStatusRegistered && rec.Head.Lost == "" {
		var known *protocol.ContextState
		if st, ok := h.live.Context(key); ok {
			known = &st
		}
		rec, err = p.heads.Record(ctx, src, known)
		if err == nil && rec != nil {
			err = p.heads.Resolve(ctx, p.client, p.clock.Now, src, rec)
		}
	}
	if err != nil {
		if h.liveRetry == nil {
			h.liveRetry = map[string]protocol.Source{}
		}
		h.liveRetry[cls.Context] = src
		h.live.SetLivePending(key, true)
		return p.stopped(ctx)
	}
	src.Context = rec
	delete(h.liveRetry, cls.Context)
	return h.live.ObserveHead(src)
}

// CurrentState retains the context inventory but uses only reconstructed heads for current decisions.
// State remains the historical state used by recovery, markers and checkpoint snapshots.
func (p *Partition) CurrentState() protocol.State {
	state := p.core.State()
	for sid, h := range p.holds {
		if h.live == nil || h.caughtUp {
			continue
		}
		for key, st := range h.live.State().Contexts {
			if key.Session == sid {
				state.Contexts[key] = st
			}
		}
	}
	return state
}

func (p *Partition) CurrentContext(key protocol.ContextKey) (protocol.ContextState, bool) {
	if h := p.holds[key.Session]; h != nil && h.live != nil && !h.caughtUp {
		return h.live.Context(key)
	}
	return p.core.Context(key)
}

func (p *Partition) needsHydration(sid string, h *sessionHold, d *sessionDrain, src protocol.Source) bool {
	cls := protocol.Classify(src.Subject)
	switch cls.Class {
	case protocol.ClassTopic, protocol.ClassGitHub:
	case protocol.ClassDirect, protocol.ClassProjectlessDirect, protocol.ClassAgentInput, protocol.ClassSenderNotice, protocol.ClassMergeState:
		if cls.Session != sid {
			return false
		}
	default:
		return false
	}
	for key := range h.causes {
		if key.Cause != protocol.HoldHydration {
			continue
		}
		st, ok := d.core.Context(protocol.ContextKey{Session: sid, Context: key.Context})
		if ok && st.Status == listenerwire.FanoutContextStatusRegistered && st.Unhydrated && src.Seq > st.Cut {
			return true
		}
	}
	return false
}

func (p *Partition) endSupersededHydration(sid string, h *sessionHold, d *sessionDrain) {
	for _, key := range slices.SortedFunc(maps.Keys(h.causes), compareHoldKeys) {
		if key.Cause != protocol.HoldHydration {
			continue
		}
		st, ok := d.core.Context(protocol.ContextKey{Session: sid, Context: key.Context})
		if !ok || !st.Unhydrated || st.Status != listenerwire.FanoutContextStatusRegistered {
			p.endCause(sid, key, 0)
		}
	}
}

func (p *Partition) liveAbsence(now time.Time, owed []protocol.Write) []protocol.Write {
	state := p.core.State()
	if !p.core.AbsenceReady() {
		return owed
	}
	owed = slices.DeleteFunc(owed, func(w protocol.Write) bool {
		h := p.holds[w.Session]
		return h != nil && h.live != nil && !h.caughtUp
	})
	for _, sid := range slices.Sorted(maps.Keys(p.holds)) {
		h := p.holds[sid]
		if h.live == nil || h.caughtUp {
			continue
		}
		if at, ok := state.Presence[sid]; ok {
			h.live.Presence(sid, at)
		}
		h.live.PresenceTailRead()
		owed = append(owed, h.live.Tick(now)...)
	}
	return owed
}

func (p *Partition) currentRetirementOwed(w protocol.Write) bool {
	if h := p.holds[w.Session]; h != nil && h.live != nil && !h.caughtUp {
		return h.live.RetirementOwed(w.Session, w.Context, w.Revision)
	}
	return p.core.RetirementOwed(w.Session, w.Context, w.Revision)
}
