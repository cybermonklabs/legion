package natsgrant

import "github.com/sjawhar/envoy/listenerwire/native"

// NativeSession is the whole grant of a session on the path native whose program can run that path, under
// contextID, the context id of its token's authority (native.ContextID): RoleSession's rights, its own
// heartbeat to the read service with the answers to it, and Session's rights for Dispatch's live view and
// the ACP relay. It is no addition to Session: Session holds the deliver subject of the path legacy, which
// such a session must not have.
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
	view := viewers(sessionID)
	grant.Publish = append(append(grant.Publish, heartbeat), view.Publish...)
	grant.Subscribe = append(append(grant.Subscribe, answers+".>"), view.Subscribe...)
	return built(grant), nil
}
