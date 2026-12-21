//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A replica told to stop while partition 0's pass waits for the answer of its copy: the arm's run
// ends and starts no new pass, and its drain lets the pass under way end within the drain's bound
// before it ends the owner, so it cuts no write of the pass. Where the copy is let go within the
// bound, the pass is stored in both streams and no pass after it, the drain answers no failure,
// the owner's liveness key is taken out, and the next replica takes the partition with no alert
// on that key. Where the hold outlasts the bound, the drain ends at its bound, which cuts the
// copy's write: its outcome unknown, the owner stops (store.ErrUnanswered). The copy lands once
// let go, and the next replica's takeover proves the chain and repairs the lead, storing that
// pass once in ENVOY_NOTIFICATIONS, with no second copy.
func TestADrainStartsNoNewPassAndLetsTheInFlightPassEnd(t *testing.T) {
	t.Run("the pass ends within the bound", func(t *testing.T) {
		w := startWorld(t, 1, fanouttest.Options{})
		conn, proxy := w.rig.ConnectFanout(t, 0)
		held := proxy.Withhold(store.ControlPassSubject, `"projects"`)
		a := w.startArmOn(t, conn, proxy, w.config("replica-a"))
		testwait.Receive(t, "A's first pass copy to be held back", held.Held())
		before := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes())
		a.once.Do(func() {
			a.stop(t)
			drained := make(chan error, 1)
			go func() { drained <- a.Drain(testnats.Context(t)) }()
			held.Release()
			if err := testwait.Receive(t, "A's drain to end", drained); err != nil {
				t.Fatalf("the drain while the pass waited for its copy's answer: %v", err)
			}
			a.conn.Close()
		})
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if got := len(lead.Notifications.Passes()); got != before+1 || lead.Ahead != 0 {
			t.Fatalf("after the drain ENVOY_NOTIFICATIONS holds %d passes and ENVOY_CONTROL leads by %d, want %d, the pass under way and none after it, and a lead of nothing", got, lead.Ahead, before+1)
		}
		key := store.LivenessKey(0)
		marker := fanouttest.LastOn(t, w.ops.Leader(fanouttest.LivenessStream), fanouttest.LivenessStream, fanouttest.LivenessSubject(key))
		if got := natsgo.Header(marker.Header).Get("KV-Operation"); got != "DEL" {
			t.Fatalf("the drained owner's liveness key holds operation %q, want DEL", got)
		}
		var logs logtest.Recorder
		cfg := w.config("replica-b")
		cfg.Logger = slog.New(&logs)
		b := w.startArm(t, 1, cfg)
		testwait.Until(t, "B to take the partition or alert on its liveness marker", func() ([]uint32, bool) {
			owned := b.Owned()
			return owned, len(owned) != 0 || fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key)
		})
		if fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key) {
			t.Fatal("B alerted on the drained owner's liveness marker")
		}
	})
	t.Run("the hold outlasts the bound", func(t *testing.T) {
		const bound = 3 * time.Second
		w := startWorld(t, 1, fanouttest.Options{})
		conn, proxy := w.rig.ConnectFanout(t, 0)
		held := proxy.Withhold(store.ControlPassSubject, `"projects"`)
		a := w.startArmOn(t, conn, proxy, w.config("replica-a"))
		testwait.Receive(t, "A's first pass copy to be held back", held.Held())
		copies := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())
		a.once.Do(func() {
			a.stop(t)
			ctx, cancel := context.WithTimeout(testnats.Context(t), bound)
			defer cancel()
			start := time.Now()
			err := a.Drain(ctx)
			if took := time.Since(start); !errors.Is(err, store.ErrUnanswered) || took < bound {
				t.Fatalf("the drain whose bound the held copy outlasted answered %v after %s, want the owner's stop for %v at its bound of %s", err, took, store.ErrUnanswered, bound)
			}
			held.Release()
			testwait.Until(t, "the held copy to land in ENVOY_CONTROL", func() (int, bool) {
				n := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())
				return n, n > copies
			})
			a.conn.Close()
		})
		before := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		landed := before.Control.Passes()[len(before.Control.Passes())-1].Record
		var boundary uint64
		if n := len(before.Notifications.Links); n > 0 {
			boundary = before.Notifications.Links[n-1].Seq
		}
		b := w.startArm(t, 1, w.config("replica-b"))
		testwait.Until(t, "B's takeover to store the cut pass and B's pass after it", func() (int, bool) {
			passes := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()
			at := slices.IndexFunc(passes, func(p fanouttest.PassLink) bool { return fanouttest.SameDecided(p.Record, landed) })
			return len(passes), at >= 0 && at < len(passes)-1
		})
		b.drain(t)
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		proved := slices.ContainsFunc(lead.Notifications.Links, func(l fanouttest.PassLink) bool { return l.Validation && l.Seq > boundary })
		if !proved || lead.Ahead != 0 || lead.Notifications.Copies(landed) != 1 {
			t.Fatalf("after B's takeover ENVOY_NOTIFICATIONS holds %d copies of the cut pass %+v, a validation record after %d: %t, and ENVOY_CONTROL leads by %d; want one copy, B's proof of the chain and a lead of nothing", lead.Notifications.Copies(landed), landed, boundary, proved, lead.Ahead)
		}
	})
}
