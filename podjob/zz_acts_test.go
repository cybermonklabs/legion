package roleservice_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type zzChain struct {
	Result string
	Answer native.RoleChainAnswer
}

// The acts that TestEveryStoreFaultOfEveryAct has no row for: a hard claim, and the two calls that only read.
func TestZZAFaultAtEachCallOfTheOtherActs(t *testing.T) {
	waits := func(s *scene) {
		if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendDelivered {
			s.fails("the message that waits = %+v", got)
		}
	}
	held := func(s *scene) {
		s.holds(agent(sessionA))
		waits(s)
	}
	linked := func(s *scene) {
		s.holds(agent(sessionA))
		if got := s.claim(agent(sessionB), native.RoleClaimModeSoft, sessionA); got.Result != native.RoleClaimResultHeld {
			s.fails("the replacing claim = %+v", got)
		}
		waits(s)
	}
	for _, row := range []actRow{
		{name: "a hard claim", before: held, act: func(s *scene) any { return s.claim(agent(sessionB), native.RoleClaimModeHard, "") }, want: "held"},
		{name: "the holders", before: held, act: func(s *scene) any {
			return s.engine.Holders(s.Context(), dispatch, native.RoleHoldersRequest{})
		}, want: "page"},
		{name: "the successors", before: linked, act: func(s *scene) any {
			got := s.engine.Chain(s.Context(), native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: sessionB})
			if fmt.Sprint(got.Outcome) == "page" && len(got.Rows) != 1 {
				s.fails("the chain is %+v, want the one replaced session", got)
			}
			return zzChain{fmt.Sprint(got.Outcome), got}
		}, want: "page"},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole := row.scene(t, "without a fault")
			calls := whole.world.Break(-1, "")
			whole.engine = whole.world.EngineOn(calls.Stores())
			want := row.act(whole)
			if got := resultOf(want); got != row.want {
				t.Fatalf("without a fault the act = %+v, want %s", want, row.want)
			}
			made := calls.Calls()
			whole.goOn(row, want, want, true)
			faults, silent := 0, 0
			for nth, call := range made {
				for _, fault := range storetest.FaultsOf(call) {
					faults++
					what := fmt.Sprintf("call %d of %d, %s %s, %s", nth+1, len(made), call.Name, call.Key, fault)
					if breakCall(row.scene(t, what), row, want, nth, call, fault, true) {
						breakCall(row.scene(t, what+", and no repeat"), row, want, nth, call, fault, false)
					} else {
						silent++
					}
				}
			}
			t.Logf("FACT %s: %d store calls, %d faults, %d of them without an answer or with unavailable", row.name, len(made), faults, silent)
			if len(made) == 0 || faults == 0 {
				t.Error("no call was broken")
			}
		})
	}
}
