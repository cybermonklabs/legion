package store

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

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

type cleanupReadKeyValue struct {
	*afterGetKeyValue
	readErr error
}

func (kv *cleanupReadKeyValue) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.readErr != nil {
		return nil, kv.readErr
	}
	return kv.afterGetKeyValue.NewestFromLeader(ctx, key)
}

func (kv *cleanupReadKeyValue) RevisionFromLeader(ctx context.Context, key string, revision uint64) (natsgo.KeyValueEntry, error) {
	if kv.readErr != nil {
		return nil, kv.readErr
	}
	return kv.leader.GetRevisionFromLeader(ctx, key, revision)
}

type beforeCleanupWrite struct {
	before func()
}

func (s *beforeCleanupWrite) Inc(...[2]string) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
}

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

func TestAContendedClaimsRollbackKeepsTheTopicOfASameSessionClaimThatLandedMeanwhile(t *testing.T) {
	t.Parallel()
	reg, _, _, _ := clockedColdRegistry(t)
	const role, a, b = "rollback-race-contended", "ses_rollback_race_a", "ses_rollback_race_b"
	registerBeforeClaim(t, reg, a, "machine")
	registerBeforeClaim(t, reg, b, "machine")
	if _, _, err := reg.SetRole(a, "machine", role, false); err != nil {
		t.Fatal(err)
	}
	passHolderEpoch(t, reg, role)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wrapped := &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}
	reg.roleKV = withTwin(wrapped, reg.roleKV)
	conflicts := 0
	wrapped.update = func(key string, value []byte, revision uint64) (uint64, error) {
		wrapped.update = nil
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

func TestASoftClaimThatLosesToAWriteItsLeaderHasNotStoredNamesTheWinner(t *testing.T) {
	t.Parallel()
	reg, _, _, _ := clockedColdRegistry(t)
	const role, seed, winner, loser = "soft-unstored-win", "ses_unstored_seed", "ses_unstored_winner", "ses_unstored_loser"
	for _, session := range []string{seed, winner, loser} {
		registerBeforeClaim(t, reg, session, "machine")
	}
	if _, _, err := reg.SetRole(seed, "machine", role, false); err != nil {
		t.Fatal(err)
	}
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
