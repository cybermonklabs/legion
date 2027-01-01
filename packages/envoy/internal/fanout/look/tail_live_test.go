//go:build natslive

package look

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestLiveTail(t *testing.T) {
	r := newRig(t)
	whole := r.store(t, "WHOLE", native.SessionMailboxPrefix+"ses_a", 0, 4)
	short := r.store(t, "SHORT", native.SessionMailboxPrefix+"ses_b", 0, 3)

	t.Run("lost-tail", func(t *testing.T) {
		at := newSteppedClock()
		began := at.Now()
		got, err := NewMailboxes(short, short.leader(), Config{Clock: at, Loss: liveLoss}).Tail(testwait.Context(t), whole.copy(t, 4))
		if want := time.Minute + 3*time.Second; err != nil || got != Sign || at.Now().Sub(began) != want {
			t.Fatalf("a lost tail shows %q after %v, want %q after %v (%v)", got, at.Now().Sub(began), Sign, want, err)
		}
	})

	t.Run("tail-catches-up", func(t *testing.T) {
		behind := whole.behindBefore(t, 5)
		whole.publish(t, "one")
		at := newSteppedClock()
		at.onSleep = func(sleeps int) { behind.behind = sleeps < 2 }
		mailboxes := NewMailboxes(behind, whole.leader(), Config{Clock: at, Loss: liveLoss})
		own := whole.copy(t, 5)
		if got, err := mailboxes.Tail(testwait.Context(t), own); err != nil || got != NoLoss {
			t.Fatalf("a tail that the leader caught up with shows %q, want %q (%v)", got, NoLoss, err)
		}
	})
}
