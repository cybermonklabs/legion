package natsgrant

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleServiceInbox is the inbox prefix (nats.CustomInboxPrefix) of the role service's connection.
const RoleServiceInbox = ReplyRoot + ".role-service"

// MailLoginLife is the longest that the auth service lets a login of a service that hands out mail
// last, from the hub's request to it and by the hub's clock. When a project turns private, everybody
// waits until the last connection that such a service opened before has ended. The wait holds only while
// no auth service gives such a kind a longer login, so a kind gets this cap in the release that first
// admits it.
const MailLoginLife = 600 * time.Second

var roleHolderVerbs = []string{
	native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup,
	native.RoleCallVerbReceipt, native.RoleCallVerbRefuse, native.RoleCallVerbRelease,
}

// RoleService is the grant of the role service. Subscribe: every caller's send subject, the six calls
// of a role's holder, the read of the held roles and the read of a holder's successors, each in the
// micro service's queue alone, the micro service's monitoring subjects and its own inbox. Publish: the
// hand-over of a send to a listener and the question to one who holds a role, which no listener takes, so
// the role service hears at once that none does, for each caller kind the prefix of its role replies
// (native.RoleServiceReplyPrefix) and no other reply, since a program can take a message on its inbox for a
// stream's confirmation, the live subject of each session, where the push says that role mail waits, and
// LoginSubject. It holds no JetStream call and no notification topic.
func RoleService() Permissions {
	subscribe := []string{RoleServiceInbox + ".>"}
	for _, verb := range append([]string{native.RoleSendVerb, native.RoleHoldersVerb, native.RoleChainVerb}, roleHolderVerbs...) {
		subscribe = append(subscribe, native.RoleServicePrefix+verb+".> "+native.RoleServiceName)
	}
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		subject := "$SRV." + verb
		subscribe = append(subscribe, subject, subject+"."+native.RoleServiceName, subject+"."+native.RoleServiceName+".*")
	}
	return built(Permissions{
		Publish: []string{
			native.RolePassSubject,
			native.RolePassReadSubject,
			ReplyRoot + "." + native.RoleCallerSession + ".*.*." + native.RoleReplyToken + ".>",
			ReplyRoot + "." + native.RoleCallerListener + ".*." + native.RoleReplyToken + ".>",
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
// subject and of its own six calls as a role's holder, and the subscribe of its own reply prefix and
// of its own live subject, on which the role service says that mail waits. Each is under contextID, the
// context id of the token's authority (native.ContextID).
func RoleSession(sessionID, contextID string) (Permissions, error) {
	grant, err := roleCaller(native.RoleCallerSession, sessionID, contextID, native.RoleSendVerb)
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
	live, err := native.SessionLiveSubject(sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	grant.Subscribe = append(grant.Subscribe, live)
	return grant, nil
}

// RoleDispatch is what the verified identity of a Dispatch service adds to Dispatch: the publish of
// its own role send subject and of its own question who holds a role, and the subscribe of its own
// reply prefix, each under the machine id of its entry. A machine id that is not one subject token
// names no role service caller.
func RoleDispatch(machineID string) (Permissions, error) {
	return roleCaller(native.RoleCallerDispatch, machineID, "", native.RoleSendVerb, native.RoleCallVerbRead)
}

// RoleListenerScope is the scope that the listener of machineID states to the role service with each
// call that it passes on: every project, or projects alone, in its own name. The auth service makes it
// from the listener's entry and the listener from its own settings, so the two have one context id
// (native.ListenerContextID) only while they agree. The order of projects makes no difference. It
// refuses an empty list for a listener that is not of every project, a list beside every project, and
// a machine id that the scope cannot hold.
func RoleListenerScope(machineID string, allProjects bool, projects []string) (native.CanonicalScope, error) {
	if allProjects == (len(projects) > 0) {
		return native.CanonicalScope{}, errors.New("natsgrant: a listener serves every project or a list of them")
	}
	scope := native.CanonicalScope{
		Scope: native.RoleScopeAll, Projects: []string{},
		OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerListener, bus.ListenerSpelling(machineID)),
	}
	if !allProjects {
		scope.Scope, scope.Projects = native.RoleScopeNamed, slices.Sorted(slices.Values(projects))
	}
	if _, err := native.ListenerContextID(bus.ListenerSpelling(machineID), scope); err != nil {
		return native.CanonicalScope{}, err
	}
	return scope, nil
}

var roleListenerVerbs = []string{native.RoleSendVerb, native.RoleCallVerbRead, native.RoleHoldersVerb}

// RoleListener is what the verified identity of a listener adds to its grant. It calls the role service
// with a send, a question who holds a role and a read of the holders, and takes the answers under its own
// reply prefix, each under machineID in the listener's spelling (bus.ListenerSpelling) and under the context
// id of scope, which RoleListenerScope makes from its entry. The role service believes the scope that a
// listener states because this grant lets it state no other. It can neither claim nor release a role, and
// reads and writes none of the role service's stores.
func RoleListener(machineID string, scope native.CanonicalScope) (Permissions, error) {
	identity := bus.ListenerSpelling(machineID)
	contextID, err := native.ListenerContextID(identity, scope)
	if err != nil {
		return Permissions{}, err
	}
	return roleCaller(native.RoleCallerListener, identity, contextID, roleListenerVerbs...)
}

func roleCaller(kind, identity, contextID string, verbs ...string) (Permissions, error) {
	var calls []string
	for _, verb := range verbs {
		call, err := native.RoleServiceSubject(verb, kind, identity, contextID)
		if err != nil {
			return Permissions{}, err
		}
		calls = append(calls, call)
	}
	reply, err := native.RoleServiceReplyPrefix(kind, identity, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{Publish: calls, Subscribe: []string{reply + ".>"}}), nil
}

// ListenerEntry is the whole grant of a listener, or of Dispatch: what the auth service answers a client of
// a BROKER_NATS_SERVICES entry of KindListener, KindWebhookListener, KindDispatchListener or KindDispatch,
// and what a hub renders for its own listener. To the kind's static grant it adds the calls to the role
// service and, for a listener, the reads of the list of private projects, or, for Dispatch, its writes.
// allProjects is the entry's scope *. Without it a listener gets no call to the role service, and it ends at
// its start. Where the role service takes no caller of machineID, the grant lacks those calls and nothing
// else. It refuses every other kind.
//
// It lacks the denies that the auth service adds as it issues the grant (ProtectedConsumers.Deny and
// FamilyDeny): each release carries it (cmd/dispatch-grant) for a comparison with another release's, which
// would take a new deny for a right withdrawn.
func ListenerEntry(kind, machineID string, storeWords []string, allProjects bool) (Permissions, error) {
	var static, calls Permissions
	privateProjects := PrivateProjectsRead()
	switch kind {
	case KindDispatch:
		static, privateProjects = Dispatch(machineID, storeWords), PrivateProjectsWrite()
	case KindDispatchListener:
		static = DispatchListener(machineID, storeWords)
	case KindListener:
		static = Listener(machineID, storeWords)
	case KindWebhookListener:
		static = WebhookListener(machineID, storeWords)
	default:
		return Permissions{}, fmt.Errorf("natsgrant: no listener signs in under an entry of kind %q", kind)
	}
	if kind == KindDispatch {
		calls, _ = RoleDispatch(machineID)
	} else if allProjects {
		if scope, err := RoleListenerScope(machineID, true, nil); err == nil {
			calls, _ = RoleListener(machineID, scope)
		}
	}
	return Permissions{
		Publish:       slices.Concat(static.Publish, privateProjects, calls.Publish),
		Subscribe:     slices.Concat(static.Subscribe, calls.Subscribe),
		PublishDeny:   slices.Concat(static.PublishDeny, calls.PublishDeny),
		SubscribeDeny: slices.Concat(static.SubscribeDeny, calls.SubscribeDeny),
	}, nil
}
