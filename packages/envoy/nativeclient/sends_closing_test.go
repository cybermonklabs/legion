package nativeclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func closesSends(ctx context.Context, r *rig) <-chan []*nativeclient.OwnSend {
	left := make(chan []*nativeclient.OwnSend, 1)
	go func() { left <- r.CloseSends(ctx) }()
	return left
}

func TestOwnSend_ClosingWaitsUntilWhatIsKeptIsStored(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(native.SessionSendAnswerWaitMs * time.Millisecond)
		left := closesSends(t.Context(), r)
		after(5 * time.Minute)
		if len(left) != 0 {
			t.Fatal("the close does not wait for a kept message")
		}
		late, err := r.SendToAgent(sender, toOther, secretText, named(2))
		wantRefusedCall(t, late, err, native.SessionSendRefusalClosing)
		box.answer(storesAll)
		after(time.Minute)
		if len(left) != 1 {
			t.Fatal("the close goes on after the last message is stored")
		}
		if got := <-left; len(got) != 0 {
			t.Errorf("the close gives up %d messages", len(got))
		}
		wantSend(t, m, native.SessionSendStored, "", true, false)
	})
}

// What is not stored in time is told: by the close, and at each message's own end.
func TestOwnSend_ClosingTellsWhatIsNotStoredInTime(t *testing.T) {
	for name, within := range map[string]time.Duration{"the library's 11 minutes": 0, "the caller's minute": time.Minute} {
		t.Run(name, func(t *testing.T) {
			plays(t, func(t *testing.T) {
				r, box := newSendRig(t, "ACME")
				r.start(t)
				after(time.Second)
				first, second := toAgent(t, r, 1), toAgent(t, r, 2)
				after(time.Second)
				ctx, bound := t.Context(), native.SessionSendCloseWaitMs*time.Millisecond
				if within > 0 {
					named, cancel := context.WithTimeout(ctx, within)
					defer cancel()
					ctx, bound = named, within
				}
				left := closesSends(ctx, r)
				after(bound - time.Millisecond)
				if len(left) != 0 {
					t.Fatal("the close gives up before its time")
				}
				after(2 * time.Millisecond)
				if len(left) != 1 {
					t.Fatal("the close goes on beyond its time")
				}
				if got := <-left; len(got) != 2 || got[0] != first || got[1] != second {
					t.Errorf("the close gives up %v, want both messages in their order", got)
				}
				for _, m := range []*nativeclient.OwnSend{first, second} {
					wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitNoAcknowledgement, true, true)
				}
				wantSendLines(t, r, keptLine(1), keptLine(2))
				tries := len(box.posts())
				after(time.Hour)
				wantPosts(t, box, tries)
			})
		})
	}
}

func TestOwnSend_AnEndWithoutACloseTellsWhatIsLeft(t *testing.T) {
	for name, end := range map[string]func(*rig){
		"Close": func(r *rig) { r.Close() },
		"Stop":  func(r *rig) { r.Stop(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			plays(t, func(t *testing.T) {
				r, _ := newSendRig(t, "ACME")
				r.start(t)
				after(time.Second)
				m := toAgent(t, r, 1)
				after(time.Second)
				end(r)
				wantSend(t, m, native.SessionSendAgain, "", true, true)
				if !isShut(m.Tried()) {
					t.Error("a caller that waits for the first try waits on")
				}
				if got := r.CloseSends(t.Context()); len(got) != 1 || got[0] != m {
					t.Errorf("a later close tells %v, want the message", got)
				}
				late, err := r.SendToAgent(sender, toOther, secretText, named(2))
				wantRefusedCall(t, late, err, native.SessionSendRefusalClosing)
			})
		})
	}
}
