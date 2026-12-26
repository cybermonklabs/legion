//go:build natslive

package protocol_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
)

// Every source an unknown state keeps from a context is counted context_lost as the core steps it,
// as DecideAt counts one at an earlier position: the state of a context whose head in force carries
// a loss mark, of one whose registration resolves unknown, and of one a start found unknown until
// its head's record (ContextState.UnknownUntil). Two contexts of one session register following
// alpha, and the second becomes unknown. Direct mail of the session, an alpha source and a beta
// source are each copied nowhere for it and name it alone in Result.ContextLost, while the first
// context takes the direct mail and the alpha source. A start's unknown state takes no record of its
// context but the one of its head's change: the second context's follow of beta before it takes no
// effect, and once the awaited record, its follow of gamma, is stepped, its head is in force, so a
// gamma source and a beta source are each copied to it and counted context_lost for nothing.
func TestEverySourceAnUnknownStateKeepsFromAContextIsCountedContextLost(t *testing.T) {
	const sid = "ses_unknown"
	const alpha, beta, gamma = "notifications.team.alpha", "notifications.team.beta", "notifications.team.gamma"
	unknown := &listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnknown, Row: 5}
	secondKey := protocol.ContextKey{Session: sid, Context: ctxID(2)}
	kept := func(t *testing.T, p *protocol.Partition) {
		t.Helper()
		for _, row := range []struct {
			seq      uint64
			subject  string
			copiedTo []string
		}{
			{seq: 30, subject: contracts.AgentSubject("INFRA", sid), copiedTo: []string{ctxID(1)}},
			{seq: 31, subject: alpha, copiedTo: []string{ctxID(1)}},
			{seq: 32, subject: beta},
		} {
			result := step(t, p, source(row.seq, row.subject, at(int(row.seq))))
			if contexts, _ := copiedContexts(result.Writes); !slices.Equal(contexts, row.copiedTo) {
				t.Errorf("the source on %s at %d is copied to %q, want %q", row.subject, row.seq, contexts, row.copiedTo)
			}
			if !slices.Equal(result.ContextLost, []protocol.ContextKey{secondKey}) {
				t.Errorf("the source on %s at %d counts context_lost for %v, want the second context alone", row.subject, row.seq, result.ContextLost)
			}
		}
	}
	for _, row := range []struct {
		name string
		lose func(t *testing.T, h *contextHeads) protocol.Source
	}{
		{name: "a loss mark", lose: func(t *testing.T, h *contextHeads) protocol.Source {
			return h.lose(20, listenerwire.CatchupLostKept, nil)
		}},
		{name: "an unknown resolution", lose: func(t *testing.T, h *contextHeads) protocol.Source {
			reg := h.register(20, alpha)
			reg.Context.Resolution = unknown
			return reg
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			first, second := newContext(t, sid, ctxID(1), scope("INFRA")), newContext(t, sid, ctxID(2), scope("INFRA"))
			step(t, p, first.register(10, alpha))
			step(t, p, second.register(11, alpha))
			step(t, p, row.lose(t, second))
			kept(t, p)
		})
	}

	t.Run("a start's unknown state until its head's record", func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		first, second := newContext(t, sid, ctxID(1), scope("INFRA")), newContext(t, sid, ctxID(2), scope("INFRA"))
		step(t, p, first.register(10, alpha))
		step(t, p, second.register(11, alpha))
		earlier := second.follow(35, beta)
		awaited := second.follow(40, gamma)
		state := p.State()
		st := state.Contexts[secondKey]
		st.Status, st.UnknownUntil = protocol.StatusLost, awaited.Context.Head.Change.ID
		state.Contexts[secondKey] = st
		started, err := protocol.New(config(protocol.Config{}, 0, 1), state)
		if err != nil {
			t.Fatalf("protocol.New: %v", err)
		}
		kept(t, started)
		step(t, started, earlier)
		if st, _ := started.Context(secondKey); st.Status != protocol.StatusLost || st.UnknownUntil != awaited.Context.Head.Change.ID {
			t.Fatalf("after a record of another change the second context is %q until %q, want %q until its head's change", st.Status, st.UnknownUntil, protocol.StatusLost)
		}
		step(t, started, awaited)
		for _, row := range []struct {
			seq     uint64
			subject string
		}{{seq: 45, subject: gamma}, {seq: 46, subject: beta}} {
			result := step(t, started, source(row.seq, row.subject, at(int(row.seq))))
			if contexts, _ := copiedContexts(result.Writes); !slices.Equal(contexts, []string{ctxID(2)}) || len(result.ContextLost) != 0 {
				t.Errorf("after the awaited record the source on %s at %d is copied to %q and counts context_lost for %v, want the second context and none", row.subject, row.seq, contexts, result.ContextLost)
			}
		}
	})
}
