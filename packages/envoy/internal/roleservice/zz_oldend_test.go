package roleservice_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The holder has read a text, and its receipt or its refusal has no answer yet. The mail is lost, and its sender uses the id again for another text.
// Where that text is stored, the late end of the lost one must leave it to the holder.
func TestZZALateEndLeavesTheNextTextToItsHolder(t *testing.T) {
	for who, by := range map[string]rolelease.Caller{"session": sender, "daemon": daemon, "dispatch": dispatch} {
		for _, state := range []string{"its outcome stands", "its outcome was never written", "the outcomes are lost too", "its outcome ran out after 72 hours"} {
			for _, end := range []string{"receipt", "refusal"} {
				t.Run(who+", "+state+", "+end, func(t *testing.T) {
					s, a := plainScene(t), agent(sessionA)
					s.holds(a)
					if state == "its outcome was never written" {
						s.engine = s.once("Outcomes.Write", func(func() error) error { return errors.New("the process stops") })
					}
					s.send(by, "m-1", nil)
					s.engine = s.world.Engine()
					s.read(a)
					if len(s.copies) != 1 {
						t.Fatalf("the holder is handed %d messages, want the first text", len(s.copies))
					}
					old := s.ref(a)
					s.world.Mail.Lose()
					wait := time.Minute
					switch state {
					case "the outcomes are lost too":
						s.world.Outcomes.Lose()
					case "its outcome ran out after 72 hours":
						wait = rolelease.CopyAge + time.Minute
					}
					s.world.Pass(wait)
					s.world.Seen(a.Session, "p")
					delete(s.sent, "m-1")
					second := s.send(by, "m-1", inOtherWords)
					var got native.RoleEndAnswer
					if end == "receipt" {
						got = s.engine.Receipt(t.Context(), a, old)
					} else {
						got = s.engine.Refuse(t.Context(), a, native.RoleRefuseRequest{RoleReceiptRequest: old, Reason: native.DeadLetterReason{Kind: "unreadable"}})
					}
					s.read(a)
					stored, shown := second.Result == rolelease.SendStored || second.Result == rolelease.SendDelivered, len(s.copies) == 1
					told, _ := s.told(second.EventID)
					t.Logf("ZZG %s | %s | %s: the second text hears %s %s, the late end hears %s, the holder gets the second text %t, its sender hears of an end %t",
						who, state, end, second.Result, second.Reason, got.Result, shown, told)
					if stored && !shown {
						t.Error("the late end ended a text that its holder never read")
					}
				})
			}
		}
	}
}
