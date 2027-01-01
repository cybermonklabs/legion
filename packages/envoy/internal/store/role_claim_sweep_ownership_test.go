package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestTheDeregistrationSweepLeavesEveryClaimAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create the interest bucket: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	reg := openRegistry(t, conn)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const (
		ownWrite     = "sweep-own-write"
		takenBefore  = "sweep-taken-before"
		takenDuring  = "sweep-taken-during"
		otherHolder  = "ses_sweep_other_holder"
		recordsTopic = "notifications.chat"
	)
	gated := map[string]bool{ownWrite: true, takenBefore: true, takenDuring: true}
	gate := make(chan struct{})
	var openOnce sync.Once
	open := func() { openOnce.Do(func() { close(gate) }) }
	t.Cleanup(open)
	reg.roleWatcher.Stop()
	reg.roleWatcher = kvwatch.New("role claims", reg.roles(), gatedRoleClaims{r: reg, hold: func(key string) {
		if gated[key] {
			<-gate
		}
	}})
	reg.roleWatcher.Start()
	waitFor(t, func() bool { return servableView(reg) })

	claimAndDropTheTopic := func(t *testing.T, session, role string) {
		t.Helper()
		if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "m1"}, []string{recordsTopic}); err != nil {
			t.Fatalf("store %s's interest record: %v", session, err)
		}
		claimRoleAs(t, reg, session, "m1", role, roleClaimInstance)
		if holder := holderOf(reg, role); holder != session {
			t.Fatalf("the view names %q the holder of %s after %s's own claim write, want %s", holder, role, session, session)
		}
		if _, err := reg.removeInterestTopics(context.Background(), session, []string{contracts.RoleTopicPrefix + role}, nil); err != nil {
			t.Fatalf("take %s's topic off %s's record: %v", role, session, err)
		}
	}

	t.Run("a claim the registry wrote after the view's last read of the bucket is released", func(t *testing.T) {
		const session = "ses_sweep_own_write"
		claimAndDropTheTopic(t, session, ownWrite)

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s): %v", session, err)
		}
		assertRoleHolder(t, reg, ownWrite, "")
		if holder := holderOf(reg, ownWrite); holder != "" {
			t.Fatalf("the view still names %q the holder of %s after its release", holder, ownWrite)
		}
		assertInterestTopicsForSession(t, reg, session)
	})

	t.Run("a claim the view still names the session's that another session has taken is kept", func(t *testing.T) {
		const session = "ses_sweep_taken_before"
		claimAndDropTheTopic(t, session, takenBefore)
		revision := putRoleClaim(t, rawRoles, takenBefore, otherHolder, reg.now)
		if holder := holderOf(reg, takenBefore); holder != session {
			t.Fatalf("the view names %q the holder of %s, want the stale %s: the gate did not hold the delivery and the case tests nothing", holder, takenBefore, session)
		}

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s): %v", session, err)
		}
		assertRoleHolder(t, reg, takenBefore, otherHolder)
		entry, err := rawRoles.Get(takenBefore)
		if err != nil {
			t.Fatalf("read %s's claim after the deregistration: %v", takenBefore, err)
		}
		if entry.Revision() != revision {
			t.Fatalf("%s's claim is at revision %d after the deregistration, want the %d %s wrote", takenBefore, entry.Revision(), revision, otherHolder)
		}
		assertInterestTopicsForSession(t, reg, session)
	})

	t.Run("a claim another session takes between the sweep's read and its delete is kept", func(t *testing.T) {
		const session = "ses_sweep_taken_during"
		claimAndDropTheTopic(t, session, takenDuring)
		counting := countRoleBucketCalls(t, reg, &sweepRoleKeyValue{beforeFirstDelete: func(key string) {
			if key != takenDuring {
				return
			}
			if _, err := rawRoles.Put(key, []byte(`{"holder_session_id":"`+otherHolder+`"}`)); err != nil {
				t.Errorf("land %s's claim on %s under the sweep's delete: %v", otherHolder, key, err)
			}
		}})

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s) lost its conditional delete to a claim that landed under it: %v, want the loss read as the race it is", session, err)
		}
		if _, deletes := counting.callsOn(takenDuring); deletes != 1 {
			t.Fatalf("the sweep made %d Deletes on %s, want the one it lost", deletes, takenDuring)
		}
		assertRoleHolder(t, reg, takenDuring, otherHolder)
		assertInterestTopicsForSession(t, reg, session)
	})
}

func TestTheSweepsThatReadFromOneScanKeepAClaimTakenUnderTheirDelete(t *testing.T) {
	t.Parallel()
	const otherHolder = "ses_race_other_holder"

	landClaimUnderTheFirstDelete := func(t *testing.T, raw natsgo.KeyValue, role string) (func(key string), func() uint64) {
		t.Helper()
		var (
			mu       sync.Mutex
			revision uint64
		)
		hook := func(key string) {
			if key != role {
				t.Errorf("the sweep's first delete fell on %s, want %s, the role the claim lands on", key, role)
				return
			}
			landed, err := raw.Put(key, []byte(`{"holder_session_id":"`+otherHolder+`"}`))
			if err != nil {
				t.Errorf("land %s's claim on %s under the sweep's delete: %v", otherHolder, key, err)
				return
			}
			mu.Lock()
			revision = landed
			mu.Unlock()
		}
		return hook, func() uint64 {
			mu.Lock()
			defer mu.Unlock()
			return revision
		}
	}

	assertTheNewHoldersClaimStands := func(t *testing.T, raw natsgo.KeyValue, role string, want uint64) {
		t.Helper()
		entry, err := raw.Get(role)
		if err != nil {
			t.Fatalf("read %s's claim after the sweep: %v, want the claim %s took under the delete", role, err, otherHolder)
		}
		claim, err := DecodeRoleClaim(entry.Value())
		if err != nil {
			t.Fatalf("decode %s's claim after the sweep: %v", role, err)
		}
		if claim.HolderSessionID != otherHolder {
			t.Fatalf("%s is held by %q after the sweep, want the %s that took it under the delete", role, claim.HolderSessionID, otherHolder)
		}
		if entry.Revision() != want {
			t.Fatalf("%s's claim is at revision %d after the sweep, want the %d %s wrote", role, entry.Revision(), want, otherHolder)
		}
	}

	t.Run("the role reaper keeps an expired claim another session took under its delete and reaps the one that did not change", func(t *testing.T) {
		t.Parallel()
		const expired = "ses_reaper_race_expired"
		taken, unchanged := "reap-race-a-taken-over", "reap-race-b-unchanged"
		reg, rawRoles, _ := smallRoleBucketRegistry(t, expired, []string{taken, unchanged})
		hook, takenRevision := landClaimUnderTheFirstDelete(t, rawRoles, taken)
		counting := countRoleBucketCalls(t, reg, &sweepRoleKeyValue{beforeFirstDelete: hook})

		sweep, err := reg.ReapRoleClaims(context.Background(), func(holder string) bool { return holder != expired }, 0, 0)
		if err != nil {
			t.Fatalf("a reaper pass that lost one conditional delete to a claim landing under it: %v, want the loss read as the race it is", err)
		}
		if want := (RoleClaimSweep{Reaped: 1}); sweep != want {
			t.Fatalf("the pass = %+v, want %+v: %s reaped and %s left to the session that took it", sweep, want, unchanged, taken)
		}
		if _, deletes := counting.callsOn(taken); deletes != 1 {
			t.Fatalf("the pass made %d Deletes on %s, want the one it lost", deletes, taken)
		}
		assertTheNewHoldersClaimStands(t, rawRoles, taken, takenRevision())
		assertRoleHolder(t, reg, unchanged, "")
	})

	t.Run("the deregistration's fallback keeps a claim another session took under its delete and releases the one that did not change", func(t *testing.T) {
		t.Parallel()
		const session = "ses_sweep_race_held"
		taken, unchanged := "fallback-race-a-taken-over", "fallback-race-b-unchanged"
		reg, rawRoles, _ := smallRoleBucketRegistry(t, session, []string{taken, unchanged})
		hook, takenRevision := landClaimUnderTheFirstDelete(t, rawRoles, taken)
		countRoleBucketCalls(t, reg, &sweepRoleKeyValue{beforeFirstDelete: hook})

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s) lost its conditional delete to a claim that landed under it: %v, want the loss read as the race it is", session, err)
		}
		assertTheNewHoldersClaimStands(t, rawRoles, taken, takenRevision())
		assertRoleHolder(t, reg, unchanged, "")
		assertInterestTopicsForSession(t, reg, session)
	})
}

func TestTheDeregistrationSweepFreesOnlyTheClaimsTheDeregisteringProcessHolds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create the interest bucket: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	reg := openRegistry(t, conn)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const (
		session  = "ses_sweep_by_process"
		held     = "sweep-process-held"
		unnamed  = "sweep-process-unnamed"
		recorded = "notifications.chat"
	)
	putRenewedRoleClaim(t, rawRoles, held, session, roleClaimInstance, reg.now())
	putRoleClaim(t, rawRoles, unnamed, session, reg.now)
	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "m1"}, []string{recorded}); err != nil {
		t.Fatalf("store %s's interest record: %v", session, err)
	}
	waitForHeld(t, reg, session, held, unnamed)

	if _, err := reg.Remove(testwait.Context(t), session, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, nil); err != nil {
		t.Fatalf("a second process's deregistration of %s: %v", session, err)
	}
	assertRoleHolder(t, reg, held, session)
	assertRoleHolder(t, reg, unnamed, session)
	assertInterestTopicsForSession(t, reg, session)

	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "m1"}, []string{recorded}); err != nil {
		t.Fatalf("register %s's interests again: %v", session, err)
	}
	waitForHeld(t, reg, session, held, unnamed)
	if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("the holder's own deregistration of %s: %v", session, err)
	}
	assertRoleHolder(t, reg, held, "")
	assertRoleHolder(t, reg, unnamed, session)
	assertInterestTopicsForSession(t, reg, session)
}

func TestTheFallbackJudgesAnAbsentStatedRoleInClaimKeyOrder(t *testing.T) {
	t.Parallel()
	const holder, hidden, before, after = "ses_scan_statement", "PRIV.lead", "AAA.lead", "ZZZ.lead"
	unread := errors.New("the private-project list cannot be read")
	for _, occupied := range []bool{false, true} {
		name := "free"
		if occupied {
			name = "held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, raw := unreadableRoleBucketRegistry(t, holder, []string{before, after})
			if occupied {
				putRenewedRoleClaim(t, raw, hidden, "ses_hidden_holder", roleClaimInstance, reg.now())
			}
			last := storedRoleClaim(t, reg, after)
			hiddenBefore, err := reg.RoleClaim(t.Context(), hidden)
			if err != nil {
				t.Fatal(err)
			}
			var asked []string
			_, err = reg.Remove(t.Context(), holder, nil, RoleReleaseAuthority{
				ClientInstanceID: roleClaimInstance,
				Stated:           NewHolderStatement(HolderEpochs{hidden: 1, "AAB.zero": 0}, nil),
				Rule: func(role string) (bool, error) {
					asked = append(asked, role)
					return false, unread
				},
			}, nil)
			if !errors.Is(err, unread) || !slices.Equal(asked, []string{hidden}) {
				t.Errorf("the fallback answered %v and judged %v, want the unread rule once for %s", err, asked, hidden)
			}
			assertClaimFreed(t, reg, before)
			if stood := storedRoleClaim(t, reg, after); !reflect.DeepEqual(stood, last) {
				t.Errorf("the claim after the hidden key is %+v, want unchanged %+v", stood, last)
			}
			hiddenAfter, err := reg.RoleClaim(t.Context(), hidden)
			if err != nil || !reflect.DeepEqual(hiddenAfter, hiddenBefore) {
				t.Errorf("the hidden claim is %+v with %v, want unchanged %+v", hiddenAfter, err, hiddenBefore)
			}
			assertInterestTopicsForSession(t, reg, holder, "notifications.chat")
		})
	}
	for _, row := range []struct {
		name     string
		keepLane bool
	}{
		{name: "scanned-and-stated/current"},
		{name: "already-weighed/current", keepLane: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg, _ := unreadableRoleBucketRegistry(t, holder, []string{before, after})
			claimRoleAs(t, reg, holder, "m1", hidden, roleClaimInstance)
			if !row.keepLane {
				if _, err := reg.removeInterestTopics(t.Context(), holder, []string{contracts.RoleTopicPrefix + hidden}, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := reg.RoleViewErr(); err == nil {
				t.Fatal("the role claim view can be served, so the deregistration would not use the fallback")
			}
			wantTopics := []string{"notifications.chat"}
			if row.keepLane {
				wantTopics = append(wantTopics, contracts.RoleTopicPrefix+hidden)
			}
			assertInterestTopicsForSession(t, reg, holder, wantTopics...)
			claim := storedRoleClaim(t, reg, hidden)
			if claim.HolderEpoch() == 0 {
				t.Fatal("the own claim carries no epoch to state")
			}
			asked := map[string]int{}
			judgedAgain := errors.New("the fallback judged the same claim key again")
			removal, err := reg.Remove(t.Context(), holder, nil, RoleReleaseAuthority{
				ClientInstanceID: roleClaimInstance,
				Stated:           NewHolderStatement(HolderEpochs{hidden: claim.HolderEpoch()}, nil),
				Rule: func(role string) (bool, error) {
					if role != hidden {
						t.Errorf("the rule was asked about %s, want %s", role, hidden)
					}
					asked[role]++
					if asked[role] > 1 {
						return false, judgedAgain
					}
					return true, nil
				},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(removal.Superseded) != 0 || len(removal.Removed) != 0 {
				t.Errorf("the deregistration answered %+v, want no refusal or named removals", removal)
			}
			for _, role := range []string{before, hidden, after} {
				assertClaimFreed(t, reg, role)
			}
			assertInterestTopicsForSession(t, reg, holder)
			if asked[hidden] != 1 {
				t.Errorf("the fallback judged %s %d times, want once", hidden, asked[hidden])
			}
		})
	}
}

type leaderUnreadRoleKV struct {
	natsgo.KeyValue
	read bus.KeyValue
	role string
}

func (kv leaderUnreadRoleKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return nil, errLeaderUnread
	}
	return kv.read.NewestFromLeader(ctx, key)
}

// A deregistration that scans the role bucket reads a stated role's claim from the leader only where
// the scan found it held by the request's own session. So where that read fails, a role hidden from
// the request answers alike whether another session holds it or it is free, and as a request that
// states nothing: by a rule that refuses the role, or by a holder the request may not see. The
// session's own claim still answers the failed read and stands, since its epoch was not compared.
// Control: a read of each stated role that the scan found fails both rows of another session.
func TestTheFallbackReadsTheLeaderForTheSessionsOwnClaimAlone(t *testing.T) {
	t.Parallel()
	const holder, other, hidden, before, after = "ses_scan_leader_read", "ses_scan_leader_read_other", "PRIV.lead", "AAA.lead", "ZZZ.lead"
	ownAlone := func(_ context.Context, session string) bool { return session == holder }
	for _, hides := range []struct {
		name  string
		holds bool
		shown HolderShown
	}{
		{"a rule that refuses the role", false, nil},
		{"a holder the request may not see", true, ownAlone},
	} {
		for _, claimant := range []struct{ name, session string }{{"free", ""}, {"held by another session", other}, {"held by the session itself", holder}} {
			t.Run(hides.name+"/"+claimant.name, func(t *testing.T) {
				t.Parallel()
				deregister := func(epochs HolderEpochs) (*Registry, RoleClaim, InterestRemoval, error) {
					t.Helper()
					reg, raw := unreadableRoleBucketRegistry(t, holder, []string{before, after})
					if claimant.session != "" {
						putRenewedRoleClaim(t, raw, hidden, claimant.session, roleClaimInstance, reg.now())
					}
					stood, err := reg.RoleClaim(t.Context(), hidden)
					if err != nil {
						t.Fatal(err)
					}
					read := reg.roleKV
					reg.roleKV = bus.NewKeyValue(leaderUnreadRoleKV{KeyValue: read.Legacy(), read: read, role: hidden}, read.WatchHandle(), read.Streams())
					removal, err := reg.Remove(t.Context(), holder, nil, RoleReleaseAuthority{
						ClientInstanceID: roleClaimInstance,
						Stated:           NewHolderStatement(epochs, hides.shown),
						Rule:             func(string) (bool, error) { return hides.holds, nil },
					}, nil)
					reg.roleKV = read
					return reg, stood, removal, err
				}

				reg, stood, stated, err := deregister(HolderEpochs{hidden: 1})

				left, readErr := reg.RoleClaim(t.Context(), hidden)
				if readErr != nil || !reflect.DeepEqual(left, stood) {
					t.Errorf("after the deregistration the claim of %s is %+v with %v, want %+v untouched", hidden, left, readErr, stood)
				}
				if claimant.session == holder {
					if !errors.Is(err, errLeaderUnread) {
						t.Errorf("the deregistration over the session's own claim answered %+v with %v, want the leader's failed read: the claim's epoch was not compared", stated, err)
					}
					return
				}
				_, _, unstated, unstatedErr := deregister(nil)
				if err != nil || unstatedErr != nil || !reflect.DeepEqual(stated, unstated) {
					t.Errorf("the deregistration answered %+v with %v stating an epoch and %+v with %v stating none, want one answer: whether %s is claimed is not the request's to learn", stated, err, unstated, unstatedErr, hidden)
				}
				assertClaimFreed(t, reg, before)
				assertClaimFreed(t, reg, after)
			})
		}
	}
}
