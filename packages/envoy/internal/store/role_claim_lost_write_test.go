package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAClaimWhoseWriteFailedIsSuccessOnlyForTheClaimantsOwnProcess(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_claiming_under_a_lost_write"
	)
	for name, tc := range map[string]struct {
		claimant string
		standing string
		granted  bool
	}{
		"the standing claim is the claimant's own process": {claimant: roleClaimInstance, standing: roleClaimInstance, granted: true},
		"a second process under the claimant's session id": {claimant: roleClaimInstance, standing: roleClaimSecondInstance},
		"a claimant that states no process":                {claimant: "", standing: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, raw, _, _ := clockedColdRegistry(t)
			registerBeforeClaim(t, reg, holder, "example-host")
			racing := &racingWriteOverNoEntry{KeyValue: raw}
			racing.beforeFirstWrite = func() {
				claimRoleAs(t, reg, holder, "example-host", role, tc.standing)
			}
			reg.roleKV = withTwin(racing, reg.roleKV)

			_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID:        holder,
				MachineID:        "example-host",
				ClientInstanceID: tc.claimant,
				Role:             role,
				Soft:             true,
			})

			if racing.writes == 0 {
				t.Fatalf("the claim never reached a conditional write, so it never raced")
			}
			if tc.granted {
				if err != nil {
					t.Fatalf("the claim lost its write to its own process's claim and answered %v, want the success it would have been had it won", err)
				}
			} else {
				var held *ErrRoleHeld
				if !errors.As(err, &held) {
					t.Fatalf("the claim lost its write to the claim of process %q and answered %v, want *ErrRoleHeld: it holds no role it was not granted", tc.standing, err)
				}
				if held.Role != role || held.Holder != holder {
					t.Fatalf("the refusal names role %q held by %q, want %q held by %q", held.Role, held.Holder, role, holder)
				}
			}
			stood := storedRoleClaim(t, reg, role)
			if stood.HolderSessionID != holder || stood.ClientInstanceID != tc.standing {
				t.Fatalf("the claim that stands is %+v, want %q's claim of process %q, exactly as the winner wrote it", stood, holder, tc.standing)
			}
			assertInterestTopicsForSession(t, reg, holder, contracts.RoleTopicPrefix+role)
		})
	}
}

func TestARefusedClaimWithNoTimeToTakeItsTopicBackSaysThatItsErrorNamesTheClaimant(t *testing.T) {
	t.Parallel()
	const role, holder, claimant = "no-time-for-cleanup", "ses_no_time_holder", "ses_no_time_claimant"
	reg, raw, _, fake := clockedColdRegistry(t)
	reg.timers = shownFakeClock{Fake: fake}
	fake.Set(time.Now().UTC())
	registerBeforeClaim(t, reg, claimant, "machine")
	storeRoleClaim(t, raw, role, RoleClaim{HolderSessionID: holder, ClaimedAt: fake.Now().UnixMilli()})
	wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: raw, leader: reg.roleKV}}
	wrapped.update = func(string, []byte, uint64) (uint64, error) {
		wrapped.beforeRead = func() { fake.Set(fake.Now().Add(claimCleanupWindow - time.Nanosecond)) }
		return 0, bus.ErrTooLarge
	}
	reg.roleKV = withTwin(wrapped, reg.roleKV)

	_, granted, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID: claimant, MachineID: "machine", Role: role, ClientInstanceID: roleClaimInstance,
	})

	var claimantRow *ClaimantRowError
	if granted.HolderSessionID != "" || !errors.As(err, &claimantRow) || !errors.Is(err, bus.ErrTooLarge) {
		t.Errorf("the refused claim answered %+v, %v; want no grant, its own refusal %v and a ClaimantRowError", granted, err, bus.ErrTooLarge)
	}
	row, _, readErr := reg.RefreshAtLeader(testwait.Context(t), claimant)
	if readErr != nil || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
		t.Errorf("the claimant's interests are %+v, %v; want the topic that the cleanup had no time to take back", row, readErr)
	}
}

func TestAClaimRecoversItsOwnGrantAfterTheAcknowledgementIsLost(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		name := "nonconditional"
		if conditional {
			name = "conditional"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const role, claimant = "lost-ack-own-grant", "ses_lost_ack_own_grant"
			reg, _, _, _ := clockedColdRegistry(t)
			registerBeforeClaim(t, reg, claimant, "example-host")
			const unrelated = "notifications.team.lost-ack"
			if _, err := reg.Upsert(Interest{SessionID: claimant, MachineID: "example-host"}, []string{unrelated}); err != nil {
				t.Fatal(err)
			}
			wrapped := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
			lostAck := errors.New("the stored grant's acknowledgement was lost")
			var attempted RoleClaim
			var storedRevision uint64
			writes := 0
			wrapped.update = func(key string, value []byte, revision uint64) (uint64, error) {
				writes++
				var err error
				attempted, err = DecodeRoleClaim(value)
				if err != nil {
					return 0, err
				}
				storedRevision, err = wrapped.KeyValue.Update(key, value, revision)
				if err != nil {
					return 0, err
				}
				return 0, lostAck
			}
			reg.roleKV = withTwin(wrapped, reg.roleKV)
			req := RoleClaimRequest{
				SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimInstance,
				Role: role, Soft: true,
			}
			if conditional {
				req.IfClaimRevision = new(uint64)
			}
			_, granted, err := reg.SetRoleWithPrevious(testwait.Context(t), req)
			if err != nil || writes != 1 || storedRevision == 0 || attempted.GrantID == "" ||
				granted.GrantID != attempted.GrantID || granted.Revision != storedRevision {
				t.Fatalf("the stored attempt %+v at %d after %d writes answered %+v, %v; want that exact grant recovered without another write",
					attempted, storedRevision, writes, granted, err)
			}
			standing, err := reg.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || standing.GrantID != attempted.GrantID || standing.Revision != storedRevision {
				t.Errorf("recovery changed the stored grant: %+v, %v; want grant %s at %d", standing, err, attempted.GrantID, storedRevision)
			}
			assertInterestTopicsForSession(t, reg, claimant, unrelated, contracts.RoleTopicPrefix+role)
		})
	}
}
