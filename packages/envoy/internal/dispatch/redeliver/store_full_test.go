package redeliver_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// sweepStoreFullLine is the one line the sweep logs for a write of its state that its full bucket
// refused (redeliver's stateStoreFullLine).
const sweepStoreFullLine = "webhook redelivery state not written: its store is full; the next sweep writes it again"

// A real envoy_webhook_redelivery bucket at its byte limit refuses the sweep's write of a
// delivery's index entry, which the claim writes before its record. The sweep logs the full store
// once, counts the refusal in Dispatch's own counter, leaves its cursor unchanged and asks GitHub
// for nothing. Purging only the fill keys frees room; the next pass then redelivers the same
// delivery without adding another refusal. A first sweep with room provides the control.
func TestTheRedeliverySweepCountsAFullBucketInDispatchsCounter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	registry := metrics.New()
	refusals := registry.NewCounter("envoy_dispatch_store_full_refusals_total", "Writes of Dispatch's own a full store refused, by store")
	series := fmt.Sprintf(`envoy_dispatch_store_full_refusals_total{store=%q}`, "KV_"+bus.WebhookRedeliveryBucket)
	counted := func() string { return string(registry.Text("envoy_dispatch_store_full_refusals_total")) }

	first := h.sweeper()
	first.StoreFullRefusals = refusals
	if _, err := first.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("the sweep that writes the cursor: %v", err)
	}
	if body := counted(); strings.Contains(body, series) {
		t.Fatalf("control: a sweep whose bucket has room counted %s", body)
	}
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	failed := h.fail("guid-full", http.StatusServiceUnavailable, time.Minute)

	js, err := h.state.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the state bucket: %v", err)
	}
	stream := "KV_" + bus.WebhookRedeliveryBucket
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the state bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxBytes = 8 << 10
	config.Discard = natsgo.DiscardNew
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("give the state bucket a small byte limit: %v", err)
	}
	var full error
	stored := 0
	for ; stored < 256; stored++ {
		if _, full = h.state.Put(fmt.Sprintf("fill.%04d", stored), []byte{1}); full != nil {
			break
		}
	}
	if stored == 0 || stored == 256 || !errors.Is(full, bus.ErrStoreFull) {
		t.Fatalf("after %d fill writes the bucket answered %v, want a full bucket part way through the fill", stored, full)
	}
	if name, ok := bus.FullStoreName(full); !ok || name != stream {
		t.Fatalf("the full bucket's refusal %v names %q, %t, want %q, true", full, name, ok, stream)
	}

	sweeper := h.sweeper()
	sweeper.StoreFullRefusals = refusals
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose bucket is full: %v", err)
	}
	if report.Complete {
		t.Fatalf("the sweep whose index entry the full bucket refused reported itself complete: %+v", report)
	}
	if body := counted(); !strings.Contains(body, series+" 1\n") {
		t.Fatalf("envoy_dispatch_store_full_refusals_total = %q, want %s at 1", body, series)
	}
	if n := h.logs.count(sweepStoreFullLine, "store=KV_"+bus.WebhookRedeliveryBucket, "guid=guid-full"); n != 1 {
		t.Fatalf("logged %d lines naming the full store for guid-full, want one:\n%s", n, h.logs)
	}
	if n := h.logs.count("webhook redelivery index entry not written; the delivery is decided again by the next sweep"); n != 0 {
		t.Fatalf("logged the full store's refusal %d more times as a write that failed, want once in all:\n%s", n, h.logs)
	}
	if _, err := h.state.Get("guid.guid-full"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("reading the record of guid-full gave %v, want %v: it was written over an entry that was not", err, natsgo.ErrKeyNotFound)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the sweep asked GitHub for %v under a claim the full bucket refused", got)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the cursor moved to %s, want the %s it was at", got, cursor)
	}

	if err := js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.WebhookRedeliveryBucket + ".fill.>"}); err != nil {
		t.Fatalf("free room by purging only the fill keys: %v", err)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("purging fill keys changed the sweep's cursor from %s to %s", cursor, got)
	}

	next := h.sweeper()
	next.StoreFullRefusals = refusals
	report, err = next.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep after the bucket has room: %v", err)
	}
	if got := outcome(report, "guid-full"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after it: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if body := counted(); !strings.Contains(body, series+" 1\n") {
		t.Fatalf("envoy_dispatch_store_full_refusals_total after a sweep with room = %q, want %s still at 1", body, series)
	}
}
