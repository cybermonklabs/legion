package outbox

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
)

type busWindows interface {
	WindowUntil(deadline func() time.Time) bus.Sender
}

type busWindow struct{ bus.Sender }

func (w busWindow) ForwardToSession(session string, item contracts.Envelope, options envoybus.ForwardOptions) <-chan error {
	return w.Request(contracts.LegacyAgentSubject(session), item, bus.RequestOptions{MsgID: options.MsgID, Timeout: options.Timeout})
}

func windowed(deps Deps) Deps {
	switch p := deps.Publisher.(type) {
	case interface{ WindowUntil(func() time.Time) Sender }:
		deps.WindowUntil = p.WindowUntil
	case interface {
		WindowUntil(func() time.Time) *envoybus.PublishWindow
	}:
		deps.WindowUntil = func(deadline func() time.Time) Sender { return p.WindowUntil(deadline) }
	case busWindows:
		deps.WindowUntil = func(deadline func() time.Time) Sender { return busWindow{p.WindowUntil(deadline)} }
	}
	return deps
}

type busLanes interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error)
	StreamID(ctx context.Context) (string, error)
}

type busKeptLanes struct{ lanes busLanes }

func (l busKeptLanes) NextStoredKeptRole(ctx context.Context, role string, seq uint64) (envoybus.StoredMessage, error) {
	read, err := l.lanes.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
	return envoybus.StoredMessage{Sequence: read.Sequence, Subject: read.Subject, Time: read.Time, Data: read.Data, MsgID: read.MsgID}, err
}

func (l busKeptLanes) ReadKeptRoleCursor(ctx context.Context, role string) (envoybus.StoredKeptRoleCursor, error) {
	read, err := l.lanes.ReadKeptRoleCursor(ctx, role)
	return envoybus.StoredKeptRoleCursor{Cursor: envoybus.KeptRoleCursor(read.Cursor), Sequence: read.Sequence, Written: read.Written}, err
}

func (l busKeptLanes) FirstStoredSequence(ctx context.Context) (uint64, error) {
	first, err := l.lanes.NextStoredMessage(ctx, ">", 1)
	return first.Sequence, err
}

func (l busKeptLanes) StreamID(ctx context.Context) (string, error) { return l.lanes.StreamID(ctx) }

type busResolution = envoybus.RoleResolution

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
