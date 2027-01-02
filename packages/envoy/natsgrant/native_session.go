package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// The subjects that a session stores a message on by itself: one for the mail of an agent under a project, and
// those of the teams' topics.
const (
	SessionAgentSends = "notifications.agent.*.*"
	SessionTeamSends  = native.TeamTopicPrefix + ">"
)

// SessionSends is what a stack that lets its sessions store their own messages adds to NativeSession. rights is
// the authority of the session's token. It may write to an agent under each of its projects and under the word
// for none, which names no project. Whoever may follow a team's topics may write to them, but for those of the
// deployment's programs. A token that may not send adds nothing. A message to a role is none of these: the role
// service stores it.
func SessionSends(rights native.TokenAnswer) Permissions {
	if !rights.MaySend() {
		return Permissions{}
	}
	var grant Permissions
	for _, project := range append([]string{contracts.NoProject}, rights.Projects...) {
		grant.Publish = append(grant.Publish, strings.Replace(SessionAgentSends, "*", project, 1))
	}
	if rights.MaySendToTeams() {
		grant.Publish = append(grant.Publish, SessionTeamSends)
		grant.PublishDeny = []string{native.ProgramTopicPrefix + ">"}
	}
	return built(grant)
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
