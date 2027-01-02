package natsgrant

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var sessionCallVerbs = []string{
	native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt,
	native.SessionCallVerbRefuse, native.SessionCallVerbRead,
}

// NativeSession is the whole grant of a session on the path native whose program can run that path, under
// contextID, the context id of its token's authority (native.ContextID): RoleSession's rights, its own
// heartbeat and its own calls to the read service with the answers to them, and Session's rights for
// Dispatch's live view and the ACP relay. It is no addition to Session: Session holds the deliver subject of
// the path legacy, which such a session must not have.
func NativeSession(sessionID, contextID string) (Permissions, error) {
	grant, err := RoleSession(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	reads, err := readServiceCaller(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	view := viewers(sessionID)
	grant.Publish = slices.Concat(grant.Publish, reads.Publish, view.Publish)
	grant.Subscribe = slices.Concat(grant.Subscribe, reads.Subscribe, view.Subscribe)
	return built(grant), nil
}

func readServiceCaller(name, contextID string) (Permissions, error) {
	var grant Permissions
	for _, verb := range slices.Concat([]string{native.HeartbeatVerb}, sessionCallVerbs) {
		call, err := native.SessionServiceSubject(verb, name, contextID)
		if err != nil {
			return Permissions{}, err
		}
		grant.Publish = append(grant.Publish, call)
	}
	answers, err := native.SessionServiceReplyPrefix(name, contextID)
	if err != nil {
		return Permissions{}, err
	}
	grant.Subscribe = []string{answers + ".>"}
	return grant, nil
}
