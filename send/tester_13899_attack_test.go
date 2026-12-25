package store

import (
	"context"
	"encoding/json"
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
