package roleservice

import (
	"context"
	"errors"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

var errNoGroupRecord = errors.New("a group of roles has no record that counts")

// Holders lists the held roles that by may see, of the groups that this service serves and of one that moves
// away from it, as far as their holder has a presence record. It reads a copy of the leases, so no act may
// rest on it. A lease that cannot be decoded is logged and left out.
func (e *Engine) Holders(ctx context.Context, by rolelease.Caller, ask native.RoleHoldersRequest) native.RoleHoldersAnswer {
	answer, err := e.holders(ctx, by, ask.After)
	if err != nil {
		return native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: e.later(ctx, "holders", "", err)}
	}
	return answer
}

var wireSides = map[Side]string{
	SideMoving: native.RoleGroupSideMoving, SideListener: native.RoleGroupSideListener, SideService: native.RoleGroupSideService,
}

func (g Group) state() native.RoleGroupState {
	return native.RoleGroupState{Side: wireSides[g.Side], Number: g.Number}
}

func (g Group) hasLeases() bool {
	return g.Side == SideService || g.Side == SideMoving && g.From == SideService
}

func (e *Engine) holders(ctx context.Context, by rolelease.Caller, after string) (native.RoleHoldersAnswer, error) {
	var last rolelease.Role
	if after != "" {
		var err error
		if last, err = rolelease.ParseRole(after); err != nil {
			return native.RoleHoldersAnswer{}, err
		}
	}
	groups, _, _, err := e.groups.read(ctx)
	if err != nil {
		return native.RoleHoldersAnswer{}, err
	}
	if groups.Small.Side == SideMissing || groups.Rest.Side == SideMissing {
		return native.RoleHoldersAnswer{}, errNoGroupRecord
	}
	leases, err := e.heldLeases(ctx)
	if leases == nil {
		return native.RoleHoldersAnswer{}, err
	}
	if err != nil {
		e.logger.ErrorContext(ctx, "the holders leave out what cannot be decoded", "error", err)
	}
	known, err := e.stores.Presence.Known(ctx)
	if err != nil {
		return native.RoleHoldersAnswer{}, err
	}
	public := e.public(ctx)
	leases = slices.DeleteFunc(leases, func(l rolelease.Lease) bool {
		held := rolelease.Facts{Lease: l, Mark: rolelease.Mark{Stands: rolelease.No}, Now: e.now()}.Held()
		return held.Holds != rolelease.Yes || !known[Process{held.Holder.Session, held.Holder.Process}] ||
			!groups.Of(l.Role).hasLeases() || after != "" && byProject(l.Role, last) <= 0 ||
			by.Sees(l.Role.Project, public) != rolelease.Yes
	})
	slices.SortFunc(leases, func(a, b rolelease.Lease) int { return byProject(a.Role, b.Role) })
	page := native.RoleHoldersAnswer{
		Result: native.RoleHoldersResultPage, ListenerServesAll: groups.Small.Side == SideListener && groups.Rest.Side == SideListener,
		Small: groups.Small.state(), Rest: groups.Rest.state(),
	}
	return e.fillPage(page, leases)
}

func (e *Engine) fillPage(page native.RoleHoldersAnswer, leases []rolelease.Lease) (native.RoleHoldersAnswer, error) {
	empty, err := native.EncodeRoleHoldersAnswer(page)
	if err != nil {
		return native.RoleHoldersAnswer{}, err
	}
	bytes := len(empty)
	for i, l := range leases {
		one := page
		one.Holders = []native.RoleHeldBy{{
			HeldRole: native.HeldRole{Role: l.Role.Name, Project: l.Role.Project, HolderEpoch: l.Epoch},
			Session:  l.Holder.Session, ClientInstanceID: l.Holder.Process,
		}}
		text, err := native.EncodeRoleHoldersAnswer(one)
		if err != nil {
			return native.RoleHoldersAnswer{}, err
		}
		bytes += len(text) - len(empty) + len(",")
		if i > 0 && bytes+len(l.Role.Key()) > e.stores.MaxAnswer {
			page.Next = leases[i-1].Role.Key()
			break
		}
		page.Holders = append(page.Holders, one.Holders[0])
	}
	return page, nil
}
