package slice

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/notice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func wakingCore(t *testing.T) (c *core, told func()) {
	t.Helper()
	run := New(Config{}, Dependencies{Wakes: &Wakes{}})
	run.core.logID, run.core.front = "log", newFrontier(native.FanoutPlace{LogID: "log"})
	return run.core, func() {
		for _, event := range run.queue.take() {
			event()
		}
	}
}

func TestAWakeThatIsOwedBeforeItsMessageIsReadHoldsNothing(t *testing.T) {
	t.Run("its_message_is_complete", func(t *testing.T) {
		c, told := wakingCore(t)
		wake := notice.Copy{Session: "ses_a", LogID: "log", LogSeq: 2}
		c.wakes.WakeOwed(wake)
		told()
		before, cause := c.front.add(1, 100, 1), c.front.add(2, 200, 1)
		c.front.complete(cause)
		c.wakes.WakeDone(wake)
		told()
		c.front.complete(before)
		c.front.complete(c.front.add(3, 300, 1))
		if at := c.front.p.LogSeq; at != 3 {
			t.Fatalf("with three complete messages the place stands at %d, want 3", at)
		}
	})
	t.Run("a_copy_of_its_message_is_open", func(t *testing.T) {
		c, told := wakingCore(t)
		wake := notice.Copy{Session: "ses_a", LogID: "log", LogSeq: 1}
		c.wakes.WakeOwed(wake)
		told()
		c.front.add(1, 100, 1)
		c.wakes.WakeDone(wake)
		told()
		if at := c.front.p.LogSeq; at != 0 {
			t.Fatalf("the place passed message %d, a copy of which is open", at)
		}
	})
}
