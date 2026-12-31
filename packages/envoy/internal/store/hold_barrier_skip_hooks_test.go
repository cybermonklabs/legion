//go:build testhooks

package store

import (
	"context"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheHoldBarrierKeyIsNoInterestMarkerFloor(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawInterests, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create interest bucket: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create role bucket: %v", err)
	}
	barrierRev, err := rawInterests.Put(kvrecords.HoldBarrierKey, []byte(holdBarrierID))
	if err != nil {
		t.Fatalf("put barrier: %v", err)
	}
	liveRev, err := rawInterests.Put("ses_live", []byte(`{"session_id":"ses_live","machine_id":"m1","topics":["t1"]}`))
	if err != nil {
		t.Fatalf("put live interest: %v", err)
	}
	liveEntry, err := rawInterests.Get("ses_live")
	if err != nil {
		t.Fatalf("get live interest: %v", err)
	}

	registry, err := Open(t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for cache: %v", err)
	}

	collector := &interestMarkerCollector{
		registry: registry,
		purgeAge: time.Hour,
		log:      slog.New(slog.DiscardHandler),
	}
	var observed interestPass
	if _, err := passAfterScan(collector, js, func(p *interestPass) { observed = *p }); err != nil {
		t.Fatalf("collector pass with early barrier: %v", err)
	}
	if observed.floor != liveRev {
		t.Fatalf("pass.floor = %d (barrier rev=%d, live rev=%d); want live rev %d with %s skipped",
			observed.floor, barrierRev, liveRev, liveRev, kvrecords.HoldBarrierKey)
	}
	if !observed.floorWritten.Equal(liveEntry.Created()) {
		t.Fatalf("pass.floorWritten = %v, want live interest time %v", observed.floorWritten, liveEntry.Created())
	}
	if !observed.newest.Equal(liveEntry.Created()) {
		t.Fatalf("pass.newest = %v, want live interest time %v", observed.newest, liveEntry.Created())
	}

	testwait.Until(t, "a rewrite of "+kvrecords.HoldBarrierKey+" stored after the live interest", func() (time.Time, bool) {
		if _, err := rawInterests.Put(kvrecords.HoldBarrierKey, []byte("hold-456")); err != nil {
			t.Fatalf("rewrite barrier: %v", err)
		}
		barrier, err := rawInterests.Get(kvrecords.HoldBarrierKey)
		if err != nil {
			t.Fatalf("read the rewritten barrier: %v", err)
		}
		return barrier.Created(), barrier.Created().After(liveEntry.Created())
	})
	var afterRewrite interestPass
	if _, err := passAfterScan(collector, js, func(p *interestPass) { afterRewrite = *p }); err != nil {
		t.Fatalf("collector pass with late barrier: %v", err)
	}
	if !afterRewrite.newest.Equal(liveEntry.Created()) {
		t.Fatalf("after late barrier rewrite, pass.newest = %v, want live interest time %v (barrier must not set newest)",
			afterRewrite.newest, liveEntry.Created())
	}
}
