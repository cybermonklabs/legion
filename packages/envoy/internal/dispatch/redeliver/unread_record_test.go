package redeliver_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASweepLeavesARecordTheLeaderCannotReadToALaterSweep: the bucket's leader lists the record of an
// open delivery and finds no message there, as it does where it cannot open the block that holds the
// record. A sweep that failed there would leave every other delivery waiting, and one that took the
// record for none would delete its index entry or write a new record over it. Each row is one way in
// which a sweep comes to that record.
func TestASweepLeavesARecordTheLeaderCannotReadToALaterSweep(t *testing.T) {
	t.Parallel()
	const guid, beside = "guid-unread", "guid-beside"
	for _, row := range []struct {
		name     string
		first    redeliver.Outcome
		attempt  func(h *harness)
		then     redeliver.Outcome
		requests int
	}{
		{"its index entry alone", redeliver.RequestRefused, func(*harness) {}, redeliver.Redelivered, 2},
		{"a new failed attempt in GitHub's listing", redeliver.RequestRefused, func(h *harness) {
			h.fail(guid, http.StatusServiceUnavailable, time.Second)
		}, redeliver.Redelivered, 2},
		{"a delivered attempt beside a failed one in GitHub's listing", redeliver.RequestRefused, func(h *harness) {
			h.fail(guid, http.StatusServiceUnavailable, 2*time.Second)
			h.webhook.Record(githubtest.Attempt{GUID: guid, Event: "pull_request_review", Payload: []byte(`{}`)}, "submitted", 7, http.StatusOK, h.clock.Now().Add(-time.Second))
		}, redeliver.Delivered, 1},
		{"its delivered redelivery alone in GitHub's listing", redeliver.Redelivered, func(*harness) {}, redeliver.Delivered, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			failed := h.fail(guid, http.StatusServiceUnavailable, 10*time.Minute)
			if row.first == redeliver.RequestRefused {
				h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
			}
			if got := outcome(h.sweep(redeliver.Options{}), guid); got != row.first {
				t.Fatalf("the first sweep: outcome %q, want %q", got, row.first)
			}
			h.webhook.Refuse(failed.ID, 0)
			entry := h.pendingOf(guid)
			h.clock.Advance(time.Hour)
			besides := h.fail(beside, http.StatusServiceUnavailable, 3*time.Second)
			row.attempt(h)

			watcher := testnats.Connect(t, testnats.URL(t))
			bustest.ReadThroughLeaderAlone(t, watcher, bus.WebhookRedeliveryBucket)
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.WebhookRedeliveryBucket)
			conn := testnats.Connect(t, unread.URL())
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("JetStream: %v", err)
			}
			state, err := redeliver.OpenState(t.Context(), conn, js, 1)
			if err != nil {
				t.Fatalf("open the redelivery state through the relay: %v", err)
			}
			sweep := func(when string) redeliver.Report {
				t.Helper()
				sweeper := h.sweeper()
				sweeper.Open = func(context.Context) (bus.KeyValue, error) { return state, nil }
				report, err := sweeper.Sweep(testwait.Context(t), redeliver.Options{})
				if err != nil {
					t.Fatalf("the sweep %s: %v", when, err)
				}
				return report
			}
			subject := testnats.KVSubject(bus.WebhookRedeliveryBucket, "guid."+guid)
			writes, err := watcher.SubscribeSync(subject)
			if err != nil {
				t.Fatalf("subscribe to the writes of %s: %v", subject, err)
			}
			flush := func() {
				t.Helper()
				if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("flush the subscription: %v", err)
				}
			}
			flush()

			unread.Fail(bustest.LastRead, subject, -1)
			report := sweep("over the unread record")
			if report.Complete || outcome(report, guid) != "" {
				t.Errorf("the sweep over the unread record answers complete %t and outcome %q, want an incomplete sweep with no outcome", report.Complete, outcome(report, guid))
			}
			if got := outcome(report, beside); got != redeliver.Redelivered {
				t.Errorf("the sweep over the unread record gives the delivery beside it outcome %q, want %q", got, redeliver.Redelivered)
			}
			flush()
			if n, _, err := writes.Pending(); err != nil || n != 0 {
				t.Errorf("the sweep sent %d writes of the unread record (%v), want none", n, err)
			}
			if _, err := state.Get(entry); err != nil {
				t.Errorf("the index entry %s after the sweep over the unread record: %v", entry, err)
			}
			if n := h.logs.count("webhook redelivery record not read; the delivery is decided again by a later sweep", "level=WARN", guid); n == 0 {
				t.Errorf("no WARN names the unread record:\n%s", h.logs)
			}

			unread.Heal()
			h.clock.Advance(10 * time.Minute)
			report = sweep("over the record read again")
			if got := outcome(report, guid); got != row.then || !report.Complete {
				t.Errorf("the sweep over the record read again: complete %t and outcome %q, want a complete sweep with %q", report.Complete, got, row.then)
			}
			asked := slices.DeleteFunc(h.requests(), func(id int64) bool { return id == besides.ID })
			if len(asked) != row.requests {
				t.Errorf("%d requests to GitHub for the unread delivery in all, want %d", len(asked), row.requests)
			}
		})
	}
}
