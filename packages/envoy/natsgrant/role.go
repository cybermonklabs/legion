package natsgrant

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleServiceInbox is the inbox prefix (nats.CustomInboxPrefix) of the role service's connection. A
// listener answers a role send that the role service hands to it there.
const RoleServiceInbox = ReplyRoot + ".role-service"

// MailLoginLife is the longest that the auth service lets a login of a service that hands out mail
// last, from the start of its decision. When a project turns private, everybody waits this time plus
// 480 and 20 seconds, until the last connection that such a service opened before has ended. The wait
// holds only while no auth service gives such a kind a longer login, so a kind gets this cap in the
// release that first admits it.
const MailLoginLife = 600 * time.Second

const roleHoldersVerb = "holders"

var roleHolderVerbs = []string{
	native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup,
	native.RoleCallVerbReceipt, native.RoleCallVerbRefuse, native.RoleCallVerbRelease,
}

// RoleService is the grant of the role service. Subscribe: every caller's send subject, the six calls
// of a role's holder, Dispatch's read of the held roles and the read of a holder's successors, each in
// the micro service's queue alone, the micro service's monitoring subjects and its own inbox. Publish:
// the hand-over to a listener, for each caller kind but a listener the prefix of its role replies
// (native.RoleServiceReplyPrefix) and no other reply, since a program can take a message on its inbox
// for a stream's confirmation, the live subject of each session, on which its holder hears that mail
// waits, and LoginSubject. A listener's third token can be a store account's
// word (ListenerAccountReplyPattern), so a listener that reads successors gets no answer yet. It holds
// no JetStream call and no notification topic.
func RoleService() Permissions {
	subscribe := []string{RoleServiceInbox + ".>"}
	for _, verb := range append([]string{native.RoleSendVerb, roleHoldersVerb, native.RoleChainVerb}, roleHolderVerbs...) {
		subscribe = append(subscribe, native.RoleServicePrefix+verb+".> "+native.RoleServiceName)
	}
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		subject := "$SRV." + verb
		subscribe = append(subscribe, subject, subject+"."+native.RoleServiceName, subject+"."+native.RoleServiceName+".*")
	}
	return built(Permissions{
		Publish: []string{
			native.RolePassSubject,
			ReplyRoot + "." + native.RoleCallerSession + ".*.*." + native.RoleReplyToken + ".>",
			ReplyRoot + "." + native.RoleCallerDispatch + ".*." + native.RoleReplyToken + ".>",
			ReplyRoot + "." + native.RoleCallerDaemon + ".*." + native.RoleReplyToken + ".>",
			ReplyRoot + "." + native.RoleCallerOperator + ".*." + native.RoleReplyToken + ".>",
			native.SessionLivePrefix + "*.*",
			LoginSubject,
		},
		Subscribe: subscribe,
	})
}

// RoleSession is what a session's verified token adds to Session: the publish of its own role send
// subject, of its own six calls as a role's holder and of its own heartbeat to the read service, and
// the subscribe of its own live subject, on which the role service says that mail waits, and of the
// replies of the two services, each below a word of its own in the session's reply prefix. Each is
// under contextID, the context id of the token's authority (native.ContextID).
func RoleSession(sessionID, contextID string) (Permissions, error) {
	grant, err := roleCaller(native.RoleCallerSession, sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	for _, verb := range roleHolderVerbs {
		subject, err := native.RoleCallSubject(verb, sessionID, contextID)
		if err != nil {
			return Permissions{}, err
		}
		grant.Publish = append(grant.Publish, subject)
	}
	heartbeat, err := native.SessionServiceSubject(native.HeartbeatVerb, sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	grant.Publish = append(grant.Publish, heartbeat)
	live, err := native.SessionLiveSubject(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	replies, err := native.SessionReplyPrefix(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	grant.Subscribe = append(grant.Subscribe, live, replies+"."+native.CatchupReplyToken+".>")
	return grant, nil
}

// RoleDispatch is what the verified identity of a Dispatch service adds to Dispatch: the publish of
// its own role send subject and the subscribe of its own reply prefix, both under the machine id of
// its entry. A machine id that is not one subject token names no role service caller.
func RoleDispatch(machineID string) (Permissions, error) {
	return roleCaller(native.RoleCallerDispatch, machineID, "")
}

func roleCaller(kind, identity, contextID string) (Permissions, error) {
	send, err := native.RoleSendSubject(kind, identity, contextID)
	if err != nil {
		return Permissions{}, err
	}
	reply, err := native.RoleServiceReplyPrefix(kind, identity, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{Publish: []string{send}, Subscribe: []string{reply + ".>"}}), nil
}

// RolePassListener is what the verified identity of an all-project listener, one that receives
// webhooks or not, adds to Listener or WebhookListener: the role service's hand-overs, in the
// listeners' queue alone, so that one listener takes each and none takes a second copy, and the
// answers to them. An edge listener and a static user hold none of it.
func RolePassListener() Permissions {
	return built(Permissions{
		Publish:   []string{RoleServiceInbox + ".>"},
		Subscribe: []string{native.RolePassSubject + " " + native.RolePassQueue},
	})
}
