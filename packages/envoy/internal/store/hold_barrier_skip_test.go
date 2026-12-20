package store

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdBarrierID is the hold id a held command's bucket barrier stores as the plain value of the
// barrier key (holdrecord.Barrier).
const holdBarrierID = "hold-123"

// A held command puts the bucket barrier's key, hold.barrier, into each copied bucket with its hold
// id as the plain value (holdrecord.Barrier). No reader of the role or interest bucket takes it for
// a record: the role claim view gives no role to a session named after the hold (RolesHeldBy), the
// listing every release, renewal and reaper sweep reads holds no claim of it (roleClaimsUntil), the
// role claim scan Open makes takes no revision of it (roleRevisions), and the interest watcher
// keeps no row of it and logs no undecodable value for it. A claim and an unreadable interest
// stored after the barrier are the controls: the view reads past the barrier, and the log takes
// the interest watcher's warning for a value it cannot decode.
func TestTheHoldBarrierKeyIsNoRoleClaimAndNoInterest(t *testing.T) {
	var logs logtest.Buffer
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
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create role bucket: %v", err)
	}
	for _, kv := range []natsgo.KeyValue{rawInterests, rawRoles} {
		if _, err := kv.Put(kvrecords.HoldBarrierKey, []byte(holdBarrierID)); err != nil {
			t.Fatalf("put the barrier key into %s: %v", kv.Bucket(), err)
		}
	}
	claim, err := json.Marshal(RoleClaim{HolderSessionID: "ses_live", ClaimedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode claim: %v", err)
	}
	if _, err := rawRoles.Put("reviewer", claim); err != nil {
		t.Fatalf("store the control claim: %v", err)
	}
	if _, err := rawInterests.Put("ses_unreadable", []byte(undecodableInterestRecord)); err != nil {
		t.Fatalf("store the control interest: %v", err)
	}

	registry, err := Open(t.Context(), conn, WithReplicas(1), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("open the registry over the barrier key: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the cache: %v", err)
	}

	if roles, err := registry.RolesHeldBy("ses_live"); err != nil || !slices.Equal(roles, []string{"reviewer"}) {
		t.Fatalf("RolesHeldBy(ses_live) = %v, %v; want the control claim's [reviewer]", roles, err)
	}
	if roles, err := registry.RolesHeldBy(holdBarrierID); err != nil || len(roles) != 0 {
		t.Fatalf("RolesHeldBy(%s) = %v, %v; want no role: the barrier key is no claim", holdBarrierID, roles, err)
	}
	claims, err := registry.roleClaimsUntil(context.Background())
	if err != nil {
		t.Fatalf("list the role claims: %v", err)
	}
	if len(claims) != 1 || claims[0].Role != "reviewer" {
		t.Fatalf("the role claim listing = %+v, want the control claim alone, without %s", claims, kvrecords.HoldBarrierKey)
	}
	if revision, held := registry.restoredRoleRevisions[kvrecords.HoldBarrierKey]; held {
		t.Fatalf("the role claim scan took revision %d of %s, want none", revision, kvrecords.HoldBarrierKey)
	}

	logtest.AwaitLogged(t, &logs, "the interest watcher's warning for the control's unreadable interest",
		"registry watcher evicted malformed value", "key=ses_unreadable")
	if item, ok := registry.Cached(kvrecords.HoldBarrierKey); ok {
		t.Fatalf("the interest cache holds %+v for %s, want no row", item, kvrecords.HoldBarrierKey)
	}
	if lines := logs.Lines(kvrecords.HoldBarrierKey); lines != "" {
		t.Fatalf("the registry logged the barrier key:\n%s", lines)
	}
}

// The interest marker collector scans every key of envoy_interests to find the oldest and newest
// live interest records. A hold.barrier entry stored before or after the real interests must be
// skipped so it never pins floor, floorWritten or newest.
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
	// Barrier at rev 1, a live interest at rev 2, and a newer barrier rewrite at rev 3 (after a
	// deleted interest at rev 3/4): wait — put barrier first (rev 1), then live interest (rev 2),
	// then verify pass.floor is rev 2 (not rev 1) and pass.newest matches rev 2's timestamp even
	// after rewriting the barrier later.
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
	if _, err := collector.pass(js, func(p *interestPass) { observed = *p }); err != nil {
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

	// Rewrite the barrier key later and verify pass.newest still does not advance to the barrier's
	// timestamp. The rewrite is made again until the server's time of it stands after the live
	// interest's, so a pass that took the barrier for newest would read a time that differs.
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
	if _, err := collector.pass(js, func(p *interestPass) { afterRewrite = *p }); err != nil {
		t.Fatalf("collector pass with late barrier: %v", err)
	}
	if !afterRewrite.newest.Equal(liveEntry.Created()) {
		t.Fatalf("after late barrier rewrite, pass.newest = %v, want live interest time %v (barrier must not set newest)",
			afterRewrite.newest, liveEntry.Created())
	}
}
