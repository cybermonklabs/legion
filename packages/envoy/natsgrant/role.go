package natsgrant

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// RoleServiceInbox is the inbox prefix (nats.CustomInboxPrefix) of the role service's connection. A
// listener answers there what the role service hands to it: a role send, or a question who holds a role.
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
// hand-over of a send to a listener and the question to one who holds a role, for each caller kind the
// prefix of its role replies (native.RoleServiceReplyPrefix) and no other reply, since a program can
// take a message on its inbox for a stream's confirmation, the live subject of each session, where the
// push says that role mail waits, the word to the listeners that it waits for a holder behind one of them,
// and LoginSubject. It holds no JetStream call and no notification topic.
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
			native.RolePassMailSubject,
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
// reply prefix, each under the machine id of its entry in the listener's spelling
// (bus.ListenerSpelling), as Dispatch has the question who holds every role. A machine id that is not
// one subject token names no role service caller.
func RoleDispatch(machineID string) (Permissions, error) {
	if !native.ValidSubjectToken(machineID) {
		return Permissions{}, fmt.Errorf("natsgrant: the machine id %q names no role service caller", machineID)
	}
	return roleCaller(native.RoleCallerDispatch, bus.ListenerSpelling(machineID), "", native.RoleSendVerb, native.RoleCallVerbRead)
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

var (
	roleListenerVerbs = []string{
		native.RoleSendVerb, native.RoleCallVerbClaim, native.RoleCallVerbRelease, native.RoleCallVerbRead, native.RoleHoldersVerb,
	}
	roleHolderMailVerbs = []string{native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRefuse}
)

// RoleListener is what the verified identity of a listener that sessions register at, one of every project or
// an edge listener, adds to its grant. It calls the role service with a send, a claim, a release, a question who holds a
// role, a read of the holders, and a read, a receipt and a refusal of the mail of a role that one of its
// sessions holds, and takes the answers under its own reply prefix, each under machineID in the listener's
// spelling (bus.ListenerSpelling) and under the context id of scope, which RoleListenerScope makes from
// its entry. The role service believes the scope that a listener states because this grant lets it state
// no other.
//
// It also has RoleListenerReads, and writes none of the role service's stores.
func RoleListener(machineID string, scope native.CanonicalScope) (Permissions, error) {
	return roleListener(machineID, scope, slices.Concat(roleListenerVerbs, roleHolderMailVerbs))
}

// RoleDispatchListener is RoleListener for the listener beside Dispatch, without the three calls on the mail of
// a role: no session registers at it, and the role service believes the session that a listener names, so with
// them it could read and end the mail of a role that a session of another listener holds.
func RoleDispatchListener(machineID string, scope native.CanonicalScope) (Permissions, error) {
	return roleListener(machineID, scope, roleListenerVerbs)
}

func roleListener(machineID string, scope native.CanonicalScope, verbs []string) (Permissions, error) {
	identity := bus.ListenerSpelling(machineID)
	contextID, err := native.ListenerContextID(identity, scope)
	if err != nil {
		return Permissions{}, err
	}
	grant, err := roleCaller(native.RoleCallerListener, identity, contextID, verbs...)
	if err != nil {
		return Permissions{}, err
	}
	grant.Publish = append(grant.Publish, RoleListenerReads()...)
	return built(grant), nil
}

// RoleListenerReads are what a listener asks of the stores of the role service, each answered by the
// stream's leader: the info of each store, which says whether the hub has it, and the two records that
// say who serves a role, each in both of its copies.
func RoleListenerReads() []string {
	reads := slices.Concat(KVRead(bus.RoleGroupsBucket), KVRead(bus.RoleGroupsCopyBucket), []string{
		jsAPI + "STREAM.INFO." + kvStream + bus.RoleLeasesBucket,
		jsAPI + "STREAM.INFO." + kvStream + bus.RoleSuccessionBucket,
		jsAPI + "STREAM.INFO." + kvStream + bus.RoleOutcomesBucket,
	})
	for n := range topology.RoleMailStreams {
		reads = append(reads, jsAPI+"STREAM.INFO."+n.Name())
	}
	return reads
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

// RolePassListener is what the verified identity of an all-project listener, one that receives
// webhooks or not, adds to Listener or WebhookListener: the role service's hand-overs and its
// questions who holds a role, in the listeners' queue alone, so that one listener takes each and none
// takes a second copy, and the answers to them. It also hears that mail waits for a role whose holder
// claimed it through a listener, in no queue, since the service does not know which listener delivers to
// that session. An edge listener and a static user hold none of it.
func RolePassListener() Permissions {
	return built(Permissions{
		Publish: []string{RoleServiceInbox + ".>"},
		Subscribe: []string{
			native.RolePassSubject + " " + native.RolePassQueue,
			native.RolePassReadSubject + " " + native.RolePassQueue,
			native.RolePassMailSubject,
		},
	})
}

// ListenerEntry is the grant with which the auth service answers a client of a BROKER_NATS_SERVICES
// entry that a listener signs in under: one of KindListener, KindWebhookListener, KindEdgeListener or
// KindDispatchListener, or one of KindDispatch, which envoy-dispatch signs in under and, until a
// deployment gives it an entry of its own, the listener beside it too. allProjects is the entry's scope
// *, and projects are the keys that an edge listener's entry names. Where the role service takes no
// caller of machineID, the grant lacks the calls to that service and nothing else. It refuses every
// other kind, and what Edge refuses.
//
// It lacks the denies that the auth service adds as it issues the grant (ProtectedConsumers.Deny and
// FamilyDeny): each release carries it (cmd/dispatch-grant) for a comparison with another release's, which
// would take a new deny for a right withdrawn.
func ListenerEntry(kind, machineID string, storeWords []string, allProjects bool, projects []string) (Permissions, error) {
	var static, pass Permissions
	var privateProjects []string
	switch kind {
	case KindDispatch:
		static, privateProjects = Dispatch(machineID, storeWords), PrivateProjectsWrite()
	case KindDispatchListener:
		static, privateProjects = DispatchListener(machineID, storeWords), PrivateProjectsRead()
	case KindListener:
		static, privateProjects = Listener(machineID, storeWords), PrivateProjectsRead()
	case KindWebhookListener:
		static, privateProjects = WebhookListener(machineID, storeWords), PrivateProjectsRead()
	case KindEdgeListener:
		var err error
		if static, err = Edge(machineID, projects); err != nil {
			return Permissions{}, err
		}
	default:
		return Permissions{}, fmt.Errorf("natsgrant: no listener signs in under an entry of kind %q", kind)
	}
	if allProjects && (kind == KindListener || kind == KindWebhookListener) {
		pass = RolePassListener()
	}
	calls := entryRoleCalls(kind, machineID, allProjects, projects)
	return Permissions{
		Publish:       slices.Concat(static.Publish, privateProjects, pass.Publish, calls.Publish),
		Subscribe:     slices.Concat(static.Subscribe, pass.Subscribe, calls.Subscribe),
		PublishDeny:   slices.Concat(static.PublishDeny, pass.PublishDeny, calls.PublishDeny),
		SubscribeDeny: slices.Concat(static.SubscribeDeny, pass.SubscribeDeny, calls.SubscribeDeny),
	}, nil
}

func entryRoleCalls(kind, machineID string, allProjects bool, projects []string) Permissions {
	if kind == KindDispatch {
		calls, _ := RoleDispatch(machineID)
		return calls
	}
	scope, err := RoleListenerScope(machineID, allProjects, projects)
	if err != nil {
		return Permissions{}
	}
	if kind == KindDispatchListener {
		calls, _ := RoleDispatchListener(machineID, scope)
		return calls
	}
	calls, _ := RoleListener(machineID, scope)
	return calls
}
