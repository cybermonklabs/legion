package natsgrant

import "github.com/sjawhar/envoy/listenerwire/native"

// CatchupSession is what a session's verified token adds to Session for the read service: the publish
// of its own heartbeat subject and the subscribe of the read service's replies, both under contextID,
// the context id of the token's authority.
func CatchupSession(sessionID, contextID string) (Permissions, error) {
	heartbeat, err := native.SessionServiceSubject(heartbeatVerb, sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	replies, err := native.SessionReplyPrefix(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{Publish: []string{heartbeat}, Subscribe: []string{replies + "." + catchupReplyToken + ".>"}}), nil
}
