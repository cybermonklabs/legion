package store

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roleSnapshotControl struct {
	jetstream.KeyValue
	disqualify    bool
	reject        func() bool
	before, after func()
}

func (k roleSnapshotControl) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if k.disqualify || (k.reject != nil && k.reject()) {
		bus.DisqualifySnapshot(ctx)
	}
	if k.before != nil {
		k.before()
	}
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err == nil && k.after != nil {
		k.after()
	}
	return watcher, err
}

func TestUncertifiedRoleCompletionCountsButDoesNotRefresh(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, func(roles natsgo.KeyValue) { putRoleClaim(t, roles, "planner", "ses_live", repairBaseNow) })
	before := rig.reg.RoleClaimRepair()
	rig.clock.Set(repairBase.Add(10 * time.Second))
	kv := rig.reg.roles()
	uncertain := bus.NewKeyValue(kv.Legacy(), roleSnapshotControl{KeyValue: kv.WatchHandle(), disqualify: true}, kv.Streams())
	rig.reg.roleWatcher.Stop()
	rig.reg.roleWatcher.End(testwait.Context(t))
	rig.reg.roleWatcher = rig.reg.newRoleWatcher(uncertain)
	rig.reg.roleWatcher.Start()
	waitFor(t, rig.reg.roleWatcher.Following)
	after := rig.reg.RoleClaimRepair()
	if after.Completed != before.Completed+1 || !after.CompletedAt.Equal(before.CompletedAt) {
		t.Fatalf("ordinary uncertified completion report %+v, before %+v", after, before)
	}
	if holderOf(rig.reg, "planner") != "ses_live" || rig.reg.RoleViewErr() != nil {
		t.Fatal("uncertified view was not usable")
	}
}

func TestUncertifiedRoleComparisonRetriesWithoutEquality(t *testing.T) {
	t.Parallel()
	var reject atomic.Bool
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) { putRoleClaim(t, roles, "planner", "ses_live", repairBaseNow) }, roleCheckSeams{},
		WithRoleClaimWatch(kvwatch.WithHandleWrapper(func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(kv.Legacy(), roleSnapshotControl{KeyValue: kv.WatchHandle(), reject: reject.Load}, kv.Streams())
		})))
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	reject.Store(true)
	rig.advance("first comparison", roleCopyCheckInterval)
	failed := rig.attempt("uncertified comparison")
	if failed.outcome != roleCheckFailed || failed.err == nil || !failed.report.CompletedAt.Equal(before.CompletedAt) {
		t.Fatalf("uncertified comparison published: %+v", failed)
	}
	rig.fake.AwaitArmedAt(t, "the existing five-second failed-comparison retry", rig.fake.Now().Add(kvwatch.RereadDelay))
	reject.Store(false)
	rig.advance("failed comparison retry", kvwatch.RereadDelay)
	recovered := rig.attempt("certified comparison after retry")
	if recovered.outcome != roleCheckEqual || !recovered.report.CompletedAt.Equal(rig.fake.Now()) {
		t.Fatalf("retry did not certify equality: %+v", recovered)
	}
}

func TestCertifiedRoleComparisonDatesOriginalSendNotB1(t *testing.T) {
	t.Parallel()
	var active atomic.Bool
	var rig *checkLoopRig
	rig = newCheckLoopRig(t, func(roles natsgo.KeyValue) { putRoleClaim(t, roles, "planner", "ses_live", repairBaseNow) }, roleCheckSeams{},
		WithRoleClaimWatch(kvwatch.WithHandleWrapper(func(kv bus.KeyValue) bus.KeyValue {
			step := roleSnapshotControl{KeyValue: kv.WatchHandle(),
				before: func() {
					if active.Load() {
						rig.fake.Advance(time.Second)
					}
				},
				after: func() {
					if active.Load() {
						rig.fake.Advance(time.Second)
					}
				}}
			return bus.NewKeyValue(kv.Legacy(), step, kv.Streams())
		})))
	rig.caughtUp()
	active.Store(true)
	sent := rig.fake.Now().Add(roleCopyCheckInterval)
	rig.advance("original S send", roleCopyCheckInterval)
	result := rig.attempt("comparison with later B0/B1")
	if result.outcome != roleCheckEqual || !result.report.CompletedAt.Equal(sent) || !rig.fake.Now().Equal(sent.Add(2*time.Second)) {
		t.Fatalf("comparison used later bracket time: %+v now %v original send %v", result, rig.fake.Now(), sent)
	}
}

func TestQuietPurgedRoleTailStillCertifiesFullCompletion(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_kept", repairBaseNow)
		putRoleClaim(t, roles, "removed", "ses_removed", repairBaseNow)
	})
	if err := rig.roles.Delete("removed"); err != nil {
		t.Fatal(err)
	}
	rig.caughtUp()
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream("KV_"+bus.RoleClaimBucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.RoleClaimBucket + ".removed"}); err != nil {
		t.Fatal(err)
	}
	before := rig.reg.RoleClaimRepair()
	rig.clock.Set(repairBase.Add(20 * time.Second))
	if !rig.reg.roleWatcher.ReadAgain(rig.reg.roleWatcher.ReadPoint(), "quiet purged-tail control") {
		t.Fatal("full read refused")
	}
	after := rig.awaitRead(before)
	if !after.CompletedAt.Equal(rig.clock.Now()) || holderOf(rig.reg, "planner") != "ses_kept" || holderOf(rig.reg, "removed") != "" {
		t.Fatalf("purged-tail full read: %+v", after)
	}
}

func TestCertifiedSurplusTailComparisonRepairsPurgedClaim(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_kept", repairBaseNow)
		putRoleClaim(t, roles, "surplus", "ses_removed", repairBaseNow)
	})
	holdRoleWatcherLost(t, rig)
	if err := rig.roles.Delete("surplus"); err != nil {
		t.Fatal(err)
	}
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream("KV_"+bus.RoleClaimBucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.RoleClaimBucket + ".surplus"}); err != nil {
		t.Fatal(err)
	}
	before := rig.reg.RoleClaimRepair()
	if outcome := rig.check(rig.due()); outcome != roleCheckDiffers {
		t.Fatalf("certified quiet-tail comparison: %v", outcome)
	}
	after := rig.awaitRead(before)
	if holderOf(rig.reg, "surplus") != "" || after.TookOut != 1 || after.Err() != nil {
		t.Fatalf("surplus repair: %+v", after)
	}
}
