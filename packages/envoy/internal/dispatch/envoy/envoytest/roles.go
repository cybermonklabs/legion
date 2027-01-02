package envoytest

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const machine = "the-machine-of-dispatch"

// Hold names session as the holder of role. An empty session ends the lease.
func (e *Envoy) Hold(role, session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.holders[role] != session {
		e.epochs[role]++
	}
	e.holders[role] = session
	if session == "" {
		delete(e.holders, role)
	}
}

// HoldAt is Hold at epoch.
func (e *Envoy) HoldAt(role, session string, epoch uint64) {
	e.Hold(role, session)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.epochs[role] = epoch
}

// Roles reads who holds a role from the stand-in, on clk. A nil clk is the real one.
func (e *Envoy) Roles(clk clock.Clock) *envoy.RoleReader {
	e.t.Helper()
	caller, err := envoy.NewRoleCaller(machine)
	if err != nil {
		e.t.Fatalf("name Dispatch as a caller of the role service: %v", err)
	}
	return envoy.NewRoleReader(caller, leases{e}, orReal(clk), slog.New(slog.DiscardHandler))
}

type leases struct{ envoy *Envoy }

func (l leases) Read(ctx context.Context, _ string, body []byte) (envoybus.RoleServiceAnswer, error) {
	defer l.envoy.serving()()
	asked, err := native.DecodeRoleLeaseReadRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	role := contracts.RoleClaimKey(asked.Project, asked.Role)
	if err := l.envoy.begin(ctx, Call{Ask: AskRole, Role: role}); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	l.envoy.mu.Lock()
	holder, epoch := l.envoy.holders[role], l.envoy.epochs[role]
	l.envoy.mu.Unlock()
	read := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	if holder != "" {
		read = native.RoleLeaseRead{
			Result: native.LeaseResultLease, HolderEpoch: epoch,
			Holder: &native.RoleLeaseHolder{Session: holder, HolderState: native.HolderLive},
		}
	}
	answer, err := native.EncodeRoleLeaseRead(read)
	return envoybus.RoleServiceAnswer{Body: answer}, err
}

func (l leases) Holders(ctx context.Context, _ string, _ []byte) (envoybus.RoleServiceAnswer, error) {
	defer l.envoy.serving()()
	if err := l.envoy.begin(ctx, Call{Ask: AskEveryRole}); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	l.envoy.mu.Lock()
	held, epochs := maps.Clone(l.envoy.holders), maps.Clone(l.envoy.epochs)
	l.envoy.mu.Unlock()
	service := native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1}
	page := native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage, Small: service, Rest: service}
	for _, role := range slices.Sorted(maps.Keys(held)) {
		claim, err := contracts.RoleClaimOf(role)
		if err != nil {
			return envoybus.RoleServiceAnswer{}, err
		}
		page.Holders = append(page.Holders, native.RoleHeldBy{
			HeldRole: native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: epochs[role]}, Session: held[role],
		})
	}
	answer, err := native.EncodeRoleHoldersAnswer(page)
	return envoybus.RoleServiceAnswer{Body: answer}, err
}
