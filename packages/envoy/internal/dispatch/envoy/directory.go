package envoy

import (
	"context"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/listenerwire"
)

// Directory is every question Dispatch asks Envoy about sessions, roles and follows, and every
// message it sends through it. Where Dispatch reaches no Envoy, the holder of a Directory keeps the
// interface itself nil, which its callers test for: one that holds a nil *Client is not nil.
//
// Sessions answers absenceUnknown where a session that its list lacks, or holds as unresponsive, can
// still be at work.
type Directory interface {
	Sessions(ctx context.Context) (sessions []Session, absenceUnknown bool, err error)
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
	PublishToRole(ctx context.Context, input RolePublishInput) (RolePublishResult, error)
}

var _ Directory = (*Client)(nil)

// NativeFollowers is the one question Dispatch asks Envoy's fan-out (envoybus.DispatchFanout), which alone
// knows the follows of a session on Envoy's native path. Its holder keeps the interface itself nil where
// Dispatch leaves such sessions out (DISPATCH_NATIVE_FOLLOWERS).
type NativeFollowers interface {
	Followers(ctx context.Context, topic string) (envoybus.TopicFollowers, error)
}

// Asker is who asks for the removal of a session's follows: the session that SessionID names, or a
// person where it is empty.
type Asker struct{ SessionID string }
