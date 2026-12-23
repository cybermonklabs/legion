package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldState is the sweep's state bucket of a harness opened again on a client of its own that
// connects through a hold (testnats.ReplyHold), so a row can lose the reply of one of a sweep's
// bucket calls with its connection, while the harness's own handle reads the bucket past the hold.
type heldState struct {
	h     *harness
	hold  *testnats.ReplyHold
	conn  *natsgo.Conn
	state bus.KeyValue
}

func newHeldState(t *testing.T, h *harness) *heldState {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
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

// sweep is a sweep of h's sweeper on the bucket through the hold.
func (s *heldState) sweep() (redeliver.Report, error) {
	sweeper := s.h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) { return s.state, nil }
	return sweeper.Sweep(context.Background(), redeliver.Options{})
}

// losing holds the replies to the requests whose subject starts with prefix, runs a sweep, waits
// until the hold has withheld a reply, cuts the connection, and returns the sweep's answer, which
// must come while the hold still refuses every reconnect: a sweep that waited for the reconnect
// never answers, and the row gives up. It then restores the hold and waits for the client to
// reconnect, for the sweep after it.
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
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case got := <-answered:
			t.Fatalf("the sweep answered %+v (%v) before the hold withheld a reply on %s", got.report, got.err, prefix)
		default:
		}
		return struct{}{}, false
	})
	s.hold.Cut()
	got := testwait.Receive(t, "the answer of the sweep whose reply on "+prefix+" the drop lost", answered)
	s.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return s.conn.Status().String(), s.conn.IsConnected()
	})
	return got.report, got.err
}

// stateWrite is the subject a write of key in the state bucket is published to.
func stateWrite(key string) string { return "$KV." + bus.WebhookRedeliveryBucket + "." + key }

// stateRead is the subject a direct get of key in the state bucket is sent to.
func stateRead(key string) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.WebhookRedeliveryBucket + ".$KV." + bus.WebhookRedeliveryBucket + "." + key
}

// Every bucket call a sweep makes whose reply the drop of its connection lost is answered while the
// connection is still down, and the sweep after the reconnect carries on what the lost call did
// not: a lost read of the cursor (readState) or of the index marker (indexFresh) ends the sweep
// with the loss, and the next sweep completes; a lost read of the stream by the scan of the
// records the back-fill of the index makes (backfillIndex, scanOpenRecords) or by the scan of the
// due index entries (openDue), each kvwatch's drainScan, ends the sweep with the loss, naming that
// read, and the next sweep, which the sweeper's loop runs at its next timer whatever a sweep
// answered (Sweeper.run), completes; a lost write of the index marker (backfillIndex)
// and a lost delete of a stray index entry (dropPending) are logged at WARN, naming the loss, and
// the next sweep completes; a lost write and a lost delete of the listing's progress
// (saveProgress) are logged at WARN, naming the loss, the sweep carries on, and the next sweep
// reads again what the lost one read, the listing a lost write landed included, and leaves no
// progress in the bucket; and a lost write of an index entry (putPending) or of a delivery's
// claim, its create and its update (writeState), leaves the sweep incomplete and GitHub not asked,
// and a later sweep asks for the delivery once: at once after a lost entry, and once the claim the
// lost write landed has ended after a lost claim. Each row's hold withholds one reply, then cuts
// the connection and refuses every reconnect until the sweep has answered, so a sweep that waited
// for the reconnect never answers and the row gives up.
func TestEverySweepBucketCallLostWithItsConnectionIsCarriedOnByTheNextSweep(t *testing.T) {
	t.Parallel()
	completes := func(t *testing.T, s *heldState) {
		t.Helper()
		if report, err := s.sweep(); err != nil || !report.Complete {
			t.Fatalf("the sweep once the connection was back answered %+v (%v), want a complete sweep", report, err)
		}
	}
	lost := bus.ErrRequestLostWithConnection.Error()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, s *heldState)
	}{
		{"the cursor read", func(t *testing.T, s *heldState) {
			if _, err := s.losing(t, stateRead("cursor")); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("the sweep whose cursor read the drop lost answered %v, want bus.ErrRequestLostWithConnection", err)
			}
			completes(t, s)
		}},
		{"the index marker read", func(t *testing.T, s *heldState) {
			if _, err := s.losing(t, stateRead("index")); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("the sweep whose index marker read the drop lost answered %v, want bus.ErrRequestLostWithConnection", err)
			}
			completes(t, s)
		}},
		{"the back-fill's scan", func(t *testing.T, s *heldState) {
			// The first sweep finds the index unmarked and back-fills it from a scan of every record.
			_, err := s.losing(t, "$JS.API.STREAM.INFO.KV_"+bus.WebhookRedeliveryBucket)
			if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "list the redelivery records: webhook redelivery records: read the bucket's stream state") {
				t.Fatalf("the sweep whose back-fill scan's read of the stream the drop lost answered %v, want bus.ErrRequestLostWithConnection naming that read", err)
			}
			completes(t, s)
		}},
		{"the due index entries' scan", func(t *testing.T, s *heldState) {
			// A sweep that marks the index back-filled, so the next reads its due entries through it.
			completes(t, s)
			_, err := s.losing(t, "$JS.API.STREAM.INFO.KV_"+bus.WebhookRedeliveryBucket)
			if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "list the due redelivery index entries: webhook redelivery index: read the bucket's stream state") {
				t.Fatalf("the sweep whose index scan's read of the stream the drop lost answered %v, want bus.ErrRequestLostWithConnection naming that read", err)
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
		{"the listing progress write", func(t *testing.T, s *heldState) {
			// GitHub lists 100 attempts a page, so the sweep writes its progress once it has
			// finished the first of two pages.
			now := s.h.clock.Now()
			s.h.deliverEvenly(150, "check_run", now.Add(-3*time.Minute), now)
			if _, err := s.losing(t, stateWrite("listing")); err != nil {
				t.Fatalf("the sweep whose progress write the drop lost answered %v, want the sweep carried on", err)
			}
			if n := s.h.logs.count("webhook redelivery listing progress not written; the next sweep reads again what this one read", "level=WARN", lost); n != 1 {
				t.Fatalf("the sweep whose progress write the drop lost logged it %d times naming the loss, want once:\n%s", n, s.h.logs)
			}
			if report, err := s.sweep(); err != nil || !report.Complete || !report.Resumed {
				t.Fatalf("the sweep once the connection was back answered %+v (%v), want a complete sweep that took up the listing the lost write landed", report, err)
			}
			if slices.Contains(s.h.keys(), "listing") {
				t.Fatal("the sweep that ended the listing once the connection was back left its progress in the bucket")
			}
		}},
		{"the listing progress delete", func(t *testing.T, s *heldState) {
			progress, err := json.Marshal(map[string]any{"at": s.h.clock.Now().Add(-time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.h.state.Put("listing", progress); err != nil {
				t.Fatalf("write the listing's progress: %v", err)
			}
			if _, err := s.losing(t, stateWrite("listing")); err != nil {
				t.Fatalf("the sweep whose progress delete the drop lost answered %v, want the sweep carried on", err)
			}
			if n := s.h.logs.count("webhook redelivery listing progress not written; the next sweep reads again what this one read", "level=WARN", lost); n != 1 {
				t.Fatalf("the sweep whose progress delete the drop lost logged it %d times naming the loss, want once:\n%s", n, s.h.logs)
			}
			completes(t, s)
			if slices.Contains(s.h.keys(), "listing") {
				t.Fatal("the sweep once the connection was back left the listing's progress in the bucket")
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
		{"a claim's create and update", func(t *testing.T, s *heldState) {
			failed := s.h.fail("guid-claim", http.StatusServiceUnavailable, time.Minute)
			for _, write := range []string{"create", "update"} {
				report, err := s.losing(t, stateWrite("guid.guid-claim"))
				if err != nil || report.Complete || len(s.h.requests()) != 0 {
					t.Fatalf("the sweep whose claim %s the drop lost answered %+v (%v) and asked GitHub for %v, want an incomplete sweep that asked nothing", write, report, err, s.h.requests())
				}
				// The lost write landed: its claim stands until it ends, and only then is the
				// delivery decided again.
				report, err = s.sweep()
				if got := outcome(report, "guid-claim"); err != nil || got != redeliver.ClaimedElsewhere {
					t.Fatalf("the sweep after the lost claim %s, inside the claim it landed: outcome %q (%v), want %q", write, got, err, redeliver.ClaimedElsewhere)
				}
				s.h.clock.Advance(3*githubapp.RequestTimeout + time.Second)
			}
			if n := s.h.logs.count("webhook redelivery record not written; the delivery is decided again by the next sweep", "guid=guid-claim", lost); n != 2 {
				t.Fatalf("the sweeps logged the lost claim writes %d times naming the loss, want twice:\n%s", n, s.h.logs)
			}
			report, err := s.sweep()
			if got := outcome(report, "guid-claim"); err != nil || got != redeliver.Redelivered || !slices.Equal(s.h.requests(), []int64{failed.ID}) {
				t.Fatalf("the sweep once the lost claims had ended: outcome %q (%v), requests %v; want %q and one request of %d", got, err, s.h.requests(), redeliver.Redelivered, failed.ID)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newHeldState(t, newHarness(t)))
		})
	}
}
