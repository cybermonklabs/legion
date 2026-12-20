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

// The start's whole read of a registry whose role claim snapshot is disqualified completes: it
// fills a usable copy and counts as a completed whole read that repaired nothing, the first of its
// epoch, yet nothing has shown the copy complete, so the report carries no time and no age, and
// Err reports the repair late rather than fresh. The check loop started then compares at once,
// with no interval waited: its earliest wait is that attempt's own deadline. That comparison,
// uncertified too, fails and publishes nothing; its retry five seconds later, certified, shows the
// copy complete at its own send with no further whole read, and the age counts from that send.
func TestUncertifiedFirstRoleReadIsComparedAtOnceAndFreshOnlyOnceCertified(t *testing.T) {
	t.Parallel()
	var reject atomic.Bool
	reject.Store(true)
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) { putRoleClaim(t, roles, "planner", "ses_live", repairBaseNow) }, roleCheckSeams{},
		WithRoleClaimWatch(kvwatch.WithHandleWrapper(func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(kv.Legacy(), roleSnapshotControl{KeyValue: kv.WatchHandle(), reject: reject.Load}, kv.Streams())
		})))
	started := rig.reg.RoleClaimRepair()
	if started.Completed != 1 || started.PutBack != 0 || started.TookOut != 0 || !started.CompletedAt.IsZero() || started.Age != 0 || started.Err() == nil {
		t.Fatalf("after the uncertified start's read the report is %+v with the error %v, want one whole read completed that counted nothing, no time, no age and an error",
			started, started.Err())
	}
	if holderOf(rig.reg, "planner") != "ses_live" || rig.reg.RoleViewErr() != nil {
		t.Fatalf("after the uncertified start's read the copy names %q for planner (view error %v), want the usable ses_live", holderOf(rig.reg, "planner"), rig.reg.RoleViewErr())
	}

	if armed := rig.fake.AwaitArmed(t, "the check loop's first attempt, or its first wait", 1); armed[0].Sub(rig.fake.Now()) > roleCopyCheckDeadline {
		t.Fatalf("the check loop of a copy never shown complete armed %v first, want its first attempt at once, bound by its %s deadline", armed, roleCopyCheckDeadline)
	}
	failed := rig.attempt("the immediate comparison of the uncertified copy")
	if failed.outcome != roleCheckFailed || failed.err == nil || !failed.report.CompletedAt.IsZero() || failed.report.Completed != started.Completed || failed.report.Err() == nil {
		t.Fatalf("the uncertified comparison found %v (%v) and left the report %+v, want it failed with no time published", failed.outcome, failed.err, failed.report)
	}

	rig.fake.AwaitArmedAt(t, "the failed comparison's retry", rig.fake.Now().Add(kvwatch.RereadDelay))
	reject.Store(false)
	rig.advance("the failed comparison's retry", kvwatch.RereadDelay)
	shown := rig.fake.Now()
	recovered := rig.attempt("the certified comparison")
	if recovered.outcome != roleCheckEqual || !recovered.report.CompletedAt.Equal(shown) || recovered.report.Age != 0 ||
		recovered.report.Completed != started.Completed || recovered.report.Err() != nil {
		t.Fatalf("the certified comparison found %v and left the report %+v (%v), want the copy shown complete at its send %s with no further whole read",
			recovered.outcome, recovered.report, recovered.report.Err(), shown)
	}
	rig.fake.Advance(30 * time.Second)
	if report := rig.reg.RoleClaimRepair(); !report.CompletedAt.Equal(shown) || report.Age != 30*time.Second || report.Err() != nil {
		t.Fatalf("30 s after the certified comparison the report is %+v (%v), want the copy last shown complete at %s, 30 s ago", report, report.Err(), shown)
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
