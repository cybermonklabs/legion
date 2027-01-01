package roleservice_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The holder has read a message and its receipt has no answer yet. The mail is lost, a message under the same id is stored, and the library sends the receipt again.
func TestZZAnOldReceiptAfterTheMailIsLost(t *testing.T) {
	for _, row := range []struct {
		name   string
		by     rolelease.Caller
		words  func(*roleservice.SendRequest)
		before int
	}{
		{"the same words", sender, nil, 0},
		{"other words", sender, inOtherWords, 0},
		{"other words behind another message", sender, inOtherWords, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, a := newScene(t, row.name), agent(sessionA)
			s.holds(a)
			s.send(row.by, "m-1", nil)
			s.read(a)
			old := s.ref(a)
			s.world.Mail.Lose()
			for range row.before {
				s.send(sender, "m-0", nil)
			}
			delete(s.sent, "m-1")
			s.world.Pass(time.Minute)
			s.world.Seen(a.Session, "p")
			second := s.send(row.by, "m-1", row.words)
			got := s.engine.Receipt(t.Context(), a, old)
			s.read(a)
			shown := false
			for _, c := range s.copies {
				shown = shown || c.Copy == old.Copy
			}
			s.world.Pass(rolelease.CopyAge)
			s.world.Seen(a.Session, "p")
			if err := s.engine.Pass(t.Context()); err != nil {
				t.Errorf("Pass = %v", err)
			}
			told, _ := s.told(second.EventID)
			t.Logf("ZZG %s: the second send hears %s, the old receipt (place %d) hears %s, the holder still gets the second text: %t, its sender hears of an end without a read: %t",
				row.name, second.Result, old.Seq, got.Result, shown, told)
			if row.words != nil && got.Result == native.RoleEndResultDone && !shown && !told {
				t.Error("the old receipt confirmed a text that the holder never read")
			}
		})
	}
}
