package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldState struct {
	h      *harness
	hold   *testnats.ReplyHold
	client *envoybustest.Client
	conn   *natsgo.Conn
	state  envoybustest.KeyValue
}

func newHeldState(t *testing.T, h *harness) *heldState {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := envoybustest.HeldClient(t, hold.URL(), envoybustest.WithReconnectWait(10*time.Millisecond))
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery state through the hold: %v", err)
	}
	return &heldState{h: h, hold: hold, client: client, conn: conn, state: state}
}

func (s *heldState) sweep() (redeliver.Report, error) {
	sweeper := s.h.sweeper()
	sweeper.Open = func(context.Context) (envoybustest.KeyValue, error) { return s.state, nil }
	return sweeper.Sweep(s.h.t.Context())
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

func TestASweepThatFindsItsConnectionDownWaitsForTheNextAndGoesOn(t *testing.T) {
	t.Parallel()
	const pause = time.Second
	h := newHarness(t)
	s := newHeldState(t, h)
	h.sweptUpToNow()
	want := ids([]githubtest.Delivery{
		h.due("guid-a", "push", http.StatusServiceUnavailable, 0, 3*time.Hour),
		h.due("guid-b", "push", http.StatusServiceUnavailable, 0, 2*time.Hour),
		h.due("guid-c", "push", http.StatusServiceUnavailable, 0, time.Hour),
	})
	down := s.conn.StatusChanged(natsgo.RECONNECTING)
	defer s.conn.RemoveStatusListener(down)
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == "guid-b" {
			s.hold.Cut()
			testwait.Receive(t, "the client to lose its connection while GitHub answers", down)
		}
		return http.StatusOK
	})
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (envoybustest.KeyValue, error) { return s.state, nil }
	sweeper.AwaitNATS = s.client.AwaitConnected
	type answer struct {
		report redeliver.Report
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		report, err := sweeper.Sweep(t.Context())
		answered <- answer{report, err}
	}()
	h.clock.AwaitArmedAt(t, "the sweep to wait for the connection it lost", h.clock.Now().Add(pause))
	s.hold.Restore()
	h.clock.Advance(pause)
	got := testwait.Receive(t, "the sweep whose connection came back", answered)
	if got.err != nil || !got.report.Complete || !slices.Equal(h.requests(), want) {
		t.Fatalf("the sweep answered %+v (%v) after requests %v; want it complete after %v, one of each delivery", got.report, got.err, h.requests(), want)
	}
	if attempts := h.record("", "guid-b")["attempts"]; attempts != json.Number("1") {
		t.Fatalf("the record of guid-b counts %v requests, want the one GitHub took while the connection was down:\n%s", attempts, h.logs)
	}
	if n := h.logs.count("webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"); n != 0 {
		t.Fatalf("%d outcomes were not recorded, want none:\n%s", n, h.logs)
	}
}

type connectionDownAfter struct {
	natsgo.KeyValue
	key   string
	after int
	reads *int
}

func (c connectionDownAfter) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == c.key {
		if *c.reads++; *c.reads > c.after {
			return nil, envoybustest.ErrReconnecting
		}
	}
	return c.KeyValue.Get(key)
}

func TestASweepGivesUpOnItsConnectionAfterAnIntervalAndTheNextOneGoesOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	first := h.due("guid-first", "push", http.StatusServiceUnavailable, 0, 2*time.Hour)
	second := h.due("guid-second", "push", http.StatusServiceUnavailable, 0, time.Hour)
	reads := 0
	sweeper, _ := h.sweeperOver(connectionDownAfter{KeyValue: h.state.Legacy(), key: "guid.guid-second", after: 1, reads: &reads})
	sweeper.AwaitNATS = func(ctx context.Context) bool {
		<-ctx.Done()
		return false
	}
	answered := make(chan error, 1)
	go func() {
		_, err := sweeper.Sweep(t.Context())
		answered <- err
	}()
	h.clock.AwaitArmedAt(t, "the sweep to wait for the connection it lost", h.clock.Now().Add(time.Second))
	h.clock.Advance(time.Second)
	h.clock.AwaitArmedAt(t, "the wait's bound", h.clock.Now().Add(redeliver.Interval-time.Second))
	h.clock.Advance(redeliver.Interval - time.Second)
	if err := testwait.Receive(t, "the sweep whose connection stayed away", answered); !errors.Is(err, envoybustest.ErrReconnecting) {
		t.Fatalf("the sweep whose connection stayed away answered %v, want %v", err, envoybustest.ErrReconnecting)
	}
	if got, want := h.requests(), []int64{first.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: the sweep keeps what it asked for before it gave up", got, want)
	}
	h.sweep()
	if got, want := h.requests(), []int64{first.ID, second.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests after the next sweep %v, want %v", got, want)
	}
}

func TestEverySweepBucketCallLostWithItsConnectionIsCarriedOnByTheNextSweep(t *testing.T) {
	t.Parallel()
	completes := func(t *testing.T, s *heldState) redeliver.Report {
		t.Helper()
		report, err := s.sweep()
		if err != nil || !report.Complete {
			t.Fatalf("the sweep once the connection was back answered %+v (%v), want a complete sweep", report, err)
		}
		return report
	}
	unlisted := func(t *testing.T, s *heldState, guid string) githubtest.Delivery {
		t.Helper()
		failed := s.h.fail(guid, http.StatusServiceUnavailable, 2*time.Hour)
		if _, err := s.h.state.Create("guid."+guid, recordWithoutPending(t, s.h.clock.Now().UTC(), failed)); err != nil {
			t.Fatalf("write the record of %s: %v", guid, err)
		}
		return failed
	}
	redelivers := func(t *testing.T, s *heldState, failed githubtest.Delivery) {
		t.Helper()
		report := completes(t, s)
		if got := outcome(report, failed.GUID); report.Listed != 0 || got != redeliver.Redelivered || !slices.Equal(s.h.requests(), []int64{failed.ID}) {
			t.Fatalf("the sweep once the connection was back listed %d failed attempts, outcome of %s %q, requests %v; want none listed, %q and one request of %d, since its scan alone finds the record",
				report.Listed, failed.GUID, got, s.h.requests(), redeliver.Redelivered, failed.ID)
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
		{"the back-fill's scan", func(t *testing.T, s *heldState) {
			if _, err := s.h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, s.h.clock.Now().UTC().Format(time.RFC3339))); err != nil {
				t.Fatalf("write the cursor that keeps the delivery out of the listing: %v", err)
			}
			failed := unlisted(t, s, "guid-unindexed")
			_, err := s.losing(t, "$JS.API.STREAM.INFO.KV_"+envoybustest.WebhookRedeliveryBucket)
			if !errors.Is(err, envoybustest.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "list the redelivery records: webhook redelivery records: read the bucket's stream state") {
				t.Fatalf("the sweep whose back-fill scan's read of the stream the drop lost answered %v, want envoybustest.ErrRequestLostWithConnection naming that read", err)
			}
			redelivers(t, s, failed)
		}},
		{"the due index entries' scan", func(t *testing.T, s *heldState) {
			completes(t, s)
			failed := unlisted(t, s, "guid-due")
			if _, err := s.h.state.Put(redeliver.PendingKey(s.h.clock.Now().Add(-time.Minute), "guid-due"), nil); err != nil {
				t.Fatalf("write the index entry of guid-due: %v", err)
			}
			_, err := s.losing(t, "$JS.API.STREAM.INFO.KV_"+envoybustest.WebhookRedeliveryBucket)
			if !errors.Is(err, envoybustest.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "list the due redelivery index entries: webhook redelivery index: read the bucket's stream state") {
				t.Fatalf("the sweep whose index scan's read of the stream the drop lost answered %v, want envoybustest.ErrRequestLostWithConnection naming that read", err)
			}
			redelivers(t, s, failed)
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
			if _, err := s.losing(t, stateWrite(stray)); !errors.Is(err, envoybustest.ErrReconnecting) && !errors.Is(err, envoybustest.ErrRequestLostWithConnection) {
				t.Fatalf("the sweep whose stray entry's delete the drop lost answered %v, want it ended with the loss at its hold's read, before any request to GitHub", err)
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
			const attemptsOnTwoPages = 150
			now := s.h.clock.Now()
			s.h.failClosedEvenly(attemptsOnTwoPages, "guid-closed-filler", now.Add(-3*time.Minute), now)
			first, err := s.losing(t, stateWrite("listing"))
			if first.Complete || first.ListingRequests != 1 || first.Listed != 100 ||
				(!errors.Is(err, envoybustest.ErrReconnecting) && !errors.Is(err, envoybustest.ErrRequestLostWithConnection)) ||
				!strings.Contains(err.Error(), "read the redelivery hold from its stream's leader") {
				t.Fatalf("the sweep whose progress write the drop lost answered %+v (%v), want the hold read to stop it after one page while disconnected", first, err)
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
		{"a discovery create and a claim update", func(t *testing.T, s *heldState) {
			failed := s.h.fail("guid-claim", http.StatusServiceUnavailable, time.Minute)
			report, err := s.losing(t, stateWrite("guid.guid-claim"))
			if err != nil || report.Complete || len(s.h.requests()) != 0 {
				t.Fatalf("the lost discovery write answered %+v (%v) and asked GitHub for %v, want an incomplete sweep that asked nothing", report, err, s.h.requests())
			}
			discovered := s.h.record("", "guid-claim")
			if discovered["pending"] == nil || discovered["first_delivered_at"] == nil || discovered["in_flight"] != nil {
				t.Fatalf("the discovery write landed without a claim: got %+v, want a due, unclaimed record", discovered)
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
			row.run(t, newHeldState(t, newHarness(t)))
		})
	}
}

func TestASweepWriteWhoseLookupFailedIsLoggedAndMadeByTheNextSweep(t *testing.T) {
	t.Parallel()
	failing := func(t *testing.T, h *harness, key string) (*testnats.FailedLookups, func() redeliver.Report) {
		t.Helper()
		lookups := testnats.StartFailedLookups(t, testnats.URL(t), stateWrite(key))
		conn := testnats.Connect(t, lookups.URL())
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		state, err := redeliver.OpenState(t.Context(), conn, js, 1)
		if err != nil {
			t.Fatalf("open the redelivery state through the relay: %v", err)
		}
		return lookups, func() redeliver.Report {
			t.Helper()
			sweeper := h.sweeper()
			sweeper.Open = func(context.Context) (envoybustest.KeyValue, error) { return state, nil }
			report, err := sweeper.Sweep(t.Context())
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			return report
		}
	}
	t.Run("the cursor", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		lookups, sweep := failing(t, h, "cursor")
		h.sweptUpToNow()
		before := h.cursor()
		h.clock.Advance(time.Minute)

		lookups.Fail()
		report := sweep()
		lookups.Mend(t)

		if n := h.logs.count("webhook redelivery cursor not written", "level=WARN", testnats.LookupFailed); n != 1 {
			t.Fatalf("the sweep whose cursor write's lookup failed logged it %d times at WARN naming %q, want once:\n%s", n, testnats.LookupFailed, h.logs)
		}
		if at := h.cursor(); !report.Complete || !at.Equal(before) {
			t.Fatalf("the sweep whose cursor write's lookup failed answered %+v and left the cursor at %s, want it complete and the cursor still at %s", report, at, before)
		}
		sweep()
		if at := h.cursor(); !at.After(before) {
			t.Fatalf("the next sweep left the cursor at %s, want it past %s:\n%s", at, before, h.logs)
		}
	})
	t.Run("a claim", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		lookups, sweep := failing(t, h, "guid.guid-a")
		h.sweptUpToNow()
		failed := h.due("guid-a", "push", http.StatusServiceUnavailable, 0, 3*time.Hour)

		lookups.Fail()
		report := sweep()
		lookups.Mend(t)

		if n := h.logs.count("webhook redelivery record not written; the delivery is decided again by the next sweep", "level=ERROR", "guid=guid-a", testnats.LookupFailed); n != 1 {
			t.Fatalf("the sweep whose claim's lookup failed logged it %d times at ERROR naming %q, want once:\n%s", n, testnats.LookupFailed, h.logs)
		}
		if report.Complete || len(h.requests()) != 0 {
			t.Fatalf("the sweep whose claim's lookup failed answered %+v and asked GitHub for %v, want an incomplete sweep that asked nothing", report, h.requests())
		}
		if got := outcome(sweep(), "guid-a"); got != redeliver.Redelivered || !slices.Equal(h.requests(), []int64{failed.ID}) {
			t.Fatalf("the next sweep: outcome %q, requests %v; want %q and one request of %d", got, h.requests(), redeliver.Redelivered, failed.ID)
		}
	})
}
