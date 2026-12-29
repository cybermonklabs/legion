package store

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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
