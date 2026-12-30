package natsgrant

import "github.com/sjawhar/envoy/listenerwire/native"

// RoleServiceInbox is the inbox prefix (nats.CustomInboxPrefix) of the role service's connection. A
// listener answers a role send that the role service hands to it there.
const RoleServiceInbox = ReplyRoot + ".role-service"

// RoleService is the grant of the role service. Subscribe: every caller's send subject, in the micro
// service's queue alone, the micro service's monitoring subjects and its own inbox. Publish: the
// hand-over to a listener, and for each caller kind but a listener the prefix of its role replies
// (native.RoleServiceReplyPrefix) and no other reply, since a program can take a message on its inbox
// for a stream's confirmation. A listener's third token can be a store account's word
// (ListenerAccountReplyPattern). It holds no JetStream call and no notification topic.
func RoleService() Permissions {
	subscribe := []string{
		native.RoleServicePrefix + native.RoleSendVerb + ".> " + native.RoleServiceName,
		RoleServiceInbox + ".>",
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
		},
		Subscribe: subscribe,
	})
}

// RoleSession is what a session's verified token adds to Session: the publish of its own role send
// subject and the subscribe of its own reply prefix, both under contextID, the context id of the
// token's authority (native.ContextID).
func RoleSession(sessionID, contextID string) (Permissions, error) {
	return roleCaller(native.RoleCallerSession, sessionID, contextID)
}

// RoleDispatch is what the verified identity of a Dispatch service adds to Dispatch: the publish of
// its own role send subject and the subscribe of its own reply prefix, both under the machine id of
// its entry. A machine id that is not one subject token names no role service caller.
func RoleDispatch(machineID string) (Permissions, error) {
	return roleCaller(native.RoleCallerDispatch, machineID, "")
}

// RoleDaemon is what the verified identity of a Legion daemon whose entry names an identity adds to
// Daemon: the publish of its own role send subject and the subscribe of its own reply prefix, both
// under that identity, which is one subject token.
func RoleDaemon(identity string) (Permissions, error) {
	return roleCaller(native.RoleCallerDaemon, identity, "")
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

// RoleStorageInbox is the inbox prefix of the role service's storage identity.
const RoleStorageInbox = "_INBOX_envoy.role-storage.service.roleleases"
