//go:build natslive

package protocol_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestUnhydratedSavedContextsNeverCopyOrWaitForAPass(t *testing.T) {
	const sid = "ses_unhydrated"
	const topic = "notifications.team.hydration"
	merge, err := native.MergeStateSubject("acme", "widget", "7", sid)
	if err != nil {
		t.Fatal(err)
	}
	github := contracts.GithubRepositoryPrefix("acme", "widget") + ".push"
	for _, row := range []struct {
		name, subject string
		notice        bool
	}{
		{name: "topic", subject: topic},
		{name: "direct", subject: contracts.AgentSubject("INFRA", sid)},
		{name: "projectless direct", subject: contracts.AgentSubject("_", sid)},
		{name: "agent input", subject: agentInput(t, "infra", sid)},
		{name: "sender notice", subject: contracts.KeptSessionSubjectPrefix + "INFRA." + sid, notice: true},
		{name: "GitHub", subject: github},
		{name: "merge state", subject: merge},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			h := newContext(t, sid, ctxID(1), scope("INFRA"))
			step(t, p, h.register(1, topic, "notifications.github.>"))
			state := p.State()
			key := protocol.ContextKey{Session: sid, Context: ctxID(1)}
			st := state.Contexts[key]
			st.Scope = protocol.Scope{}
			st.Topics = nil
			st.Unhydrated = true
			state.Contexts[key] = st
			recovered, err := protocol.New(config(protocol.Config{}, 0, 1), state)
			if err != nil {
				t.Fatal(err)
			}
			src := source(2, row.subject, at(2))
			if row.notice {
				src.Data = fanouttest.SenderNotice(t, sid)
			}
			result, err := recovered.Step(src)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Writes) != 0 || result.Pending != nil || len(result.ContextLost) != 0 {
				t.Fatalf("incomplete hydration must neither copy, stall on PendingPass nor claim context loss: %+v", result)
			}
			if got, _ := recovered.Context(key); got.Status != listenerwire.FanoutContextStatusRegistered || got.Cut != st.Cut {
				t.Fatalf("incomplete hydration changed accepted metadata: %+v", got)
			}
		})
	}
}

func TestIncompleteLiveReconstructionNeitherCopiesNorRetires(t *testing.T) {
	p := onePartition(t, protocol.Config{})
	h := newContext(t, "ses_live_pending", ctxID(1), scope("INFRA"))
	step(t, p, h.register(1, "notifications.team.alpha"))
	key := protocol.ContextKey{Session: h.sid, Context: h.ctx}
	p.SetLivePending(key, true)
	p.PresenceTailRead()
	p.Tick(at(2))
	if writes := p.Tick(at(2).Add(80 * time.Hour)); len(writes) != 0 {
		t.Fatalf("replay-only R1 must not request current-head retirement: %+v", writes)
	}
	if p.RetirementOwed(h.sid, h.ctx, 1) {
		t.Fatal("replay-only R1 retained a current retirement request")
	}
	res, err := p.Step(source(2, contracts.AgentSubject("INFRA", h.sid), at(3)))
	if err != nil || len(res.Writes) != 0 || res.Pending != nil {
		t.Fatalf("incomplete live reconstruction granted copy eligibility: %+v, %v", res, err)
	}
	baseline := p.State()
	src := h.retire(3)
	if err := p.ObserveHead(src); err != nil {
		t.Fatal(err)
	}
	current, _ := p.Context(key)
	if current.LivePending || current.Status != listenerwire.FanoutContextStatusRetired {
		t.Fatalf("authenticated T did not complete live reconstruction: %+v", current)
	}
	if baseline.Contexts[key].Status != listenerwire.FanoutContextStatusRegistered {
		t.Fatal("observing live T mutated the retained replay snapshot")
	}
}

func TestHistoricalNoticeWaitsForHydrationWithoutLosingDebt(t *testing.T) {
	p := onePartition(t, protocol.Config{})
	h := newContext(t, "ses_historical_hydration", ctxID(1), scope("INFRA"))
	step(t, p, h.register(1, "notifications.team.alpha"))
	state := p.State()
	key := protocol.ContextKey{Session: h.sid, Context: h.ctx}
	st := state.Contexts[key]
	st.Unhydrated, st.Scope, st.Topics = true, protocol.Scope{}, nil
	state.Contexts[key] = st
	recovered, err := protocol.New(config(protocol.Config{}, 0, 1), state)
	if err != nil {
		t.Fatal(err)
	}
	notice := source(2, contracts.KeptSessionSubjectPrefix+"INFRA."+h.sid, at(2))
	notice.Data = fanouttest.SenderNotice(t, h.sid)
	if result, err := recovered.DecideAt(notice, nil); !errors.Is(err, protocol.ErrHydrationPending) || len(result.Writes) != 0 || len(result.ContextLost) != 0 {
		t.Fatalf("historical hydration must retain debt without copies or loss: %+v, %v", result, err)
	}
	st = p.State().Contexts[key]
	recovered.HydrateContext(key, st)
	recovered.SetLivePending(key, true)
	if result, err := recovered.DecideAt(notice, nil); err != nil || len(result.Writes) != 1 {
		t.Fatalf("verified historical hydration must copy despite pending live reconstruction: %+v, %v", result, err)
	}
}
