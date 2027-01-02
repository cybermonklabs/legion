package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrRoleMoved is the error of a claim or a release that does not count: the role's group has moved to or from the
// other program since. Its caller does it again at the side that serves the role now.
var ErrRoleMoved = errors.New("the role's group moved meanwhile")

// RoleCutoffOf reads the number of the cutoff that the role bucket has for a group, 0 where none stands.
type RoleCutoffOf func(ctx context.Context, group contracts.CutoffGroup) (uint64, error)

// RoleNotes says who serves the group of a role.
type RoleNotes func(role string) (rolelease.GroupNote, error)

// RoleSight is what a registry goes by in an act for a role. The number of its cutoff is the highest one of the groups
// CutoffOf.
type RoleSight struct {
	rolelease.GroupSight
	CutoffOf []contracts.CutoffGroup
}

// RoleMoves says for this registry where a role is served while its group can move between two programs.
type RoleMoves interface {
	MayGoOn(ctx context.Context, act rolelease.Act, role string, cutoff RoleCutoffOf) (RoleSight, error)
	Cutoff(ctx context.Context, group contracts.CutoffGroup) (uint64, error)
	Notes(ctx context.Context) RoleNotes
	Unsure(role string, cause error) error
}

func (r *Registry) moves() RoleMoves {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleMoves
}

func (r *Registry) unguardedRoles() bus.KeyValue {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleKV
}

type roleWritten func(standing RoleClaim) rolelease.Written

func writtenClaim(claim RoleClaim) roleWritten {
	return func(standing RoleClaim) rolelease.Written {
		switch {
		case standing.Revision == claim.Revision:
			return rolelease.WrittenStands
		case !standing.HandedBack && standing.HolderSessionID == claim.HolderSessionID && standing.ClientInstanceID == claim.ClientInstanceID:
			return rolelease.WrittenRenewed
		}
		return rolelease.WrittenReplaced
	}
}

func writtenRelease(released RoleClaim) roleWritten {
	return func(standing RoleClaim) rolelease.Written {
		if standing.Revision == 0 || standing.HandedBack && standing.sameGrant(released) {
			return rolelease.WrittenStands
		}
		return rolelease.WrittenReplaced
	}
}

type roleStanding struct {
	claim    RoleClaim
	looked   bool
	replaced bool
}

func (r *Registry) inTurn(ctx context.Context, act rolelease.Act, role string, write func() (roleWritten, error)) (roleStanding, error) {
	moves := r.moves()
	if moves == nil {
		_, err := write()
		return roleStanding{}, err
	}
	before, err := moves.MayGoOn(ctx, act, role, moves.Cutoff)
	if err != nil {
		return roleStanding{}, err
	}
	written, err := write()
	if err != nil {
		return roleStanding{}, err
	}
	if written == nil {
		return roleStanding{}, r.stillServes(ctx, role)
	}
	standing, _, _, err := readRoleRecordFromLeaderOf(ctx, r.unguardedRoles(), role)
	if err != nil {
		return roleStanding{}, moves.Unsure(role, err)
	}
	looked, err := judgeRole(ctx, act, role, before, written(standing), moves.Cutoff, func() RoleNotes { return moves.Notes(ctx) })
	switch looked {
	case rolelease.LookedDone, rolelease.LookedReplaced:
		return roleStanding{claim: standing, looked: true, replaced: looked == rolelease.LookedReplaced}, nil
	case rolelease.LookedAgain:
		return roleStanding{}, fmt.Errorf("role %s: %w", DiagnosticName(role), ErrRoleMoved)
	}
	return roleStanding{}, moves.Unsure(role, err)
}

func (r *Registry) stillServes(ctx context.Context, role string) error {
	moves := r.moves()
	if moves == nil {
		return nil
	}
	_, err := moves.MayGoOn(ctx, rolelease.ActAnswer, role, moves.Cutoff)
	return err
}

func judgeRole(ctx context.Context, act rolelease.Act, role string, before RoleSight, record rolelease.Written, cutoff RoleCutoffOf, notes func() RoleNotes) (rolelease.Looked, error) {
	after := rolelease.GroupSight{Cutoff: rolelease.Cutoff{Known: true}}
	for _, group := range before.CutoffOf {
		number, err := cutoff(ctx, group)
		if err != nil {
			return rolelease.LookedUnknown, fmt.Errorf("read the cutoff of role %s: %w", DiagnosticName(role), err)
		}
		after.Cutoff.Number = max(after.Cutoff.Number, number)
	}
	var unread error
	if act != rolelease.ActRenewal || after.Cutoff.Number == 0 {
		after.Note, unread = notes()(role)
	}
	return rolelease.Look(rolelease.LookInput{Act: act, Before: before.GroupSight, After: after, Record: record, Confirmed: true}), unread
}
