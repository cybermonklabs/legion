package redeliver_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldState struct {
	h     *harness
	hold  *testnats.ReplyHold
	conn  *natsgo.Conn
	state envoybustest.KeyValue
}

func newHeldState(t *testing.T, h *harness) *heldState {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := envoybustest.Connect([]string{hold.URL()}, envoybustest.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery state through the hold: %v", err)
	}
	return &heldState{h: h, hold: hold, conn: conn, state: state}
}

func (s *heldState) sweep() (redeliver.Report, error) {
	sweeper := s.h.sweeper()
	sweeper.Open = func(context.Context) (envoybustest.KeyValue, error) { return s.state, nil }
	return sweeper.Sweep(s.h.t.Context(), redeliver.Options{})
}

func (s *heldState) losing(t *testing.T, prefix string) (redeliver.Report, error) {
	t.Helper()
	held := s.hold.Hold(prefix)
	type answer struct {
		report redeliver.Report
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		report, err := s.sweep()
		answered <- answer{report, err}
	}()
	ctx := testwait.Context(t)
	select {
	case <-held.Withheld():
	case got := <-answered:
		t.Fatalf("the sweep answered %+v (%v) without losing a held reply on %s", got.report, got.err, prefix)
	case <-ctx.Done():
		t.Fatalf("the hold did not withhold a reply on %s: %v", prefix, ctx.Err())
	}
	reconnected := s.conn.StatusChanged(natsgo.CONNECTED, natsgo.CLOSED)
	defer s.conn.RemoveStatusListener(reconnected)
	s.hold.Cut()
	got := testwait.Receive(t, "the answer of the sweep whose reply on "+prefix+" the drop lost", answered)
	s.hold.Restore()
	if status := testwait.Receive(t, "the client to reconnect once the hold was restored", reconnected); status != natsgo.CONNECTED {
		t.Fatalf("the client reached %s after the hold was restored, want CONNECTED", status)
	}
	return got.report, got.err
}

func stateWrite(key string) string { return "$KV." + envoybustest.WebhookRedeliveryBucket + "." + key }

func stateRead(key string) string {
	return "$JS.API.DIRECT.GET.KV_" + envoybustest.WebhookRedeliveryBucket + ".$KV." + envoybustest.WebhookRedeliveryBucket + "." + key
}

func TestEverySweepBucketCallLostWithItsConnectionIsCarriedOnByTheNextSweep(t *testing.T) {
	t.Parallel()
	completes := func(t *testing.T, s *heldState) {
		t.Helper()
		if report, err := s.sweep(); err != nil || !report.Complete {
			t.Fatalf("the sweep once the connection was back answered %+v (%v), want a complete sweep", report, err)
		}
	}
	lost := envoybustest.ErrRequestLostWithConnection.Error()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, s *heldState)
	}{
		{"the cursor read", func(t *testing.T, s *heldState) {
			if _, err := s.losing(t, stateRead("cursor")); !errors.Is(err, envoybustest.ErrRequestLostWithConnection) {
				t.Fatalf("the sweep whose cursor read the drop lost answered %v, want envoybustest.ErrRequestLostWithConnection", err)
			}
			completes(t, s)
		}},
		{"the index marker read", func(t *testing.T, s *heldState) {
			if _, err := s.losing(t, stateRead("index")); !errors.Is(err, envoybustest.ErrRequestLostWithConnection) {
				t.Fatalf("the sweep whose index marker read the drop lost answered %v, want envoybustest.ErrRequestLostWithConnection", err)
			}
			completes(t, s)
		}},
		{"the index marker write", func(t *testing.T, s *heldState) {
			_, _ = s.losing(t, stateWrite("index"))
			if n := s.h.logs.count("webhook redelivery index not marked back-filled; the next sweep reads every record again", "level=WARN", lost); n != 1 {
				t.Fatalf("the sweep whose index marker write the drop lost logged it %d times naming the loss, want once:\n%s", n, s.h.logs)
			}
			completes(t, s)
		}},
		{"a stray index entry's delete", func(t *testing.T, s *heldState) {
			stray := redeliver.PendingKey(s.h.clock.Now().Add(-time.Hour), "guid-stray")
			if _, err := s.h.state.Put(stray, nil); err != nil {
				t.Fatalf("write the stray index entry: %v", err)
			}
			if _, err := s.losing(t, stateWrite(stray)); err != nil {
				t.Fatalf("the sweep whose stray entry's delete the drop lost answered %v, want the sweep carried on", err)
			}
			if n := s.h.logs.count("webhook redelivery index entry not deleted", "level=WARN", lost); n != 1 {
				t.Fatalf("the sweep whose stray entry's delete the drop lost logged it %d times naming the loss, want once:\n%s", n, s.h.logs)
			}
			completes(t, s)
			if n := s.h.indexEntries("guid-stray"); n != 0 {
				t.Fatalf("the bucket holds %d index entries of guid-stray after the sweep once the connection was back, want none", n)
			}
		}},
		{"an index entry write", func(t *testing.T, s *heldState) {
			failed := s.h.fail("guid-entry", http.StatusServiceUnavailable, time.Minute)
			report, err := s.losing(t, stateWrite(redeliver.PendingPrefix))
			if err != nil || report.Complete || len(s.h.requests()) != 0 {
				t.Fatalf("the sweep whose index entry write the drop lost answered %+v (%v) and asked GitHub for %v, want an incomplete sweep that asked nothing", report, err, s.h.requests())
			}
			if n := s.h.logs.count("webhook redelivery index entry not written; the delivery is decided again by the next sweep", "guid=guid-entry", lost); n != 1 {
				t.Fatalf("the sweep logged the lost index entry write %d times naming the loss, want once:\n%s", n, s.h.logs)
			}
			report, err = s.sweep()
			if got := outcome(report, "guid-entry"); err != nil || got != redeliver.Redelivered || !slices.Equal(s.h.requests(), []int64{failed.ID}) {
				t.Fatalf("the sweep once the connection was back: outcome %q (%v), requests %v; want %q and one request of %d", got, err, s.h.requests(), redeliver.Redelivered, failed.ID)
			}
		}},
		{"a discovery create and a claim update", func(t *testing.T, s *heldState) {
			failed := s.h.fail("guid-claim", http.StatusServiceUnavailable, time.Minute)
			report, err := s.losing(t, stateWrite("guid.guid-claim"))
			if err != nil || report.Complete || len(s.h.requests()) != 0 {
				t.Fatalf("the lost discovery write answered %+v (%v) and asked GitHub for %v, want an incomplete sweep that asked nothing", report, err, s.h.requests())
			}
			preview := s.h.sweep(redeliver.Options{DryRun: true})
			if got := outcome(preview, "guid-claim"); got != redeliver.WouldRedeliver {
				t.Fatalf("the discovery write landed without a claim: outcome %q, want %q", got, redeliver.WouldRedeliver)
			}
			report, err = s.losing(t, stateWrite("guid.guid-claim"))
			if err != nil || report.Complete || len(s.h.requests()) != 0 {
				t.Fatalf("the lost claim write answered %+v (%v) and asked GitHub for %v, want an incomplete sweep that asked nothing", report, err, s.h.requests())
			}
			report, err = s.sweep()
			if got := outcome(report, "guid-claim"); err != nil || got != redeliver.ClaimedElsewhere {
				t.Fatalf("the claim write landed: outcome %q (%v), want %q", got, err, redeliver.ClaimedElsewhere)
			}
			s.h.clock.Advance(3*githubapp.RequestTimeout + time.Second)
			if n := s.h.logs.count("webhook redelivery record not written; the delivery is decided again by the next sweep", "guid=guid-claim", lost); n != 2 {
				t.Fatalf("the sweeps logged the lost record writes %d times naming the loss, want twice:\n%s", n, s.h.logs)
			}
			report, err = s.sweep()
			if got := outcome(report, "guid-claim"); err != nil || got != redeliver.Redelivered || !slices.Equal(s.h.requests(), []int64{failed.ID}) {
				t.Fatalf("the sweep once the lost claims had ended: outcome %q (%v), requests %v; want %q and one request of %d", got, err, s.h.requests(), redeliver.Redelivered, failed.ID)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newHeldState(t, newHarnessWithoutRateStore(t)))
		})
	}
}
