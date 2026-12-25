package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testerDeregRole = "legion-controller"

// testerDeregKV runs afterRead once after the next bucket read of the key and beforeUpdate before
// the next compare-and-swaps of the interest bucket, one function per update.
type testerDeregKV struct {
	natsgo.KeyValue
	mu           sync.Mutex
	afterRead    func()
	beforeUpdate []func()
	staleKey     string
	stale        natsgo.KeyValueEntry
	staleOnce    bool
}

// staleFor answers the stored older entry for a direct get of key once armed, as a replica one
// write behind the leader can.
func (k *testerDeregKV) staleFor(key string) natsgo.KeyValueEntry {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stale != nil && key == k.staleKey {
		stale := k.stale
		if k.staleOnce {
			k.stale = nil
		}
		return stale
	}
	return nil
}

func (k *testerDeregKV) takeRead() func() {
	k.mu.Lock()
	defer k.mu.Unlock()
	f := k.afterRead
	k.afterRead = nil
	return f
}

func (k *testerDeregKV) takeUpdate() func() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.beforeUpdate) == 0 {
		return nil
	}
	f := k.beforeUpdate[0]
	k.beforeUpdate = k.beforeUpdate[1:]
	return f
}

func (k *testerDeregKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if stale := k.staleFor(key); stale != nil {
		if f := k.takeRead(); f != nil {
			f()
		}
		return stale, nil
	}
	entry, err := k.KeyValue.Get(key)
	if f := k.takeRead(); f != nil {
		f()
	}
	return entry, err
}

func (k *testerDeregKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &testerDeregJS{KeyValue: inner, kv: k}
}

type testerDeregJS struct {
	jetstream.KeyValue
	kv *testerDeregKV
}

func (j *testerDeregJS) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := j.KeyValue.Get(ctx, key)
	if f := j.kv.takeRead(); f != nil {
		f()
	}
	return entry, err
}

func (j *testerDeregJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if f := j.kv.takeUpdate(); f != nil {
		f()
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

type testerDeregRig struct {
	reg, other *Registry
	held       *holdingCache
	kv         *testerDeregKV
	lost       RoleClaim
}

// testerDeregSetup opens this listener's registry (its watcher behind a holding cache, its bucket
// behind testerDeregKV) and another listener's registry on the same server; registers holder with
// topics; then holder claims the role, between claims it at a later epoch and holder claims it again
// at a later one still, so holder's row holds the role's lane and a deregistration that states
// holder's first epoch finds the role superseded.
func testerDeregSetup(t *testing.T, holder, between string, topics ...string) *testerDeregRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	kvwatchtest.AwaitFollowing(t, "the registry's first read", reg.watcher)
	reg.watcher.End(testwait.Context(t))
	base := reg.watcher.KV()
	kv := &testerDeregKV{KeyValue: base.Legacy()}
	held := &holdingCache{Cache: interestCache{reg}}
	reg.watcher = kvwatch.New("interest registry", withTwin(kv, base), held, kvwatch.WithRequestWait(untilGiveUp(t)))
	reg.watcher.Start()
	kvwatchtest.AwaitFollowing(t, "the started watcher's read", reg.watcher)
	other := openRegistry(t, conn)
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, topics); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	claimRoleAs(t, reg, holder, "example-host", testerDeregRole, roleClaimInstance)
	lost := storedRoleClaim(t, reg, testerDeregRole)
	passHolderEpoch(t, reg, testerDeregRole)
	claimRoleAs(t, reg, between, "example-host", testerDeregRole, roleClaimSecondInstance)
	passHolderEpoch(t, reg, testerDeregRole)
	claimRoleAs(t, reg, holder, "example-host", testerDeregRole, roleClaimInstance)
	return &testerDeregRig{reg: reg, other: other, held: held, kv: kv, lost: lost}
}

func (rig *testerDeregRig) authority() RoleReleaseAuthority {
	return RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: HolderEpochs{testerDeregRole: rig.lost.HolderEpoch()}}
}

func (rig *testerDeregRig) subscribeElsewhere(t *testing.T, sessionID, topic string) {
	t.Helper()
	if _, err := rig.other.Upsert(Interest{SessionID: sessionID, MachineID: "example-host"}, []string{topic}); err != nil {
		t.Errorf("subscribe %s to %s through the other listener: %v", sessionID, topic, err)
	}
}

// writeDirect stores sessionID's row with topic added straight into the bucket, through no registry:
// the stored row's own fields, its topics with topic appended.
func (rig *testerDeregRig) writeDirect(t *testing.T, sessionID, topic string) {
	t.Helper()
	entry, err := rig.kv.KeyValue.Get(sessionID)
	if err != nil {
		t.Errorf("read %s's row: %v", sessionID, err)
		return
	}
	var row map[string]any
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Errorf("decode %s's row: %v", sessionID, err)
		return
	}
	topics, _ := row["topics"].([]any)
	row["topics"] = append(topics, topic)
	value, err := json.Marshal(row)
	if err != nil {
		t.Errorf("encode %s's row: %v", sessionID, err)
		return
	}
	if _, err := rig.kv.KeyValue.Put(sessionID, value); err != nil {
		t.Errorf("write %s's row with %s straight into the bucket: %v", sessionID, topic, err)
	}
}

func (rig *testerDeregRig) leaderTopics(t *testing.T, sessionID string) []string {
	t.Helper()
	row, _, err := rig.reg.readRow(testwait.Context(t), sessionID, readLeader)
	if err != nil {
		t.Fatalf("read %s's row from the leader: %v", sessionID, err)
	}
	return row.Topics
}

func (rig *testerDeregRig) cachedTopics(sessionID string) []string {
	rig.reg.mu.RLock()
	defer rig.reg.mu.RUnlock()
	row, _ := rig.reg.cache.Get(sessionID)
	return row.Topics
}

// The reviewer's lagging-copy instance of finding 3 (#13899 at d54e7a9d): the deregistration's write
// reads this listener's copy first. Where the copy holds only the kept lane (and the topic the other
// listener subscribed is only at the leader), the write must not return without removing that
// topic. Rows: the topic subscribed before the deregistration, with the copy lagging; the topic
// subscribed after its first read, with the copy lagging; X in the row and Y subscribed after the first
// read, the copy lagging (the copy holds [X, lane], so the write swaps at its revision, fails, and the
// retry reads the leader); the same two after-the-read rows with Y written straight into the bucket
// rather than through the other listener; and Y in the row, removed through this registry after the
// first read and then stored again elsewhere (through the other listener, or straight into the
// bucket), so this listener's copy holds the lane alone at the newer revision. Y subscribed before the deregistration with X in the row is the same as
// the first row (the bucket read refreshes the copy). Control: the copy current. Each row: after the
// deregistration the leader's row holds only the lane, and the role stays holder's.
func TestTesterAttack13899ALaggingCopyLeavesNoTopicTheLeaderHolds(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_lag"
		between = "ses_tester_dereg_between"
		topicX  = "notifications.team.tester-dereg-x"
		topicY  = "notifications.team.tester-dereg-y"
	)
	lane := contracts.RoleTopicPrefix + testerDeregRole
	for _, tc := range []struct {
		name          string
		first         []string
		lag, afterRow bool
		direct        bool
		restore       bool
	}{
		{"y_before_the_deregistration_copy_lagging", nil, true, false, false, false},
		{"y_after_the_first_read_copy_lagging", nil, true, true, false, false},
		{"copy_holds_x_not_y", []string{topicX}, true, false, false, false},
		{"x_in_the_row_y_after_the_first_read_copy_lagging", []string{topicX}, true, true, false, false},
		{"y_written_straight_to_the_bucket_after_the_first_read_copy_lagging", nil, true, true, true, false},
		{"x_in_the_row_y_written_straight_to_the_bucket_after_the_first_read", []string{topicX}, true, true, true, false},
		{"y_removed_here_then_subscribed_elsewhere_after_the_first_read", []string{topicY}, true, true, false, true},
		{"y_removed_here_then_written_straight_to_the_bucket_after_the_first_read", []string{topicY}, true, true, true, true},
		{"control_y_before_the_deregistration_copy_current", nil, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between, tc.first...)
			testwait.Eventually(t, "the copy to hold the lane", func() bool { return slices.Contains(rig.cachedTopics(holder), lane) })
			if tc.lag {
				apply := rig.held.holdApply(t, holder)
				defer apply.open()
			}
			if tc.afterRow {
				rig.kv.mu.Lock()
				store := func() { rig.subscribeElsewhere(t, holder, topicY) }
				if tc.direct {
					store = func() { rig.writeDirect(t, holder, topicY) }
				}
				rig.kv.afterRead = store
				if tc.restore {
					rig.kv.afterRead = func() {
						if _, err := rig.reg.Remove(testwait.Context(t), holder, []string{topicY}, RoleReleaseAuthority{}, nil); err != nil {
							t.Errorf("unsubscribe %s from %s through this registry: %v", holder, topicY, err)
						}
						store()
					}
				}
				rig.kv.mu.Unlock()
			} else {
				rig.subscribeElsewhere(t, holder, topicY)
				if !tc.lag {
					testwait.Eventually(t, "the copy to hold Y", func() bool { return slices.Contains(rig.cachedTopics(holder), topicY) })
				}
			}
			before := rig.cachedTopics(holder)
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, rig.authority(), nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			if tc.afterRow && rig.kv.takeRead() != nil {
				t.Fatalf("setup: the deregistration made no bucket read, so no subscribe landed after it")
			}
			after := rig.leaderTopics(t, holder)
			t.Logf("OBSERVE %s: the copy held %v at the deregistration; it answered superseded %v; the leader's row holds %v", tc.name, before, removal.Superseded, after)
			if !slices.Equal(removal.Superseded, []string{testerDeregRole}) {
				t.Fatalf("setup: the deregistration answered superseded %v, want [%s]", removal.Superseded, testerDeregRole)
			}
			if !slices.Equal(after, []string{lane}) {
				t.Errorf("after the deregistration the leader's row holds %v; want only the kept lane %s", after, lane)
			}
			assertRoleHolder(t, rig.reg, testerDeregRole, holder)
		})
	}
}

// Finding 3's compare-and-swap retries (#13899 at d54e7a9d): a topic the other listener subscribes
// just before the deregistration's compare-and-swap makes it fail; the retry must remove that topic
// too. Rows: one topic before the first swap; one before each of the first two swaps; the role's
// claim moving to another session just before the first swap (the claim takes the lane off the row,
// so the retry finds no kept lane and empties the row); the row made undecodable just before the
// first swap (reported). Each row checks the leader's row after the deregistration.
func TestTesterAttack13899ATopicSubscribedBeforeACompareAndSwapIsRemoved(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_cas"
		between = "ses_tester_dereg_cas_between"
		topicX  = "notifications.team.tester-dereg-cas-x"
		topicZ1 = "notifications.team.tester-dereg-cas-z1"
		topicZ2 = "notifications.team.tester-dereg-cas-z2"
	)
	lane := contracts.RoleTopicPrefix + testerDeregRole
	for _, tc := range []string{"one_topic_before_the_first_swap", "a_topic_before_each_of_two_swaps", "the_claim_moves_before_the_first_swap", "observe_undecodable_before_the_first_swap"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between, topicX)
			testwait.Eventually(t, "the copy to hold X and the lane", func() bool {
				topics := rig.cachedTopics(holder)
				return slices.Contains(topics, lane) && slices.Contains(topics, topicX)
			})
			want := []string{lane}
			wantHolder := holder
			hooks := []func(){}
			switch tc {
			case "one_topic_before_the_first_swap":
				hooks = append(hooks, func() { rig.subscribeElsewhere(t, holder, topicZ1) })
			case "a_topic_before_each_of_two_swaps":
				hooks = append(hooks, func() { rig.subscribeElsewhere(t, holder, topicZ1) }, func() { rig.subscribeElsewhere(t, holder, topicZ2) })
			case "the_claim_moves_before_the_first_swap":
				hooks = append(hooks, func() {
					passHolderEpoch(t, rig.other, testerDeregRole)
					claimRoleAs(t, rig.other, between, "example-host", testerDeregRole, roleClaimSecondInstance)
				})
				want, wantHolder = []string{}, between
			case "observe_undecodable_before_the_first_swap":
				hooks = append(hooks, func() {
					if _, err := rig.kv.KeyValue.Put(holder, []byte(undecodableInterestRecord)); err != nil {
						t.Errorf("store an undecodable row: %v", err)
					}
				})
			}
			rig.kv.mu.Lock()
			rig.kv.beforeUpdate = hooks
			rig.kv.mu.Unlock()
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, rig.authority(), nil)
			left := rig.kv.takeUpdate()
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			if left != nil {
				t.Fatalf("setup: the deregistration made fewer compare-and-swaps than the row's hooks")
			}
			if tc == "observe_undecodable_before_the_first_swap" {
				entry, getErr := rig.kv.KeyValue.Get(holder)
				stored := ""
				if getErr == nil {
					stored = string(entry.Value())
				}
				t.Logf("OBSERVE %s: superseded %v; the bucket holds %q (%v)", tc, removal.Superseded, stored, getErr)
				return
			}
			after := rig.leaderTopics(t, holder)
			t.Logf("OBSERVE %s: superseded %v; the leader's row holds %v", tc, removal.Superseded, after)
			if !slices.Equal(after, want) {
				t.Errorf("after the deregistration the leader's row holds %v; want %v", after, want)
			}
			if tc == "the_claim_moves_before_the_first_swap" {
				t.Logf("OBSERVE %s: %s's row holds %v", tc, between, rig.leaderTopics(t, between))
			}
			assertRoleHolder(t, rig.reg, testerDeregRole, wantHolder)
		})
	}
}

// The kept-lane deregistration's undecodable rows (#13899 at 64c3e1af, the reviewer's (2) and (3)).
// Rows: after the deregistration's first read, a manifest that names no layout is stored and this
// listener's watcher applies it (the copy evicts the row), the apply of the next write is held,
// another writer stores [lane, Y], and direct gets keep answering the damaged manifest (a replica one
// write behind): Y must be removed; control: direct gets answer current. A value this build cannot
// decode stored after the first read and left at the leader: with a kept lane it is left as it is;
// with no kept lane (the deregistration states the claim's current epoch) the row is deleted.
func TestTesterAttack13899AnUndecodableRowSeenFirstFromTheCopy(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_undecodable"
		between = "ses_tester_dereg_undecodable_between"
		topicY  = "notifications.team.tester-dereg-undecodable-y"
		garbage = "not a json interest record"
	)
	lane := contracts.RoleTopicPrefix + testerDeregRole
	for _, tc := range []struct {
		name             string
		manifest, stale  bool
		garbage, current bool
	}{
		{name: "damaged_manifest_evicted_direct_get_one_write_behind", manifest: true, stale: true},
		{name: "control_damaged_manifest_evicted_direct_get_current", manifest: true},
		{name: "undecodable_at_the_leader_with_a_kept_lane", garbage: true},
		{name: "undecodable_at_the_leader_with_no_kept_lane", garbage: true, current: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between)
			testwait.Eventually(t, "the copy to hold the lane", func() bool { return slices.Contains(rig.cachedTopics(holder), lane) })
			before, err := rig.kv.KeyValue.Get(holder)
			if err != nil {
				t.Fatalf("setup: read %s's row: %v", holder, err)
			}
			authority := rig.authority()
			if tc.current {
				authority = RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: HolderEpochs{testerDeregRole: storedRoleClaim(t, rig.reg, testerDeregRole).HolderEpoch()}}
			}
			var damaged natsgo.KeyValueEntry
			rig.kv.mu.Lock()
			rig.kv.afterRead = func() {
				value := []byte(garbage)
				if tc.manifest {
					value = append([]byte(`{"chunked":null,`), before.Value()[1:]...)
				}
				if _, err := rig.kv.KeyValue.Put(holder, value); err != nil {
					t.Errorf("store the undecodable value under %s: %v", holder, err)
					return
				}
				testwait.Eventually(t, "the copy to evict the row", func() bool {
					rig.reg.mu.RLock()
					defer rig.reg.mu.RUnlock()
					_, ok := rig.reg.cache.Get(holder)
					return !ok
				})
				if !tc.manifest {
					return
				}
				damaged, _ = rig.kv.KeyValue.Get(holder)
				apply := rig.held.holdApply(t, holder)
				t.Cleanup(apply.open)
				var row map[string]any
				if err := json.Unmarshal(before.Value(), &row); err != nil {
					t.Errorf("decode %s's row: %v", holder, err)
					return
				}
				topics, _ := row["topics"].([]any)
				row["topics"] = append(topics, topicY)
				value, err := json.Marshal(row)
				if err == nil {
					_, err = rig.kv.KeyValue.Put(holder, value)
				}
				if err != nil {
					t.Errorf("store %s's row with %s: %v", holder, topicY, err)
				}
				if tc.stale {
					rig.kv.mu.Lock()
					rig.kv.staleKey, rig.kv.stale = holder, damaged
					rig.kv.mu.Unlock()
				}
			}
			rig.kv.mu.Unlock()
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, authority, nil)
			rig.kv.mu.Lock()
			rig.kv.stale = nil
			rig.kv.mu.Unlock()
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			if rig.kv.takeRead() != nil {
				t.Fatalf("setup: the deregistration made no bucket read")
			}
			stored, getErr := rig.kv.KeyValue.Get(holder)
			var value string
			if getErr == nil {
				value = string(stored.Value())
			}
			t.Logf("OBSERVE %s: superseded %v; the bucket answers %q (%v)", tc.name, removal.Superseded, value, getErr)
			switch {
			case tc.manifest:
				if after := rig.leaderTopics(t, holder); !slices.Equal(after, []string{lane}) {
					t.Errorf("after the deregistration the leader's row holds %v; want only the kept lane %s", after, lane)
				}
			case tc.current:
				if len(removal.Superseded) != 0 {
					t.Fatalf("setup: the deregistration answered superseded %v, want none", removal.Superseded)
				}
				if !errors.Is(getErr, natsgo.ErrKeyNotFound) {
					t.Errorf("with no kept lane the undecodable row reads %q (%v); want it deleted", value, getErr)
				}
			default:
				if getErr != nil || value != garbage {
					t.Errorf("with a kept lane the undecodable row reads %q (%v); want it left as it was", value, getErr)
				}
			}
		})
	}
}

// The reviewer's two-role order (#13899 at 64c3e1af): the session holds roles A and B, each at an
// epoch newer than the one its deregistration states; the deregistration's first direct get is one
// write behind and holds only A's lane and an ordinary topic, and this listener's role watcher has not
// applied B's claims, so the release weighs only A; the leader's row holds both lanes. B's claim
// still stands, so B's lane must stay. Control: the first read current and the role watcher current,
// so both lanes are seen and both weighed.
func TestTesterAttack13899AFirstReadOneWriteBehindKeepsALaneItDidNotSee(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_two_roles"
		between = "ses_tester_dereg_two_roles_between"
		roleB   = "legion-reviewer"
		topicX  = "notifications.team.tester-dereg-two-roles-x"
	)
	laneA, laneB := contracts.RoleTopicPrefix+testerDeregRole, contracts.RoleTopicPrefix+roleB
	const topicZ = "notifications.team.tester-dereg-two-roles-z"
	for _, tc := range []struct {
		name         string
		behind, late bool
	}{
		{"first_read_one_write_behind_and_b_unapplied", true, false},
		{"the_same_with_an_ordinary_topic_stored_after_the_first_read", true, true},
		{"control_first_read_and_role_view_current", false, false},
	} {
		name, behind := tc.name, tc.behind
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between, topicX)
			testwait.Eventually(t, "the copy to hold lane A", func() bool { return slices.Contains(rig.cachedTopics(holder), laneA) })
			beforeB, err := rig.kv.KeyValue.Get(holder)
			if err != nil {
				t.Fatalf("setup: read %s's row: %v", holder, err)
			}
			if behind {
				gate := make(chan struct{})
				var once sync.Once
				open := func() { once.Do(func() { close(gate) }) }
				t.Cleanup(open)
				rig.reg.roleWatcher.Stop()
				rig.reg.roleWatcher = kvwatch.New("role claims", rig.reg.roles(), gatedRoleClaims{r: rig.reg, hold: func(key string) {
					if key == roleB {
						<-gate
					}
				}})
				rig.reg.roleWatcher.Start()
				waitFor(t, func() bool { return servableView(rig.reg) })
			}
			claimRoleAs(t, rig.other, holder, "example-host", roleB, roleClaimInstance)
			lostB := storedRoleClaim(t, rig.other, roleB)
			passHolderEpoch(t, rig.other, roleB)
			claimRoleAs(t, rig.other, between, "example-host", roleB, roleClaimSecondInstance)
			passHolderEpoch(t, rig.other, roleB)
			claimRoleAs(t, rig.other, holder, "example-host", roleB, roleClaimInstance)
			testwait.Eventually(t, "this listener's copy to hold both lanes", func() bool {
				topics := rig.cachedTopics(holder)
				return slices.Contains(topics, laneA) && slices.Contains(topics, laneB)
			})
			if behind {
				rig.kv.mu.Lock()
				rig.kv.staleKey, rig.kv.stale, rig.kv.staleOnce = holder, beforeB, true
				if tc.late {
					rig.kv.afterRead = func() { rig.writeDirect(t, holder, topicZ) }
				}
				rig.kv.mu.Unlock()
			}
			authority := RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: HolderEpochs{testerDeregRole: rig.lost.HolderEpoch(), roleB: lostB.HolderEpoch()}}
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, authority, nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			after := rig.leaderTopics(t, holder)
			t.Logf("OBSERVE %s: the first read held %v; superseded %v; the leader's row holds %v", name, testerRowOf(t, beforeB), removal.Superseded, after)
			if !slices.Contains(after, laneB) {
				t.Errorf("after the deregistration the leader's row holds %v; want %s, whose claim by %s stands", after, laneB, holder)
			}
			if slices.Contains(after, topicX) || slices.Contains(after, topicZ) {
				t.Errorf("after the deregistration the leader's row holds %v; want no ordinary topic (%s, %s)", after, topicX, topicZ)
			}
			if !slices.Contains(after, laneA) {
				t.Errorf("after the deregistration the leader's row holds %v; want the superseded lane %s", after, laneA)
			}
			assertRoleHolder(t, rig.other, roleB, holder)
		})
	}
}

func testerRowOf(t *testing.T, entry natsgo.KeyValueEntry) []string {
	t.Helper()
	var row struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("decode a row: %v", err)
	}
	return row.Topics
}

// A kept-only leader row (#13899, ec069ae0): the holder's row at the leader holds only the superseded
// role's lane. Rows: the row is that lane alone throughout; the deregistration's first direct get is
// one write behind and still holds an ordinary topic X that another writer removed. The lane must stay,
// and X must not come back.
func TestTesterAttack13899AKeptOnlyLeaderRowKeepsTheLane(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_kept_only"
		between = "ses_tester_dereg_kept_only_between"
		topicX  = "notifications.team.tester-dereg-kept-only-x"
	)
	lane := contracts.RoleTopicPrefix + testerDeregRole
	for _, staleX := range []bool{false, true} {
		name := "the_lane_alone_throughout"
		if staleX {
			name = "first_read_one_write_behind_still_holds_x"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var topics []string
			if staleX {
				topics = []string{topicX}
			}
			rig := testerDeregSetup(t, holder, between, topics...)
			testwait.Eventually(t, "the copy to hold the lane", func() bool { return slices.Contains(rig.cachedTopics(holder), lane) })
			if staleX {
				withX, err := rig.kv.KeyValue.Get(holder)
				if err != nil {
					t.Fatalf("setup: read %s's row: %v", holder, err)
				}
				if _, err := rig.other.Remove(testwait.Context(t), holder, []string{topicX}, RoleReleaseAuthority{}, nil); err != nil {
					t.Fatalf("setup: unsubscribe %s from %s through the other registry: %v", holder, topicX, err)
				}
				rig.kv.mu.Lock()
				rig.kv.staleKey, rig.kv.stale, rig.kv.staleOnce = holder, withX, true
				rig.kv.mu.Unlock()
			}
			before := rig.leaderTopics(t, holder)
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, rig.authority(), nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			after := rig.leaderTopics(t, holder)
			t.Logf("OBSERVE %s: the leader held %v; superseded %v; the leader's row holds %v", name, before, removal.Superseded, after)
			if !slices.Equal(before, []string{lane}) {
				t.Fatalf("setup: the leader held %v before the deregistration, want only %s", before, lane)
			}
			if !slices.Equal(after, []string{lane}) {
				t.Errorf("after the deregistration the leader's row holds %v; want only the kept lane %s", after, lane)
			}
			assertRoleHolder(t, rig.reg, testerDeregRole, holder)
		})
	}
}

// The reviewer's scan-fallback order (#13899 at b7a7386f): holder holds role A, superseded (the
// deregistration states A's lost epoch), and claims role B through the other listener. The
// deregistration's first direct get is one write behind: it holds A's lane and an ordinary topic X,
// not B's lane, which the leader's row holds. In the scan rows this listener's role claim view cannot
// be served (its watcher stopped), so the release weighs A from the first read and then scans the role
// bucket (releaseAllRoleClaimsByScan), which judges B. Rows by B's claim and the epoch stated for B:
// holder's claim stands and the deregistration states its epoch, or no epoch, so B is released and its
// lane goes; holder lost B and took it back and the lost epoch is stated, so B is superseded and its
// lane stays; B's stored claim cannot be decoded, so the scan does not judge B and its lane stays. (A
// claim of B by another session takes B's lane off holder's row, so no row has another holder.)
// Controls: the view current, where B is weighed through the view. Each row: X goes and A's lane
// stays.
func TestTesterAttack13899TheScanFallbackJudgesALaneTheFirstReadMissed(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_scan"
		between = "ses_tester_dereg_scan_between"
		roleB   = "legion-reviewer"
		topicX  = "notifications.team.tester-dereg-scan-x"
	)
	laneA, laneB := contracts.RoleTopicPrefix+testerDeregRole, contracts.RoleTopicPrefix+roleB
	for _, tc := range []struct {
		name        string
		scan        bool
		takenBy     []string
		stated      string
		undecodable bool
		laneKept    bool
		bHolder     string
		superseded  []string
	}{
		{name: "scan_b_stands_epoch_stated", scan: true, stated: "current", superseded: []string{testerDeregRole}},
		{name: "scan_b_stands_no_epoch_stated", scan: true, superseded: []string{testerDeregRole}},
		{name: "scan_b_lost_and_taken_back", scan: true, takenBy: []string{between, holder}, stated: "lost", laneKept: true, bHolder: holder, superseded: []string{testerDeregRole, roleB}},
		{name: "scan_b_claim_undecodable", scan: true, undecodable: true, laneKept: true, superseded: []string{testerDeregRole}},
		{name: "control_view_b_stands_epoch_stated", stated: "current", superseded: []string{testerDeregRole}},
		{name: "control_view_b_lost_and_taken_back", takenBy: []string{between, holder}, stated: "lost", laneKept: true, bHolder: holder, superseded: []string{testerDeregRole, roleB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between, topicX)
			testwait.Eventually(t, "the copy to hold lane A", func() bool { return slices.Contains(rig.cachedTopics(holder), laneA) })
			beforeB, err := rig.kv.KeyValue.Get(holder)
			if err != nil {
				t.Fatalf("setup: read %s's row: %v", holder, err)
			}
			claimRoleAs(t, rig.other, holder, "example-host", roleB, roleClaimInstance)
			lostB := storedRoleClaim(t, rig.other, roleB)
			for _, claimant := range tc.takenBy {
				instance := roleClaimSecondInstance
				if claimant == holder {
					instance = roleClaimInstance
				}
				passHolderEpoch(t, rig.other, roleB)
				claimRoleAs(t, rig.other, claimant, "example-host", roleB, instance)
			}
			current := storedRoleClaim(t, rig.other, roleB)
			if tc.undecodable {
				if _, err := rig.other.roles().Put(roleB, []byte(`{"holder_session_id":""}`)); err != nil {
					t.Fatalf("setup: store an undecodable claim of %s: %v", roleB, err)
				}
			}
			testwait.Eventually(t, "this listener's copy to hold both lanes", func() bool {
				topics := rig.cachedTopics(holder)
				return slices.Contains(topics, laneA) && slices.Contains(topics, laneB)
			})
			if tc.scan {
				rig.reg.roleWatcher.Stop()
				rig.reg.roleWatcher = kvwatch.New("role claims", rig.reg.roles(), gatedRoleClaims{r: rig.reg})
				if err := rig.reg.RoleViewErr(); err == nil {
					t.Fatalf("setup: the stopped role watcher's view still answers, so the release would take no scan")
				}
			} else {
				want := []string{testerDeregRole}
				if current.HolderSessionID == holder {
					want = []string{testerDeregRole, roleB}
				}
				waitForHeld(t, rig.reg, holder, want...)
			}
			if slices.Contains(testerRowOf(t, beforeB), laneB) {
				t.Fatalf("setup: the stale first read %v already holds %s", testerRowOf(t, beforeB), laneB)
			}
			rig.kv.mu.Lock()
			rig.kv.staleKey, rig.kv.stale, rig.kv.staleOnce = holder, beforeB, true
			rig.kv.mu.Unlock()
			epochs := HolderEpochs{testerDeregRole: rig.lost.HolderEpoch()}
			switch tc.stated {
			case "current":
				epochs[roleB] = current.HolderEpoch()
			case "lost":
				epochs[roleB] = lostB.HolderEpoch()
			}
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: epochs}, nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			after := rig.leaderTopics(t, holder)
			standing, claimErr := rig.other.RoleClaimFromLeader(testwait.Context(t), roleB)
			t.Logf("OBSERVE %s: the first read held %v; superseded %v; the leader's row holds %v; B's claim at the leader: holder %q revision %d (%v)",
				tc.name, testerRowOf(t, beforeB), removal.Superseded, after, standing.HolderSessionID, standing.Revision, claimErr)
			if got := slices.Sorted(slices.Values(removal.Superseded)); !slices.Equal(got, tc.superseded) {
				t.Errorf("the deregistration answered %v superseded, want %v", got, tc.superseded)
			}
			if slices.Contains(after, laneB) != tc.laneKept {
				t.Errorf("after the deregistration the leader's row holds %v; want %s kept: %v", after, laneB, tc.laneKept)
			}
			if slices.Contains(after, topicX) || !slices.Contains(after, laneA) {
				t.Errorf("after the deregistration the leader's row holds %v; want %s kept and %s gone", after, laneA, topicX)
			}
			if !tc.undecodable && claimErr == nil && standing.HolderSessionID != tc.bHolder {
				t.Errorf("after the deregistration B's claim at the leader names %q, want %q", standing.HolderSessionID, tc.bHolder)
			}
		})
	}
}

// The reviewer's folded-twin order (#13899 at b7a7386f): holder holds the project role PUB.lead,
// superseded (the deregistration states the epoch it lost), and PRIV.lead, whose claim stands and is
// released. Interest.Remove cuts by oneInterest, which folds notifications.role.PUB.lead and
// notifications.role.PRIV.lead to the same legacy twin. Rows: the first read is one write behind and
// misses PRIV.lead's lane (the role view names holder its holder); the first read is current and holds
// both lanes. Control: holder never claims PRIV.lead. Each row: the leader's final row keeps
// PUB.lead's lane (superseded, so the route's role_refusals names it) and A's lane, and holds neither
// PRIV.lead's lane nor the ordinary topic X.
func TestTesterAttack13899TheReleasedTwinOfASupersededLaneLeavesItStanding(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_twin"
		between = "ses_tester_dereg_twin_between"
		topicX  = "notifications.team.tester-dereg-twin-x"
	)
	pubKey, privKey := RoleClaimKeyOf("PUB.lead"), RoleClaimKeyOf("PRIV.lead")
	laneA := contracts.RoleTopicPrefix + testerDeregRole
	lanePub, lanePriv := contracts.RoleTopicPrefix+"PUB.lead", contracts.RoleTopicPrefix+"PRIV.lead"
	if oneInterest(lanePub) != oneInterest(lanePriv) {
		t.Fatalf("setup: %s folds to %s and %s to %s, so the case does not reach a shared twin", lanePub, oneInterest(lanePub), lanePriv, oneInterest(lanePriv))
	}
	for _, tc := range []struct {
		name        string
		priv, stale bool
	}{
		{"priv_lane_missed_by_the_first_read", true, true},
		{"first_read_current_with_both_lanes", true, false},
		{"control_no_priv_lane", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregSetup(t, holder, between, topicX)
			claimRoleAs(t, rig.reg, holder, "example-host", "PUB.lead", roleClaimInstance)
			lostPub := storedRoleClaim(t, rig.reg, pubKey)
			passHolderEpoch(t, rig.reg, pubKey)
			claimRoleAs(t, rig.reg, between, "example-host", "PUB.lead", roleClaimSecondInstance)
			passHolderEpoch(t, rig.reg, pubKey)
			claimRoleAs(t, rig.reg, holder, "example-host", "PUB.lead", roleClaimInstance)
			testwait.Eventually(t, "the copy to hold A's and PUB.lead's lanes", func() bool {
				topics := rig.cachedTopics(holder)
				return slices.Contains(topics, laneA) && slices.Contains(topics, lanePub)
			})
			beforePriv, err := rig.kv.KeyValue.Get(holder)
			if err != nil {
				t.Fatalf("setup: read %s's row: %v", holder, err)
			}
			wantHeld := []string{pubKey, testerDeregRole}
			epochs := HolderEpochs{testerDeregRole: rig.lost.HolderEpoch(), pubKey: lostPub.HolderEpoch()}
			if tc.priv {
				claimRoleAs(t, rig.other, holder, "example-host", "PRIV.lead", roleClaimInstance)
				epochs[privKey] = storedRoleClaim(t, rig.other, privKey).HolderEpoch()
				wantHeld = append(wantHeld, privKey)
				testwait.Eventually(t, "this listener's copy to hold PRIV.lead's lane", func() bool { return slices.Contains(rig.cachedTopics(holder), lanePriv) })
			}
			slices.Sort(wantHeld)
			waitForHeld(t, rig.reg, holder, wantHeld...)
			if tc.stale {
				rig.kv.mu.Lock()
				rig.kv.staleKey, rig.kv.stale, rig.kv.staleOnce = holder, beforePriv, true
				rig.kv.mu.Unlock()
			}
			before := rig.leaderTopics(t, holder)
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: epochs}, nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			after := rig.leaderTopics(t, holder)
			firstRead := "current (the leader's row)"
			if tc.stale {
				firstRead = fmt.Sprint(testerRowOf(t, beforePriv))
			}
			t.Logf("OBSERVE %s: the leader held %v; the first read held %s; superseded %v; the leader's row holds %v",
				tc.name, before, firstRead, removal.Superseded, after)
			if !slices.Contains(removal.Superseded, pubKey) {
				t.Errorf("the deregistration answered %v superseded, want %s among them", removal.Superseded, pubKey)
			}
			if !slices.Contains(after, lanePub) {
				t.Errorf("after the deregistration the leader's row holds %v; want the superseded lane %s", after, lanePub)
			}
			if !slices.Contains(after, laneA) {
				t.Errorf("after the deregistration the leader's row holds %v; want the superseded lane %s", after, laneA)
			}
			if slices.Contains(after, lanePriv) || slices.Contains(after, topicX) {
				t.Errorf("after the deregistration the leader's row holds %v; want neither the released lane %s nor %s", after, lanePriv, topicX)
			}
		})
	}
}

// testerDeregBareSetup is testerDeregSetup without role A: holder registered with topics and no claim.
func testerDeregBareSetup(t *testing.T, holder string, topics ...string) *testerDeregRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	kvwatchtest.AwaitFollowing(t, "the registry's first read", reg.watcher)
	reg.watcher.End(testwait.Context(t))
	base := reg.watcher.KV()
	kv := &testerDeregKV{KeyValue: base.Legacy()}
	held := &holdingCache{Cache: interestCache{reg}}
	reg.watcher = kvwatch.New("interest registry", withTwin(kv, base), held, kvwatch.WithRequestWait(untilGiveUp(t)))
	reg.watcher.Start()
	kvwatchtest.AwaitFollowing(t, "the started watcher's read", reg.watcher)
	other := openRegistry(t, conn)
	if _, err := reg.Upsert(Interest{SessionID: holder, MachineID: "example-host"}, topics); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	return &testerDeregRig{reg: reg, other: other, held: held, kv: kv}
}

// The ec069ae0 rule where the first read holds no superseded lane (#13899 at b7a7386f): "keep every
// role lane whose role was not weighed". holder is registered with an ordinary topic X and claims role
// B through the other listener, loses it to another session and takes it back; the deregistration
// states B's first epoch. The first read is one write behind and holds X alone; the leader's row holds X
// and B's lane. Rows: this listener's role view has applied none of B's claims (B is not weighed; its
// claim stands); the view current (B is weighed through the view and found superseded). Controls: the
// first read current with the view lagging, so B is weighed from its lane and found superseded; holder
// never claims B, so the row is emptied. Each row: X goes; B's lane stays.
func TestTesterAttack13899AnUnweighedLaneWhereTheFirstReadHoldsNoSupersededLane(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_tester_dereg_bare"
		between = "ses_tester_dereg_bare_between"
		roleB   = "legion-reviewer"
		topicX  = "notifications.team.tester-dereg-bare-x"
	)
	laneB := contracts.RoleTopicPrefix + roleB
	for _, tc := range []struct {
		name                      string
		takenBack, stale, viewLag bool
		claims                    bool
		want                      []string
	}{
		{name: "taken_back_view_lagging_first_read_stale", claims: true, takenBack: true, stale: true, viewLag: true, want: []string{laneB}},
		{name: "taken_back_view_current_first_read_stale", claims: true, takenBack: true, stale: true, want: []string{laneB}},
		{name: "control_taken_back_view_lagging_first_read_current", claims: true, takenBack: true, viewLag: true, want: []string{laneB}},
		{name: "control_no_claim", want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testerDeregBareSetup(t, holder, topicX)
			testwait.Eventually(t, "the copy to hold X", func() bool { return slices.Contains(rig.cachedTopics(holder), topicX) })
			beforeB, err := rig.kv.KeyValue.Get(holder)
			if err != nil {
				t.Fatalf("setup: read %s's row: %v", holder, err)
			}
			if tc.viewLag {
				gate := make(chan struct{})
				var once sync.Once
				t.Cleanup(func() { once.Do(func() { close(gate) }) })
				rig.reg.roleWatcher.Stop()
				rig.reg.roleWatcher = kvwatch.New("role claims", rig.reg.roles(), gatedRoleClaims{r: rig.reg, hold: func(key string) {
					if key == roleB {
						<-gate
					}
				}})
				rig.reg.roleWatcher.Start()
				waitFor(t, func() bool { return servableView(rig.reg) })
			}
			epochs := HolderEpochs{}
			if tc.claims {
				claimRoleAs(t, rig.other, holder, "example-host", roleB, roleClaimInstance)
				epochs[roleB] = storedRoleClaim(t, rig.other, roleB).HolderEpoch()
				passHolderEpoch(t, rig.other, roleB)
				claimRoleAs(t, rig.other, between, "example-host", roleB, roleClaimSecondInstance)
				if tc.takenBack {
					passHolderEpoch(t, rig.other, roleB)
					claimRoleAs(t, rig.other, holder, "example-host", roleB, roleClaimInstance)
				}
				testwait.Eventually(t, "this listener's copy to hold B's lane", func() bool { return slices.Contains(rig.cachedTopics(holder), laneB) })
				if !tc.viewLag {
					waitForHeld(t, rig.reg, holder, roleB)
				}
			}
			if held, err := rig.reg.RolesHeldBy(holder); tc.viewLag && (err != nil || len(held) != 0) {
				t.Fatalf("setup: the role view names %s the holder of %v, %v; want none, so the release weighs B only from a lane its first read holds", holder, held, err)
			}
			if tc.stale {
				rig.kv.mu.Lock()
				rig.kv.staleKey, rig.kv.stale, rig.kv.staleOnce = holder, beforeB, true
				rig.kv.mu.Unlock()
			}
			before := rig.leaderTopics(t, holder)
			removal, err := rig.reg.Remove(testwait.Context(t), holder, nil, RoleReleaseAuthority{ClientInstanceID: roleClaimInstance, HolderEpochs: epochs}, nil)
			if err != nil {
				t.Fatalf("deregister %s: %v", holder, err)
			}
			after := rig.leaderTopics(t, holder)
			standing, claimErr := rig.other.RoleClaimFromLeader(testwait.Context(t), roleB)
			firstRead := "current (the leader's row)"
			if tc.stale {
				firstRead = fmt.Sprint(testerRowOf(t, beforeB))
			}
			t.Logf("OBSERVE %s: the leader held %v; the first read held %s; superseded %v; the leader's row holds %v; B's claim names %q (%v)",
				tc.name, before, firstRead, removal.Superseded, after, standing.HolderSessionID, claimErr)
			if got := slices.Sorted(slices.Values(after)); !slices.Equal(got, tc.want) {
				t.Errorf("after the deregistration the leader's row holds %v; want %v", got, tc.want)
			}
		})
	}
}
