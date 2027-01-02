package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestARegistryActsOnNoRoleThatItsGuardRefuses(t *testing.T) {
	t.Parallel()
	const (
		role, free = "legion-controller", "legion-controller-free"
		holder     = "ses_guarded_holder"
		other      = "ses_guarded_other"
		machine    = "example-host"
	)
	refusal := errors.New("another program serves this role")
	topic := contracts.RoleTopicPrefix + role
	claimed := func(sessionID, role string) func(context.Context, *Registry, RoleClaim) error {
		return func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: sessionID, MachineID: machine, ClientInstanceID: roleClaimInstance, Role: role})
			return err
		}
	}
	for _, row := range []struct {
		name string
		act  func(ctx context.Context, reg *Registry, claim RoleClaim) error
	}{
		{"a claim of a held role", claimed(other, role)},
		{"a claim of its own role again", claimed(holder, role)},
		{"a claim of a free role", claimed(other, free)},
		{"a release", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.Remove(ctx, holder, []string{topic}, releasedByItsProcess, nil)
			return err
		}},
		{"a deregistration", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.Remove(ctx, holder, nil, RoleReleaseAuthority{Force: true}, nil)
			return err
		}},
		{"a release of a claim that was read before", func(ctx context.Context, reg *Registry, claim RoleClaim) error {
			_, err := reg.ReleaseUnrenewedRoleClaims(ctx, map[string]RoleClaim{role: claim})
			return err
		}},
		{"a claim given back", func(ctx context.Context, reg *Registry, claim RoleClaim) error {
			_, err := reg.RestoreRoleClaim(ctx, role, claim)
			return err
		}},
		{"a lookup", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.RoleClaim(ctx, role)
			return err
		}},
		{"a lookup at the leader", func(ctx context.Context, reg *Registry, _ RoleClaim) error {
			_, err := reg.RoleClaimFromLeader(ctx, role)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
			registerBeforeClaim(t, reg, other, machine)
			before := storedRoleClaim(t, reg, role)
			reg.GuardRoles(func(string) error { return refusal }, nil, nil)
			err := row.act(t.Context(), reg, before)
			reg.GuardRoles(nil, nil, nil)
			if !errors.Is(err, refusal) {
				t.Errorf("answered %v, want the guard's refusal", err)
			}
			if after := storedRoleClaim(t, reg, role); after.Revision != before.Revision {
				t.Errorf("the claim went from revision %d to %d, want it untouched", before.Revision, after.Revision)
			}
			if claim, err := reg.RoleClaimFromLeader(t.Context(), free); err != nil || claim.Revision != 0 {
				t.Errorf("the free role has the claim %+v (%v), want none", claim, err)
			}
		})
	}
	for _, row := range []struct {
		name string
		act  func(ctx context.Context, reg *Registry) (did int, err error)
	}{
		{"a renewal", func(ctx context.Context, reg *Registry) (int, error) {
			renewal, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, Interest{SessionID: holder, Topics: []string{topic}}, 0, nil, HolderStatement{})
			return len(renewal.Renewed), err
		}},
		{"a release of the roles that a rule refuses", func(ctx context.Context, reg *Registry) (int, error) {
			released, err := reg.ReleaseRefusedRoleClaims(ctx, holder, func(string) (bool, error) { return false, nil })
			return len(released.Released), err
		}},
		{"the reaper", func(ctx context.Context, reg *Registry) (int, error) {
			later := reg.now().Add(48 * time.Hour)
			reg.now = func() time.Time { return later }
			sweep, err := reg.ReapRoleClaims(ctx, func(string) bool { return false }, time.Hour, time.Minute)
			return sweep.Reaped + sweep.Skipped, err
		}},
	} {
		for _, refused := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, refused %t", row.name, refused), func(t *testing.T) {
				t.Parallel()
				reg := releasableRoleClaim(t, role, holder, roleClaimInstance)
				before := storedRoleClaim(t, reg, role)
				reg.GuardRoles(func(string) error {
					if refused {
						return refusal
					}
					return nil
				}, nil, nil)
				did, err := row.act(t.Context(), reg)
				reg.GuardRoles(nil, nil, nil)
				touched := storedRoleClaim(t, reg, role).Revision != before.Revision
				if err != nil || (did == 0) != refused || touched == refused {
					t.Errorf("did %d and touched the claim: %t (%v), want it passed over in silence only where the guard refuses", did, touched, err)
				}
			})
		}
	}
}

func TestTheReaperPassesOverAClaimThatItCannotReadOfARoleThatItsGuardRefuses(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			t.Parallel()
			reg, raw := unreadableRoleBucketRegistry(t, "ses_guarded_reaper", nil)
			storeRoleClaimsUnderRefusedKeys(t, raw, "ses_legacy_holder", []string{"a"})
			storeUndecodableRoleClaims(t, raw, "unreadable", 1)
			logs, logger := ownLogs()
			reg.log = logger
			want, stay := RoleClaimSweep{Reaped: 1, Skipped: 1}, 1
			if refused {
				want, stay = RoleClaimSweep{}, 2
				reg.GuardRoles(func(string) error { return errors.New("another program serves this role") }, nil, nil)
			}
			sweep, err := reg.ReapRoleClaims(t.Context(), func(string) bool { return false }, time.Hour, time.Minute)
			if err != nil || sweep != want {
				t.Errorf("the pass answered %+v (%v), want %+v", sweep, err, want)
			}
			if left, err := reg.roleClaimsUntil(t.Context()); err != nil || len(left) != stay {
				t.Errorf("the pass left %d claims (%v), want %d", len(left), err, stay)
			}
			if refused && logs.String() != "" {
				t.Errorf("the pass reported a role that another program serves:\n%s", logs)
			}
		})
	}
}
