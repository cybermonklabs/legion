package natsgrant

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// NativeSession is the whole grant of a session on the new path, under contextID, the context id of its
// token's authority (native.ContextID): RoleSession's rights, its own heartbeat to the read service with
// the answers to it, and Session's rights for Dispatch's live view. It is no addition to Session: Session
// holds the old path's deliver subject, which a session on the new path must not have.
func NativeSession(sessionID, contextID string) (Permissions, error) {
	grant, err := RoleSession(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	heartbeat, err := native.SessionServiceSubject(native.HeartbeatVerb, sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	answers, err := native.SessionServiceReplyPrefix(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	live := liveView(sessionID, bus.SessionReplies(sessionID))
	grant.Publish = append(append(grant.Publish, heartbeat), live.Publish...)
	grant.Subscribe = append(append(grant.Subscribe, answers+".>"), live.Subscribe...)
	return built(grant), nil
}
