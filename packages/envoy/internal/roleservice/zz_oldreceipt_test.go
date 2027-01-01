package roleservice_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// A receipt names its copy by id and place, and a mailbox that is made again starts its places anew. So the receipt of a copy that was lost with
// its mailbox meets the next copy under that id, which must hold the words that the holder has read.
func TestAnOldReceiptEndsNoTextThatItsHolderNeverRead(t *testing.T) {
	for _, row := range []struct {
		name  string
		words func(*roleservice.SendRequest)
		first bool
		want  rolelease.SendAnswer
	}{
		{"the same words", nil, false, rolelease.SendAnswer{Result: rolelease.SendDelivered}},
		{"other words", inOtherWords, false, rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendKeyTaken}},
		{"other words behind another message", inOtherWords, true, rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendKeyTaken}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, a := newScene(t, row.name), agent(sessionA)
			s.holds(a)
			s.send(sender, "m-1", nil)
			s.read(a)
			old := s.ref(a)
			s.world.Mail.Lose()
			if row.first {
				s.send(sender, "m-0", nil)
			}
			s.world.Pass(time.Minute)
			s.world.Seen(a.Session, "p")
			delete(s.sent, "m-1")
			if got := s.send(sender, "m-1", row.words); got.Result != row.want.Result || got.Reason != row.want.Reason {
				t.Errorf("the send after the loss hears %s %s, want %s %s", got.Result, got.Reason, row.want.Result, row.want.Reason)
			}
			if got := s.engine.Receipt(t.Context(), a, old); got.Result != native.RoleEndResultDone {
				t.Errorf("the old receipt hears %+v, want done", got)
			}
			s.read(a)
			for _, c := range s.copies {
				if c.Copy == old.Copy {
					t.Error("the holder is handed a copy under the id of the lost one")
				}
			}
			if want := len(s.copies) == 1; want != row.first {
				t.Errorf("the holder is handed %d messages, want the other one alone: %t", len(s.copies), row.first)
			}
		})
	}
}
