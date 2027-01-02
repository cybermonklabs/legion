package roleservice_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The first text is stored and its outcome is not written. The holder reads it, the mailbox is lost, and the same
// session sends other words under the id. The receipt of the first text comes last.
func TestZZALostMailboxAfterASendWithoutItsOutcome(t *testing.T) {
	for _, by := range []rolelease.Caller{sender, daemon} {
		for _, again := range []string{"the sender never repeats it", "the sender repeats it", "a minute pass comes"} {
			t.Run(string(by.Kind)+", "+again, func(t *testing.T) {
				dry := plainScene(t)
				dry.holds(agent(sessionA))
				calls := dry.world.Break(-1, "")
				dry.engine = dry.world.EngineOn(calls.Stores())
				dry.send(by, "m-1", nil)
				nth := -1
				for i, call := range calls.Calls() {
					if call.Name == "Mail.Put" {
						nth = i
					}
				}
				if nth < 0 {
					t.Fatalf("no store of the copy among %+v", calls.Calls())
				}
				s, a := plainScene(t), agent(sessionA)
				s.holds(a)
				s.breaks(nth, storetest.Dies)
				first := s.send(by, "m-1", nil)
				written, err := s.world.Outcomes.All(t.Context())
				if err != nil || !s.dead() || waiting(t, s) != 1 || len(written) != 0 {
					t.Fatalf("the service is dead: %t, %d copies wait, and %d outcomes are written, want it dead with one copy and none", s.dead(), waiting(t, s), len(written))
				}
				s.revive()
				switch again {
				case "the sender repeats it":
					s.send(by, "m-1", nil)
				case "a minute pass comes":
					if err := s.engine.Pass(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				s.read(a)
				s.world.Mail.Lose()
				s.sent = map[string]sent{}
				second := s.send(by, "m-1", inOtherWords)
				stored := waiting(t, s)
				late := s.receipt(a)
				left := waiting(t, s)
				t.Logf("FACT %s, %s: the first send hears %s %s; the other words hear %s %s and %d copies wait; the old receipt hears %s and %d wait; ended unread: %t",
					by.Kind, again, first.Result, first.Reason, second.Result, second.Reason, stored, late.Result, left, late.Result == native.RoleEndResultDone && stored > left)
			})
		}
	}
}
