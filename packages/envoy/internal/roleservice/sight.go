package roleservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	errUntold    = errors.New("nobody can tell which side serves the role")
	errRegrouped = errors.New("the role came into another group meanwhile")
	errReplaced  = errors.New("another claim or a release came right after this claim")
)

type sight struct {
	role     rolelease.Role
	group    Group
	cutoff   rolelease.Cutoff
	atLeader bool
}

var ruleSides = map[Side]rolelease.Side{SideListener: rolelease.SideListener, SideService: rolelease.SideService}

func (g Group) leads() Side {
	if g.Side == SideMoving {
		return g.From
	}
	return g.Side
}

func (s sight) rules() rolelease.GroupSight {
	return rolelease.GroupSight{Cutoff: s.cutoff, Note: rolelease.GroupNote{
		Side: ruleSides[s.group.leads()], Stopped: s.group.Side == SideMoving, Unfinished: !s.group.StartedAt.IsZero(),
		Number: s.group.Number, AtLeader: s.atLeader,
	}}
}

func (e *Engine) goesOn(ctx context.Context, act rolelease.Act, s sight) (sight, error) {
	for {
		switch rolelease.RouteCall(act, rolelease.SideService, passedOn(ctx) != nil, s.rules()) {
		case rolelease.RouteServe:
			return s, nil
		case rolelease.RouteReadLeader:
			var err error
			if s, err = e.noteAtLeader(ctx, s); err != nil {
				return sight{}, err
			}
		case rolelease.RouteKeep:
			return sight{}, stopped{s.group.name}
		case rolelease.RouteSideChanged:
			passedOn(ctx).sideChanged(s.group.Number)
			return sight{}, ErrListenerServes
		case rolelease.RoutePassOn, rolelease.RouteTryAgain:
			return sight{}, ErrListenerServes
		default:
			return sight{}, fmt.Errorf("%w: the record of its group has the number %d, and its cutoff %d", errUntold, s.group.Number, s.cutoff.Number)
		}
	}
}

func (e *Engine) noteAtLeader(ctx context.Context, s sight) (sight, error) {
	groups, err := e.groups.atLeader(ctx)
	if err != nil {
		return sight{}, err
	}
	if s.role != (rolelease.Role{}) && groups.Of(s.role).name != s.group.name {
		return sight{}, errRegrouped
	}
	s.group, s.atLeader = groups.named(s.group.name), true
	return s, nil
}

func (e *Engine) goesOnByLease(ctx context.Context, act rolelease.Act, role rolelease.Role, group Group) (sight, error) {
	cutoff, err := e.stores.LeasesCutoff(ctx, group.name)
	if err != nil {
		return sight{}, err
	}
	return e.goesOn(ctx, act, sight{role: role, group: group, cutoff: cutoff})
}

func (e *Engine) look(ctx context.Context, act rolelease.Act, before sight, stands rolelease.Lease, confirmed bool) (again bool, err error) {
	for range writeTries {
		lease, _, err := e.lease(ctx, before.role)
		if err != nil {
			return false, err
		}
		cutoff, err := e.stores.LeasesCutoff(ctx, before.group.name)
		if err != nil {
			return false, err
		}
		after, err := e.noteAtLeader(ctx, sight{role: before.role, group: before.group, cutoff: cutoff})
		if err != nil {
			return false, err
		}
		written := writtenIn(act, stands, lease)
		switch rolelease.Look(rolelease.LookInput{Act: act, Before: before.rules(), After: after.rules(), Record: written, Confirmed: confirmed}) {
		case rolelease.LookedDone:
			return written == rolelease.WrittenRenewed, nil
		case rolelease.LookedReplaced:
			if act == rolelease.ActClaim {
				return false, errReplaced
			}
			return false, nil
		case rolelease.LookedAgain:
			if written != rolelease.WrittenStands {
				return true, nil
			}
			if before, err = e.goesOn(ctx, act, after); err != nil {
				return false, err
			}
		default:
			return false, errUntold
		}
	}
	return false, errContended
}

func writtenIn(act rolelease.Act, stands, now rolelease.Lease) rolelease.Written {
	process := func(l rolelease.Lease) Process {
		if l.Holder == nil {
			return Process{}
		}
		return Process{l.Holder.Session, l.Holder.Process}
	}
	backAt := func(l rolelease.Lease) int64 {
		if l.Holder == nil || l.Holder.HandedBackAt.IsZero() {
			return 0
		}
		return l.Holder.HandedBackAt.UnixMilli()
	}
	releasedAt := func(l rolelease.Lease) int64 {
		if l.ReleasedAt.IsZero() {
			return 0
		}
		return l.ReleasedAt.UnixMilli()
	}
	switch {
	case stands.Epoch == now.Epoch && process(stands) == process(now) && backAt(stands) == backAt(now) && releasedAt(stands) == releasedAt(now):
		return rolelease.WrittenStands
	case act == rolelease.ActClaim && now.Holder != nil && process(stands) == process(now) && backAt(now) == 0:
		return rolelease.WrittenRenewed
	}
	return rolelease.WrittenReplaced
}

func (e *Engine) mailCutoff(ctx context.Context, of rolemailbox.Name, group Group) (rolemailbox.Cutoff, error) {
	if known, ok := e.mailCutoffs.Load(of); ok && known.(rolemailbox.Cutoff).Group == group.name {
		return known.(rolemailbox.Cutoff), nil
	}
	cutoff, err := e.stores.Mail.Cutoff(ctx, of, group.name)
	if err != nil {
		return rolemailbox.Cutoff{}, err
	}
	e.mailCutoffs.Store(of, cutoff)
	return cutoff, nil
}
