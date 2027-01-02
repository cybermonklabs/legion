// Package envoy is how Dispatch reads Envoy's sessions and sends to them (Directory, which Direct is), and how it
// sends to roles and reads who holds one (RoleSender, RoleReader). It is the one place in Dispatch that uses the
// names of Envoy's endpoints for Dispatch and of the role service's contract.
package envoy

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire"
)

// Directory is every question Dispatch asks Envoy about sessions, roles and follows, and every
// message it sends through it. A Dispatch that runs without NATS has none, and keeps the interface itself nil,
// which its callers test for.
type Directory interface {
	Sessions(ctx context.Context) ([]Session, error)
	SessionsByID(ctx context.Context, ids []string) ([]Session, error)
	Session(ctx context.Context, sessionID string) (Session, error)
	SessionIncludingStopped(ctx context.Context, sessionID string) (Session, error)
	SessionPlugin(ctx context.Context, sessionID string) (plugin, version string, err error)
	LiveMoveRegistration(ctx context.Context, sessionID string) (listenerwire.LiveMoveRegistration, error)
	StoppedMoveOwner(ctx context.Context, sessionID string) (listenerwire.StoppedMoveOwner, error)
	StoppedMoveRegistration(ctx context.Context, sessionID string) (listenerwire.StoppedMoveRegistration, error)
	Successors(ctx context.Context, sessionID string) (listenerwire.SessionSuccessors, error)
	ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error)
	Interest(ctx context.Context, sessionID, subject string) (listenerwire.InterestRow, error)
	Unsubscribe(ctx context.Context, sessionID string, topics []string, asker Asker) ([]string, error)
	Send(ctx context.Context, input SendInput) (SendResult, error)
	Role(ctx context.Context, role string) (Session, error)
}

// Asker is who asks for the removal of a session's follows: the session that SessionID names, or a
// person where it is empty.
type Asker struct{ SessionID string }
