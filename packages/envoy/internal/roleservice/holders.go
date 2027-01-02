package roleservice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	errNoGroupRecord  = errors.New("a group of roles has no record that counts")
	errManyUnreadable = errors.New("more leases cannot be decoded than a page names")
)

// Holders lists the held roles that by may see, of the groups that this service serves and of one that moves
// away from it, as far as their holder has a presence record. It reads a copy of the leases, so no act may
// rest on it. Each page names every role of these whose lease cannot be decoded. While listeners serve both groups
// it reads no lease, so that it answers without the servers that hold them.
//
// While a group moves, it waits for the end of the stop as every call does. If the stop outlasts the wait, the list
// names the holders of the side that the group leaves, since no other session can hold a role in a stop.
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
	waits, end := context.WithTimeout(ctx, e.stopWait)
	defer end()
	for range writeTries {
		page, regrouped, err := e.holdersOnce(ctx, waits, by, after, last)
		if !regrouped {
			return page, err
		}
	}
	return native.RoleHoldersAnswer{}, errContended
}

func (e *Engine) holdersOnce(ctx, waits context.Context, by rolelease.Caller, after string, last rolelease.Role) (page native.RoleHoldersAnswer, regrouped bool, err error) {
	groups, _, _, err := e.groups.read(ctx)
	if err != nil {
		return native.RoleHoldersAnswer{}, false, err
	}
	if groups.Small.Side == SideMissing || groups.Rest.Side == SideMissing {
		return native.RoleHoldersAnswer{}, false, errNoGroupRecord
	}
	for _, name := range [...]contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
		if groups.named(name).Side == SideMoving && e.stopEnds(waits, name) {
			return native.RoleHoldersAnswer{}, true, nil
		}
	}
	listenerServesAll := groups.Small.Side == SideListener && groups.Rest.Side == SideListener
	var leases []rolelease.Lease
	var unreadable []rolelease.Role
	if !listenerServesAll {
		if leases, unreadable, err = e.heldLeases(ctx); leases == nil {
			return native.RoleHoldersAnswer{}, false, err
		}
	}
	if err != nil {
		e.logger.ErrorContext(ctx, "the holders name what cannot be decoded as unreadable", "error", err)
	}
	for _, name := range [...]contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
		group := groups.named(name)
		if !group.hasLeases() {
			continue
		}
		seen, err := e.goesOnByLease(ctx, rolelease.ActHeartbeat, rolelease.Role{}, group)
		switch {
		case errors.Is(err, ErrListenerServes):
			return native.RoleHoldersAnswer{}, true, nil
		case err != nil:
			return native.RoleHoldersAnswer{}, false, err
		case seen.group.Number != group.Number || seen.group.Side != group.Side:
			return native.RoleHoldersAnswer{}, true, nil
		}
	}
	known, err := e.stores.Presence.Known(ctx)
	if err != nil {
		return native.RoleHoldersAnswer{}, false, err
	}
	public := e.public(ctx)
	lists := func(role rolelease.Role) bool {
		return groups.Of(role).hasLeases() && by.Sees(role.Project, public) == rolelease.Yes
	}
	unreadable = slices.DeleteFunc(unreadable, func(role rolelease.Role) bool { return !lists(role) })
	if len(unreadable) > native.RoleHoldersMaxUnreadable {
		return native.RoleHoldersAnswer{}, false, fmt.Errorf("%w: %d", errManyUnreadable, len(unreadable))
	}
	leases = slices.DeleteFunc(leases, func(l rolelease.Lease) bool {
		held := rolelease.Facts{Lease: l, Now: e.now()}.Held()
		return !held.Holds || !known[Process{held.Holder.Session, held.Holder.Process}] ||
			after != "" && byProject(l.Role, last) <= 0 || !lists(l.Role)
	})
	slices.SortFunc(leases, func(a, b rolelease.Lease) int { return byProject(a.Role, b.Role) })
	page = native.RoleHoldersAnswer{
		Result: native.RoleHoldersResultPage, ListenerServesAll: listenerServesAll,
		Small: groups.Small.state(), Rest: groups.Rest.state(),
	}
	slices.SortFunc(unreadable, byProject)
	for _, role := range unreadable {
		page.Unreadable = append(page.Unreadable, native.RoleName{Project: role.Project, Role: role.Name})
	}
	page, err = e.fillPage(page, leases)
	return page, false, err
}

func byProject(a, b rolelease.Role) int {
	return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name))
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
