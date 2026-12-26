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
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A replica told to stop while partition 0's pass waits for the answer of one of its writes: the
// arm's run ends and starts no new pass, and its drain lets the pass under way end within the
// drain's bound before it ends the owner, so it cuts no write of the pass. Where the pass's copy
// is held and let go within the bound, the pass is stored in both streams and no pass after it,
// the drain answers no failure, the owner's liveness key is taken out, and the next replica takes
// the partition with no alert on that key. Where the pass record is held past the bound, a bound
// shorter than the write's own wait (store.StorageRequestWait), the drain ends at its bound, which
// cuts that write: its outcome unknown, the owner stops (store.ErrUnanswered). The record lands
// once let go, and the next replica's takeover proves the chain and finds a lead of nothing:
// ENVOY_NOTIFICATIONS holds that pass once, with no second copy.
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
		const bound = store.StorageRequestWait / 2
		w := startWorld(t, 1, fanouttest.Options{})
		conn, proxy := w.rig.ConnectFanout(t, 0)
		held := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
		a := w.startArmOn(t, conn, proxy, w.config("replica-a"))
		testwait.Receive(t, "A's first pass record to be held back", held.Held())
		passes := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes())
		a.once.Do(func() {
			a.stop(t)
			ctx, cancel := context.WithTimeout(testnats.Context(t), bound)
			defer cancel()
			start := time.Now()
			err := a.Drain(ctx)
			if took := time.Since(start); !errors.Is(err, store.ErrUnanswered) || took < bound {
				t.Fatalf("the drain whose bound the held pass record outlasted answered %v after %s, want the owner's stop for %v at its bound of %s", err, took, store.ErrUnanswered, bound)
			}
			held.Release()
			testwait.Until(t, "the held pass record to land in ENVOY_NOTIFICATIONS", func() (int, bool) {
				n := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes())
				return n, n > passes
			})
			a.conn.Close()
		})
		before := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		landed := before.Notifications.Passes()[len(before.Notifications.Passes())-1].Record
		var boundary uint64
		if n := len(before.Notifications.Links); n > 0 {
			boundary = before.Notifications.Links[n-1].Seq
		}
		b := w.startArm(t, 1, w.config("replica-b"))
		testwait.Until(t, "B's pass after the cut pass", func() (int, bool) {
			stored := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()
			at := slices.IndexFunc(stored, func(p fanouttest.PassLink) bool { return fanouttest.SameDecided(p.Record, landed) })
			return len(stored), at >= 0 && at < len(stored)-1
		})
		b.drain(t)
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if n := lead.Notifications.Copies(landed); n != 1 {
			t.Fatalf("after B's takeover and its pass ENVOY_NOTIFICATIONS holds %d copies of the cut pass %+v, want one, no second copy", n, landed)
		}
		proved := slices.ContainsFunc(lead.Notifications.Links, func(l fanouttest.PassLink) bool { return l.Validation && l.Seq > boundary })
		if !proved || lead.Ahead != 0 {
			t.Fatalf("after B's takeover ENVOY_NOTIFICATIONS holds a validation record after %d: %t, and ENVOY_CONTROL leads by %d; want B's proof of the chain and a lead of nothing", boundary, proved, lead.Ahead)
		}
	})
}
