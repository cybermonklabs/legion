package store

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// afterGetKeyValue reads the real bucket, then runs after once before it returns the answer it
// read: the answer of a claim read made before a concurrent claim landed, which reaches its caller
// after that claim did. update, when it is set, stands in for the bucket's own Update.
type afterGetKeyValue struct {
	natsgo.KeyValue
	leader bus.KeyValue
	after  func()
	update func(string, []byte, uint64) (uint64, error)
}

func (kv *afterGetKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	after := kv.after
	kv.after = nil
	if after != nil {
		after()
	}
	return entry, err
}

func (kv *afterGetKeyValue) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	after := kv.after
	kv.after = nil
	if after != nil {
		after()
	}
	return entry, err
}

func (kv *afterGetKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if kv.update != nil {
		return kv.update(key, value, revision)
	}
	return kv.KeyValue.Update(key, value, revision)
}

// A claim that wrote nothing takes the role's lane topic back off its session's interest record,
// and it decides that on a read of the claim. One interest record serves every process of a
// session, so another process of the same session can claim the role while that read is in flight:
// the rollback must not leave the claim that stands without its topic. The first control is a
// claim that wrote nothing with no winner, whose topic the rollback removes; the second is a winner
// that landed before the rollback's read, which the rollback reads and leaves alone.
func TestAFailedClaimsRollbackKeepsTheTopicOfASameSessionClaimThatLandedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"control: a claim that wrote nothing with no winner loses its topic",
		"control: a same-session winner before the rollback's read keeps its topic",
		"a same-session winner that lands while the rollback's read is in flight keeps its topic",
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			reg, _, _, _ := clockedColdRegistry(t)
			const role, a, b = "rollback-race", "ses_rollback_race_a", "ses_rollback_race_b"
			registerBeforeClaim(t, reg, a, "machine")
			registerBeforeClaim(t, reg, b, "machine")
			if _, _, err := reg.SetRole(a, "machine", role, false); err != nil {
				t.Fatal(err)
			}
			// b's claims change the role's holder, which waits for the clock to pass a's epoch.
			passHolderEpoch(t, reg, role)
			wrapped := &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}
			reg.roleKV = withTwin(wrapped, reg.roleKV)
			win := func() {
				if _, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: b, MachineID: "machine", Role: role, ClientInstanceID: "winner"}); err != nil {
					t.Fatalf("the same-session winner's claim: %v", err)
				}
				if !holdsTopic(t, reg, b, role) {
					t.Fatal("control: the winner's claim landed without its topic")
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			refusal := errors.New("the failed claim writes nothing")
			_, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{
				SessionID: b, MachineID: "machine", Role: role, ClientInstanceID: "loser",
				BeforeTry: func(context.Context, RoleClaim) error {
					switch scenario {
					case "control: a same-session winner before the rollback's read keeps its topic":
						win()
					case "a same-session winner that lands while the rollback's read is in flight keeps its topic":
						wrapped.after = win
					}
					cancel()
					return refusal
				},
			})
			if !errors.Is(err, refusal) {
				t.Fatalf("the failed claim = %v, want its refusal", err)
			}
			stood := storedRoleClaim(t, reg, role)
			topic := holdsTopic(t, reg, b, role)
			wantTopic := scenario != "control: a claim that wrote nothing with no winner loses its topic"
			if topic != wantTopic {
				t.Fatalf("the claim that stands names %s (process %q); %s's record holds the role's topic: %t, want %t",
					stood.HolderSessionID, stood.ClientInstanceID, b, topic, wantTopic)
			}
		})
	}
}

// The same race on the other failure path: an outright claim whose write met a real conflict and
// whose context then ended, while a claim of another process of the same session lands during the
// rollback's read of the claim.
func TestAContendedClaimsRollbackKeepsTheTopicOfASameSessionClaimThatLandedMeanwhile(t *testing.T) {
	t.Parallel()
	reg, _, _, _ := clockedColdRegistry(t)
	const role, a, b = "rollback-race-contended", "ses_rollback_race_a", "ses_rollback_race_b"
	registerBeforeClaim(t, reg, a, "machine")
	registerBeforeClaim(t, reg, b, "machine")
	if _, _, err := reg.SetRole(a, "machine", role, false); err != nil {
		t.Fatal(err)
	}
	// b's claims change the role's holder, which waits for the clock to pass a's epoch.
	passHolderEpoch(t, reg, role)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wrapped := &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}
	reg.roleKV = withTwin(wrapped, reg.roleKV)
	conflicts := 0
	wrapped.update = func(key string, value []byte, revision uint64) (uint64, error) {
		wrapped.update = nil
		// A real competing write moves the revision, so the claim's own update meets the
		// server's conflict and not one this wrapper made.
		if _, err := wrapped.KeyValue.Update(key, []byte(a), revision); err != nil {
			t.Fatal(err)
		}
		next, err := wrapped.KeyValue.Update(key, value, revision)
		if !errors.Is(err, natsgo.ErrKeyExists) {
			t.Fatalf("control: the competing write did not make the claim's update conflict: %v", err)
		}
		conflicts++
		wrapped.after = func() {
			if _, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: b, MachineID: "machine", Role: role, ClientInstanceID: "winner"}); err != nil {
				t.Fatal(err)
			}
			if !holdsTopic(t, reg, b, role) {
				t.Fatal("control: the winner's claim landed without its topic")
			}
		}
		cancel()
		return next, err
	}
	_, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: b, MachineID: "machine", Role: role, ClientInstanceID: "loser"})
	stood := storedRoleClaim(t, reg, role)
	if conflicts != 1 || err == nil || stood.HolderSessionID != b || stood.ClientInstanceID != "winner" {
		t.Fatalf("the schedule did not run: conflicts %d, the failed claim's error %v, the claim that stands %s (process %q)",
			conflicts, err, stood.HolderSessionID, stood.ClientInstanceID)
	}
	if !holdsTopic(t, reg, b, role) {
		t.Fatalf("the contended claim's rollback removed the topic the same-session claim that stands holds")
	}
}

// unstoredWinKeyValue is the role bucket whose next claim write first lands another claimant's
// claim through win, so the write loses its compare-and-swap, and whose next leader read after that
// loss answers before, the record both claimants read: the read a bucket of more than one copy can
// answer at once after it refused a write while the write that beat it was still being replicated,
// since its leader stores that write only once a quorum holds it
// (testnats.Cluster.HoldReplicatingWrite). Every other call is the bucket's own; leader is the
// bucket's handle, which every other leader read goes to.
type unstoredWinKeyValue struct {
	natsgo.KeyValue
	leader    bus.KeyValue
	win       func()
	before    natsgo.KeyValueEntry
	staleNext bool
	served    int
}

func (kv *unstoredWinKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	return kv.writing(func() (uint64, error) { return kv.KeyValue.Update(key, value, revision) })
}

// writing sends write, an update through this handle or its jetstream twin (unstoredWinJS), after
// win has landed the other claim when it has not yet, and arms the stale read after a write that
// failed.
func (kv *unstoredWinKeyValue) writing(write func() (uint64, error)) (uint64, error) {
	if win := kv.win; win != nil {
		kv.win = nil
		win()
	}
	revision, err := write()
	if err != nil {
		kv.staleNext = true
	}
	return revision, err
}

func (kv *unstoredWinKeyValue) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.staleNext {
		kv.staleNext = false
		kv.served++
		return kv.before, nil
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// A soft claim that loses its write to another claimant is refused naming the claim that stands,
// the one that beat it, even where its first read after the loss answers the record both read: a
// bucket of more than one copy refuses a write while the write that won is still being replicated,
// before its leader stores that write. The loser reads the claim from the leader until it holds a
// record past the one its write was conditional on, so it never names the holder both claimants
// took the role from - here a holder the loser itself stated it may supersede.
func TestASoftClaimThatLosesToAWriteItsLeaderHasNotStoredNamesTheWinner(t *testing.T) {
	t.Parallel()
	reg, _, _, _ := clockedColdRegistry(t)
	const role, seed, winner, loser = "soft-unstored-win", "ses_unstored_seed", "ses_unstored_winner", "ses_unstored_loser"
	// A claim merges its lane topic only into a row its claimant registered, so without these rows
	// the loser's topic check below would hold whatever the claim did.
	for _, session := range []string{seed, winner, loser} {
		registerBeforeClaim(t, reg, session, "machine")
	}
	if _, _, err := reg.SetRole(seed, "machine", role, false); err != nil {
		t.Fatal(err)
	}
	// Both claims change the role's holder, which waits for the clock to pass the seed's epoch.
	passHolderEpoch(t, reg, role)
	before, err := reg.roleKV.NewestFromLeader(context.Background(), role)
	if err != nil {
		t.Fatalf("read the seed's claim from the leader: %v", err)
	}
	wrapped := &unstoredWinKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV, before: before}
	reg.roleKV = withTwin(wrapped, reg.roleKV)
	wrapped.win = func() {
		if _, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{SessionID: winner, MachineID: "machine", Role: role, ClientInstanceID: "winner"}); err != nil {
			t.Errorf("the winner's claim: %v", err)
		}
	}

	_, _, err = reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: loser, MachineID: "machine", Role: role, ClientInstanceID: "loser",
		Soft: true, Supersedable: []string{seed},
	})

	stood := storedRoleClaim(t, reg, role)
	if wrapped.served != 1 || stood.HolderSessionID != winner {
		t.Fatalf("the schedule did not run: %d stale leader reads served, the claim that stands names %q, want 1 and %s", wrapped.served, stood.HolderSessionID, winner)
	}
	var held *ErrRoleHeld
	if !errors.As(err, &held) || held.Holder != winner || held.HolderEpoch != stood.HolderEpoch() {
		t.Fatalf("the losing soft claim = %v (%+v), want *ErrRoleHeld naming %s at epoch %d", err, held, winner, stood.HolderEpoch())
	}
	if holdsTopic(t, reg, loser, role) {
		t.Fatalf("the losing soft claim left %s's record holding the role's topic", loser)
	}
}
