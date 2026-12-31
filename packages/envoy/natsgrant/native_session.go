package natsgrant

import (
	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// NativeSession is the whole grant of a session on the path native, under contextID, the context id of its
// token's authority (native.ContextID): RoleSession's rights, its own heartbeat to the read service with
// the answers to it, and Session's rights for Dispatch's live view and the ACP relay. It is no addition to
// Session: Session holds the deliver subject of the path legacy, which a session on native must not have.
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
	grant.Publish = append(grant.Publish, acprelay.Subject(sessionID, "up.*"))
	grant.Subscribe = append(append(grant.Subscribe, answers+".>"), live.Subscribe...)
	grant.Subscribe = append(grant.Subscribe, acprelay.Subject(sessionID, "open"), acprelay.Subject(sessionID, "down.*"))
	return built(grant), nil
}
