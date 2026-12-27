package outbox

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/roles"
)

func windowOf(publisher Publisher) func(func() time.Time) Sender {
	switch p := publisher.(type) {
	case interface{ WindowUntil(func() time.Time) Sender }:
		return p.WindowUntil
	case *envoybus.Publisher:
		return func(deadline func() time.Time) Sender { return p.WindowUntil(deadline) }
	default:
		panic("test publisher has no publication window")
	}
}

func windowed(deps Deps) Deps {
	if deps.Publisher != nil {
		deps.WindowUntil = windowOf(deps.Publisher)
	}
	return deps
}

type resolvedRoles struct {
	claims   roles.ClaimStore
	sessions roles.SessionLookup
}

func (r resolvedRoles) Resolve(ctx context.Context, role string) (envoybus.RoleResolution, error) {
	read, err := roles.ResolveHolder(ctx, r.claims, r.sessions, role)
	return envoybus.RoleResolution{State: read.State, Holder: read.Holder, HolderState: read.HolderState,
		LastSeen: read.LastSeen, ClaimRevision: read.ClaimRevision, HolderClientInstanceID: read.HolderClientInstanceID,
		HolderHandedBack: read.HolderHandedBack, HolderEpoch: read.HolderEpoch, HolderClaimedAt: read.HolderClaimedAt}, err
}

type watchedRoles struct {
	resolvedRoles
	controllerClaimsWatcher
}

func resolving(claims roles.ClaimStore, sessions roles.SessionLookup) RoleResolver {
	resolved := resolvedRoles{claims: claims, sessions: sessions}
	if watcher, ok := claims.(controllerClaimsWatcher); ok {
		return watchedRoles{resolvedRoles: resolved, controllerClaimsWatcher: watcher}
	}
	return resolved
}
