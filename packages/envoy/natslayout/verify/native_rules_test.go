package verify

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const authServiceUser = "fixture-auth"

func nativeInput(t *testing.T) Input {
	t.Helper()
	in := productionInput(t, natslayout.StepNative)
	service := natslayout.Occupant{Kind: natslayout.KindStatic, User: authServiceUser}
	in.Grants[service] = natsgrant.Permissions{Publish: []string{"$SYS._INBOX.>"}, Subscribe: []string{"$SYS.REQ.USER.AUTH"}}
	in.AuthServiceUser = authServiceUser
	return in
}

func nativeGrants(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	session, err := natsgrant.NativeSession("ses_a", strings.Repeat("a", 64))
	require.NoError(t, err)
	sends := natsgrant.SessionSends(native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: []string{"P1"}, Member: native.TokenMemberFull})
	session.Publish, session.PublishDeny = append(session.Publish, sends.Publish...), append(session.PublishDeny, sends.PublishDeny...)
	program, err := natsgrant.Program("program_a", strings.Repeat("a", 64))
	require.NoError(t, err)
	program.Publish = append(program.Publish, native.ProgramTopicPrefix+"billing.>")
	roleServiceWithLiveMail := natsgrant.RoleService()
	roleServiceWithLiveMail.Publish = append(slices.Clone(roleServiceWithLiveMail.Publish), "envoy.live.session.>")
	daemon, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"P1"}, "a:b:c")
	require.NoError(t, err)
	daemon.Publish = append(slices.Clone(daemon.Publish), natsgrant.Daemon().Publish...)
	words := natslayout.StoreAccountWords()
	atNative := func(kind string, families natsgrant.FamilyGrant) natsgrant.Permissions {
		grant, err := natsgrant.ListenerEntry(kind, testMachine, words, true, nil)
		require.NoError(t, err)
		return natslayout.AtNative(kind, natsgrant.FamilyDeny(grant, families))
	}
	return map[string]natsgrant.Permissions{
		natsgrant.KindDispatch:         atNative(natsgrant.KindDispatch, natsgrant.FamilyGrantDispatch),
		natsgrant.KindDispatchListener: atNative(natsgrant.KindDispatchListener, natsgrant.FamilyGrantDispatchListener),
		natsgrant.KindListener:         atNative(natsgrant.KindListener, natsgrant.FamilyGrantListener),
		natsgrant.KindWebhookListener:  atNative(natsgrant.KindWebhookListener, natsgrant.FamilyGrantListener),
		natsgrant.KindDaemon:           natslayout.AtNative(natsgrant.KindDaemon, daemon),
		natslayout.KindSession:         session,
		natslayout.KindProgram:         program,
		natsgrant.KindCatchupStore:     natsgrant.CatchupStore(),
		natsgrant.KindRoleStorage:      natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage),
		natsgrant.KindRoleService:      roleServiceWithLiveMail,
	}
}

func ruleName(rule func(*judge)) string {
	name := runtime.FuncForPC(reflect.ValueOf(rule).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

var silentAtNative = map[string]string{
	"readerReset":           "it judges fan-out's readers, and a layout of the new servers names none",
	"closedListCrossed":     "its list is of what CLIENTS sends at the first hold, and at native the rights of its logins say what has to cross",
	"catchupSessionPublish": "it judges the fixed users in CLIENTS, and the only fixed user is the auth service's in the global account",
}

type nativeHole struct {
	name    string
	judges  func(*judge)
	mutate  func(t *testing.T, in *Input)
	rule    Rule
	subject string
}

func mayAlso(in *Input, o natslayout.Occupant, publish, subscribe []string) {
	grant := in.Grants[o]
	grant.Publish = slices.Concat(grant.Publish, publish)
	grant.Subscribe = slices.Concat(grant.Subscribe, subscribe)
	in.Grants[o] = grant
}

func dropStream(t *testing.T, l *natslayout.Layout, from, to, subject string) {
	t.Helper()
	a := mustAccount(t, l, to)
	before := len(a.StreamImports)
	a.StreamImports = slices.DeleteFunc(a.StreamImports, func(i natslayout.StreamImport) bool { return i.From == from && i.Subject == subject })
	require.Len(t, a.StreamImports, before-1, "%s takes %s from %s once", to, subject, from)
}

func nativeHoles() []nativeHole {
	const (
		mailboxes, leases, succession, store = natslayout.MailboxesAccount, natslayout.RoleLeasesAccount, natslayout.RoleSuccessionAccount, natslayout.StoreAccount
		sessions, clients, role, fanout      = natslayout.SessionAccount, natslayout.ClientsAccount, natslayout.RoleAccount, natslayout.FanoutAccount
		readService, programs                = natslayout.CatchupStoreAccount, natslayout.ProgramsAccount
		sessionsMail                         = "notifications.envoy.mailbox.session.>"
		sessionsAnswers                      = "_INBOX_envoy.session.*.*.catchup.>"
		sessionsList                         = "envoy.catchup.v1.*.session.>"
		fanoutNext                           = "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_fanout.fanout-rows-0"
		fanoutPlaces                         = "$KV.envoy_fanout.place.*"
		sessionsRoleCalls                    = "envoy.roles.v1.*.session.>"
		sessionsRoleAnswers                  = "_INBOX_envoy.session.*.*.roles.>"
		outcomesPurge                        = "$JS.API.STREAM.PURGE.KV_envoy_role_outcomes"
		leasesCreate                         = "$JS.API.STREAM.CREATE.KV_envoy_role_leases"
		mailCreate                           = "$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES.>"
		oldMailNext                          = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.catchup-old-mail"
		everyReadersNext                     = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.*"
		daemonsAnswers                       = "_INBOX_envoy.daemon.example.role.>"
		log                                  = natslayout.JetStreamAccount
		sessionsLists                        = "notifications.envoy.list.*"
		rateLimits                           = "notifications.envoy.github_rate.>"
		wakes, daemons                       = natslayout.WakesAccount, natslayout.DaemonAccount
		logsAcks                             = "$JS.ACK.ENVOY_NOTIFICATIONS.*.>"
		copiesAcks                           = "$JS.ACK.ENVOY_CI_COPIES.*.>"
		oneAck                               = "$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-P1-wake.x"
	)
	catchupStore := natslayout.Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.CatchupStoreUser}
	catchupAnswer := natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}
	auditRead := natslayout.Occupant{Kind: natsgrant.KindAuditRead, User: natscred.ServiceUser}
	session := natslayout.Occupant{Kind: natslayout.KindSession}
	follower := natslayout.Occupant{Kind: natslayout.KindProgram}
	unknown := natslayout.Occupant{Kind: "example-kind", User: "example-user"}
	service := func(to, from, subject string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, to, from, subject) }
	}
	stream := func(to, from, subject string, local natslayout.Local) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importStream(t, &in.Layout, to, from, subject, local) }
	}
	fromDaemonsAndClients := func(to, subject string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) {
			for _, from := range []string{daemons, clients} {
				importStream(t, &in.Layout, to, from, subject, natslayout.SameName())
			}
		}
	}
	places := func(o natslayout.Occupant, account string) func(*testing.T, *Input) {
		return func(_ *testing.T, in *Input) { place(&in.Layout, o, account) }
	}
	also := func(o natslayout.Occupant, publish, subscribe []string) func(*testing.T, *Input) {
		return func(_ *testing.T, in *Input) { mayAlso(in, o, publish, subscribe) }
	}
	one := func(subject string) []string { return []string{subject} }
	return []nativeHole{
		{"another-user-beside-the-auth-service", userInGlobal, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant()
			place(&in.Layout, wideStatic, natslayout.GlobalAccount)
		}, RuleUserInGlobal, "static/fixture-wide"},
		{"a-program-beside-the-auth-service", userInGlobal, places(dispatchOccupant, natslayout.GlobalAccount), RuleUserInGlobal, "dispatch/service"},
		{"a-user-that-changes-what-fan-out-keeps", fanoutStaticUser, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant()
			place(&in.Layout, wideStatic, natslayout.GlobalAccount)
		}, RuleFanoutStaticUser, "static/fixture-wide"},
		{"the-auth-service-in-clients", staticUserAccount, func(_ *testing.T, in *Input) { in.Layout.CalloutAccount = clients }, RuleStaticUserAccount, "static/" + authServiceUser},
		{"a-program-in-the-system-account", systemAccount, places(dispatchOccupant, natslayout.SystemAccount), RuleSystemAccount, "dispatch/service"},
		{"a-login-in-an-unknown-account", placementAccount, places(dispatchOccupant, "ELSEWHERE"), RulePlacementAccount, "dispatch/service"},

		{"a-program-beside-a-store", storeOccupant, places(catchupStore, store), RuleStoreOccupant, "catchup-store/catchup-store"},
		{"the-backup-of-another-store", storeOccupant, places(natslayout.Occupant{Kind: natslayout.KindBackup, User: "backup-store"}, mailboxes), RuleStoreOccupant, "backup/backup-store"},
		{"the-log", storePlaced, func(t *testing.T, in *Input) {
			streams := mustAccount(t, &in.Layout, store).JetStream
			streams.Streams = append(streams.Streams, bus.Stream)
		}, RuleStorePlaced, bus.Stream},
		{"a-store-of-today", storePlaced, func(t *testing.T, in *Input) {
			streams := mustAccount(t, &in.Layout, store).JetStream
			streams.Streams = append(streams.Streams, "KV_envoy_sessions")
		}, RuleStorePlaced, "KV_envoy_sessions"},
		{"a-store-in-another-account", storePlaced, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, "KV_envoy_role_leases", store) }, RuleStorePlaced, "KV_envoy_role_leases"},
		{"the-log-in-another-account", notificationsAccount, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, bus.Stream, store) }, RuleNotificationsAccount, bus.Stream},
		{"the-log-keeps-less-than-the-closed-list", closedListCaptured, func(_ *testing.T, in *Input) {
			in.Captures[bus.Stream] = slices.DeleteFunc(slices.Clone(in.Captures[bus.Stream]), func(kept string) bool { return natsgrant.SubjectsOverlap(kept, rateLimits) })
		}, RuleClosedListCaptured, rateLimits},
		{"clients-write-a-sessions-list", closedCrossing, service(clients, log, sessionsLists), RuleClosedCrossing, sessionsLists},
		{"clients-write-another-of-legions-lanes", legionLane, service(clients, log, "notifications.legion.*.zz"), RuleLegionLane, "notifications.legion.*.zz"},
		{"the-read-service-wakes-a-daemon", wakeCrossing, service(readService, log, bus.LegionWakeTopic), RuleWakeCrossing, bus.LegionWakeTopic},
		{"a-login-beside-clickhouse", clickHouseAccount, places(auditRead, natslayout.ClickHouseAccount), RuleClickHouseAccount, "clickhouse/clickhouse"},
		{"an-export-to-everybody", exportDestination, func(t *testing.T, in *Input) { serviceExport(t, &in.Layout, mailboxes, sessionsMail).To = nil }, RuleExportDestination, sessionsMail},
		{"an-account-passes-a-call-on", serviceRelay, service(fanout, clients, natslayout.LiveSubjects), RuleServiceRelay, natslayout.LiveSubjects},
		{"a-store-account-calls-another", operatorImport, service(store, mailboxes, mailboxesDelete), RuleOperatorImport, mailboxesDelete},
		{"a-store-account-takes-a-service", jetStreamAccountImport, service(store, clients, "ordinary.x"), RuleJetStreamAccountImport, "ordinary.x"},

		{"clients-write-a-sessions-mail", classification, service(clients, mailboxes, sessionsMail), RuleClassification, sessionsMail},
		{"role-mail-without-its-number", classification, service(role, mailboxes, "notifications.envoy.mailbox.role.*.*.*"), RuleClassification, "notifications.envoy.mailbox.role.*.hold.barrier"},
		{"clients-write-a-repairs-barrier", routeExclusion, service(clients, mailboxes, bus.MailboxHoldBarrier), RuleRouteExclusion, bus.MailboxHoldBarrier},
		{"a-stream-into-a-stores-keys", protectedStreamImport, stream(store, clients, "$KV.envoy_role_outcomes.>", natslayout.SameName()), RuleProtectedStreamImport, "$KV.envoy_role_outcomes.>"},
		{"a-subject-of-no-family", familyCoverage, func(_ *testing.T, in *Input) {
			in.Captures["ENVOY_MAILBOXES"] = append(slices.Clone(in.Captures["ENVOY_MAILBOXES"]), "notifications.envoy.zz.>")
		}, RuleFamilyCoverage, "notifications.envoy.zz.>"},
		{"a-crossing-of-no-family", captureResidual, func(t *testing.T, in *Input) {
			in.Captures["ENVOY_MAILBOXES"] = append(slices.Clone(in.Captures["ENVOY_MAILBOXES"]), "notifications.envoy.kept.>")
			importStream(t, &in.Layout, mailboxes, clients, "ordinary.x", natslayout.MapTo("notifications.envoy.kept.zz.x"))
		}, RuleCaptureResidual, "notifications.envoy.kept.zz.x"},

		{"calls-without-the-servers-info", jsapiInfo, func(t *testing.T, in *Input) { dropServiceImport(t, &in.Layout, fanout, "$JS.API.INFO") }, RuleJSAPIInfo, "$JS.API.INFO"},
		{"the-servers-info-from-another-account", jsapiInfo, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, fanout, "$JS.API.INFO").From = mailboxes
		}, RuleJSAPIInfo, "$JS.API.INFO"},
		{"a-reader-that-deletes", readerAccount, service("READER_STORE", store, "$JS.API.STREAM.PURGE.*"), RuleReaderAccount, "$JS.API.STREAM.PURGE.*"},
		{"a-reader-that-moves-a-leader", readerAccount, service("READER_STORE", store, "$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_role_outcomes"), RuleReaderAccount, "$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_role_outcomes"},
		{"clients-delete-mail", deleteImport, service(clients, mailboxes, mailboxesDelete), RuleDeleteImport, mailboxesDelete},
		{"the-role-service-reads-a-checkpoint", bookingImport, service(role, store, checkpointKeyGet), RuleBookingImport, checkpointKeyGet},
		{"clients-read-fan-outs-state", fanoutCrossing, service(clients, store, fanoutStreamGet), RuleFanoutCrossing, fanoutStreamGet},
		{"clients-write-another-key-than-a-note", fanoutCrossing, service(clients, store, fanoutPlaces), RuleFanoutCrossing, fanoutPlaces},
		{"clients-hear-the-watch-of-the-leases", leaseWatchCrossing, stream(clients, leases, natsgrant.RoleStorageInbox+".>", natslayout.SameName()), RuleLeaseWatchCrossing, natsgrant.RoleStorageInbox + ".>"},

		{"two-stores-and-somebody-who-writes-one", containmentAccount, service(readService, mailboxes, mailCreate), RuleContainmentAccount, "notifications.envoy.mailbox.role.0.*.*.*"},
		{"a-reader-without-a-name", fiveTokenCreate, also(roleStorage, one("$JS.API.CONSUMER.CREATE.KV_envoy_role_leases"), nil), RuleFiveTokenCreate, "$JS.API.CONSUMER.CREATE.KV_envoy_role_leases"},
		{"another-login-makes-a-store", streamConfigCut, service(role, leases, leasesCreate), RuleStreamConfigCut, leasesCreate},
		{"one-name-from-two-accounts", deliveryPrefix, stream(role, succession, natsgrant.RoleStorageInbox+".>", natslayout.SameName()), RuleDeliveryPrefix, natsgrant.RoleStorageInbox + ".>"},
		{"flow-control-without-the-create", flowControlExport, service(fanout, store, "$JS.FC.KV_envoy_fanout.>"), RuleFlowControlExport, "$JS.FC.KV_envoy_fanout.>"},
		{"a-third-account-asks-the-read-service", deliveryPrefix, stream(clients, fanout, sessionsList, natslayout.SameName()), RuleDeliveryPrefix, sessionsList},
		{"role-calls-from-two-accounts", deliveryPrefix, stream(clients, programs, sessionsRoleCalls, natslayout.SameName()), RuleDeliveryPrefix, sessionsRoleCalls},
		{"the-log-passes-its-acks-on", deliveryPrefix, stream(wakes, log, logsAcks, natslayout.SameName()), RuleDeliveryPrefix, logsAcks},
		{"another-stores-account-passes-acks-on", deliveryPrefix, stream(wakes, store, logsAcks, natslayout.SameName()), RuleDeliveryPrefix, logsAcks},
		{"something-else-under-an-acks-name", deliveryPrefix, stream(wakes, clients, "ordinary.x", natslayout.MapTo(oneAck)), RuleDeliveryPrefix, oneAck},
		{"acks-from-two-accounts-to-another-reader", deliveryPrefix, fromDaemonsAndClients(role, logsAcks), RuleDeliveryPrefix, logsAcks},
		{"acks-of-another-store-from-two-accounts", deliveryPrefix, fromDaemonsAndClients(wakes, copiesAcks), RuleDeliveryPrefix, copiesAcks},
		{"no-acks-from-two-accounts", deliveryPrefix, fromDaemonsAndClients(wakes, "ordinary.x"), RuleDeliveryPrefix, "ordinary.x"},
		{"a-third-account-hears-the-read-service", doubleDelivery, service(clients, fanout, sessionsAnswers), RuleDoubleDelivery, sessionsAnswers},
		{"one-call-from-two-accounts", doubleDelivery, service(fanout, store, "$JS.API.STREAM.MSG.GET.*"), RuleDoubleDelivery, "$JS.API.STREAM.MSG.GET.*"},

		{"clients-stream-live-mail", liveCrossing, stream(sessions, clients, natslayout.LiveSubjects, natslayout.SameName()), RuleCatchupLiveExport, natslayout.LiveSubjects},
		{"the-mails-copies-do-not-cross", liveCrossing, func(t *testing.T, in *Input) {
			dropStream(t, &in.Layout, mailboxes, sessions, natslayout.LiveSubjects)
		}, RuleCatchupLiveExport, "envoy.live.session.>"},
		{"the-mails-copies-do-not-cross-to-the-followers", liveCrossing, func(t *testing.T, in *Input) {
			dropStream(t, &in.Layout, mailboxes, programs, natslayout.LiveSubjects)
		}, RuleCatchupLiveExport, "envoy.live.session.>"},
		{"clients-send-a-follower-live-mail", liveCrossing, service(clients, programs, natslayout.LiveSubjects), RuleCatchupLiveExport, natslayout.LiveSubjects},
		{"the-role-services-stores-offer-live-mail", liveCrossing, service(role, sessions, natslayout.LiveSubjects), RuleCatchupLiveExport, natslayout.LiveSubjects},
		{"clients-stream-answers", sessionAnswer, stream(sessions, clients, sessionsAnswers, natslayout.SameName()), RuleSessionAnswer, sessionsAnswers},
		{"clients-stream-answers-under-another-name", sessionAnswer, stream(sessions, clients, "ordinary.x", natslayout.MapTo("_INBOX_envoy.session.ses_a.c.catchup.x")), RuleSessionAnswer, "_INBOX_envoy.session.ses_a.c.catchup.x"},
		{"clients-stream-answers-to-a-follower", sessionAnswer, stream(programs, clients, sessionsAnswers, natslayout.SameName()), RuleSessionAnswer, sessionsAnswers},
		{"the-role-service-answers-a-follower", sessionAnswer, service(clients, programs, sessionsRoleAnswers), RuleSessionAnswer, sessionsRoleAnswers},
		{"another-account-answers", sessionAnswer, service(fanout, sessions, sessionsAnswers), RuleSessionAnswer, sessionsAnswers},
		{"an-answer-by-its-exact-name", sessionAnswer, service(clients, sessions, "_INBOX_envoy.session.ses_a.c.catchup.x"), RuleSessionAnswer, "_INBOX_envoy.session.ses_a.c.catchup.x"},
		{"a-program-sends-a-sessions-call", sessionService, also(auditRead, one("envoy.roles.v1.send.session.>"), nil), RuleSessionService, sessionsRoleCalls},
		{"a-program-hears-a-sessions-call", sessionService, also(auditRead, nil, one(sessionsRoleCalls)), RuleSessionService, sessionsRoleCalls},
		{"a-program-answers-a-session", sessionService, also(auditRead, one(sessionsRoleAnswers), nil), RuleSessionService, sessionsRoleAnswers},
		{"clients-stream-a-name-of-catch-up", catchupLiveExport, stream(sessions, clients, "envoy.catchup.v1.ses_a.live.x", natslayout.SameName()), RuleCatchupLiveExport, "envoy.catchup.v1.ses_a.live.x"},
		{"a-sessions-call-as-a-service", catchupSessionImport, service(sessions, clients, sessionsList), RuleCatchupSessionImport, sessionsList},
		{"a-sessions-call-into-another-account", catchupSessionImport, stream(readService, sessions, sessionsList, natslayout.SameName()), RuleCatchupSessionImport, sessionsList},

		{"a-follower-asks-the-role-service", catchupSessionImport, stream(clients, programs, sessionsRoleCalls, natslayout.SameName()), RuleCatchupSessionImport, sessionsRoleCalls},

		{"a-follower-asks-the-server", sessionServerCall, also(follower, one("$JS.API.INFO"), nil), RuleSessionServerCall, "$JS.API.INFO"},
		{"a-follower-beside-a-store", sessionServerCall, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, "KV_envoy_role_outcomes", programs) }, RuleSessionServerCall, "KV_envoy_role_outcomes"},
		{"a-session-writes-to-dispatch-by-the-log", sessionServerCall, service(sessions, log, "notifications.dispatch.>"), RuleSessionServerCall, "notifications.dispatch.>"},
		{"a-follower-writes-to-an-agent", sessionServerCall, service(programs, log, natsgrant.SessionAgentSends), RuleSessionServerCall, natsgrant.SessionAgentSends},
		{"the-followers-call-a-store", sessionServerCall, service(programs, mailboxes, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"), RuleSessionServerCall, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"},
		{"a-session-asks-the-server", sessionServerCall, also(session, one("$JS.API.INFO"), nil), RuleSessionServerCall, "$JS.API.INFO"},
		{"a-session-asks-the-system-account", sessionServerCall, also(session, one("$SYS.REQ.USER.INFO"), nil), RuleSessionServerCall, "$SYS.REQ.USER.INFO"},
		{"a-session-beside-a-store", sessionServerCall, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, "KV_envoy_role_outcomes", sessions) }, RuleSessionServerCall, "KV_envoy_role_outcomes"},
		{"the-sessions-call-a-store", sessionServerCall, service(sessions, mailboxes, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"), RuleSessionServerCall, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"},

		{"a-call-by-its-exact-name", exactCrossing, service(clients, store, outcomesPurge), RuleExactCrossing, outcomesPurge},
		{"a-key-by-its-exact-name", exactCrossing, service(clients, store, "$KV.envoy_role_outcomes.x"), RuleExactCrossing, "$KV.envoy_role_outcomes.x"},
		{"a-call-that-hides-who-asks", callerShared, func(t *testing.T, in *Input) { serviceImport(t, &in.Layout, role, "$JS.API.INFO").Share = false }, RuleCallerShared, "$JS.API.INFO"},
		{"mail-that-names-who-sends", callerShared, func(t *testing.T, in *Input) { serviceImport(t, &in.Layout, fanout, sessionsMail).Share = true }, RuleCallerShared, sessionsMail},
		{"one-login-writes-and-answers", writesAndAnswers, also(roleStorage, one(sessionsAnswers), nil), RuleWritesAndAnswers, sessionsAnswers},
		{"one-login-writes-and-answers-everybody", writesAndAnswers, also(roleStorage, one("*.ses_a.>"), nil), RuleWritesAndAnswers, "*.ses_a.>"},
		{"a-login-that-may-not-write-asks-a-session", writesAndAnswers, also(auditRead, one("agentstream.*.control"), nil), RuleWritesAndAnswers, "_INBOX.*.ses_a.>"},
		{"a-login-that-may-not-write-asks-a-session-something-new", writesAndAnswers, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, sessions, clients, "envoy.question", natslayout.MapTo("envoy.asked"))
			mayAlso(in, auditRead, one("envoy.question"), nil)
		}, RuleWritesAndAnswers, "_INBOX.*.ses_a.>"},
		{"another-listener-answers-dispatch", writesAndAnswers, also(natslayout.Occupant{Kind: natsgrant.KindListener, User: natscred.ServiceUser}, one(answersToDispatch), nil), RuleWritesAndAnswers, answersToDispatch},
		{"the-listener-beside-dispatch-answers-everybody", writesAndAnswers, also(natslayout.Occupant{Kind: natsgrant.KindDispatchListener, User: natscred.ServiceUser}, one("_INBOX.>"), nil), RuleWritesAndAnswers, "_INBOX.>"},
		{"another-login-asks-the-listener-beside-dispatch", writesAndAnswers, also(auditRead, one("envoy.sends.v1.resolve.dispatch.*"), nil), RuleWritesAndAnswers, natsgrant.DispatchEndpointsReplyPrefix(testMachine) + ".>"},
		{"one-login-writes-and-answers-where-it-hears", writesAndAnswers, also(roleStorage, one("_INBOX.>"), one("_INBOX.>")), RuleWritesAndAnswers, "_INBOX.>"},

		{"another-login-sends-live-mail", liveMailSender, also(catchupAnswer, one("envoy.live.session.ses_a.c"), nil), RuleLiveMailSender, "catchup-answer/catchup-answer"},
		{"another-login-asks-as-the-operator", catchupOperatorPublish, also(auditRead, one("envoy.catchup.v1.report.operator"), nil), RuleCatchupOperatorPublish, "audit-read/service"},
		{"another-login-ends-a-sessions-list", catchupMoveEndPublish, also(auditRead, one("envoy.catchup.v1.move_end.tool.*"), nil), RuleCatchupMoveEndPublish, "audit-read/service"},
		{"another-login-hears-a-daemons-answers", daemonAnswers, also(releasedOperator, nil, one(daemonsAnswers)), RuleDaemonAnswers, "operator/service"},
		{"reports-that-do-not-cross", auditReports, func(t *testing.T, in *Input) {
			dropStream(t, &in.Layout, leases, clients, natsgrant.AuditSubject)
		}, RuleAuditReports, "envoy.audit.roleleases"},
		{"another-login-hears-the-reports", auditReports, also(releasedOperator, nil, one("envoy.audit.*")), RuleAuditReports, "envoy.audit.*"},
		{"another-login-hears-one-accounts-reports", auditReports, also(releasedOperator, nil, one("envoy.audit.store")), RuleAuditReports, "envoy.audit.*"},
		{"a-login-sends-a-report", auditReports, also(auditRead, one("envoy.audit.store"), nil), RuleAuditReports, "envoy.audit.*"},

		{"a-login-that-nobody-reviewed", reviewedLogin, func(_ *testing.T, in *Input) {
			in.Grants[unknown] = natsgrant.Permissions{Subscribe: one("ordinary.x")}
			place(&in.Layout, unknown, clients)
		}, RuleReviewedLogin, "example-kind/example-user"},
		{"a-login-in-another-account", reviewedLogin, places(natslayout.Occupant{Kind: natslayout.KindBackup, User: "backup-store"}, sessions), RuleReviewedLogin, "backup/backup-store"},
		{"a-follower-among-the-sessions", reviewedLogin, places(follower, sessions), RuleReviewedLogin, "program/"},
		{"a-login-without-a-place", userInGlobal, func(_ *testing.T, in *Input) {
			in.Grants[unknown] = natsgrant.Permissions{Subscribe: one("ordinary.x")}
		}, RuleUserInGlobal, "example-kind/example-user"},
		{"a-service-that-nobody-reviewed", reviewedCrossing, service(readService, store, "$JS.API.STREAM.INFO.KV_envoy_role_outcomes"), RuleReviewedCrossing, "$JS.API.STREAM.INFO.KV_envoy_role_outcomes"},
		{"a-stream-that-nobody-reviewed", reviewedCrossing, stream(clients, role, "ordinary.x", natslayout.SameName()), RuleReviewedCrossing, "ordinary.x"},
		{"a-mapping-that-nobody-reviewed", reviewedCrossing, func(t *testing.T, in *Input) {
			a := mustAccount(t, &in.Layout, clients)
			i := slices.IndexFunc(a.StreamImports, func(i natslayout.StreamImport) bool { return i.Subject == natsgrant.AuditSubject })
			a.StreamImports[i].Local = natslayout.MapTo("envoy.audit.elsewhere")
		}, RuleReviewedCrossing, natsgrant.AuditSubject},
		{"a-crossing-that-is-missing", reviewedCrossing, func(t *testing.T, in *Input) { dropServiceImport(t, &in.Layout, clients, sessionsRoleAnswers) }, RuleReviewedCrossing, sessionsRoleAnswers},
		{"a-call-that-gets-one-answer-of-many", reviewedCrossing, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, store, fanoutNext).Response = natslayout.Response{}
		}, RuleReviewedCrossing, fanoutNext},
		{"old-mail-that-gets-one-copy-of-many", reviewedCrossing, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, mailboxes, oldMailNext).Response = natslayout.Response{}
		}, RuleReviewedCrossing, oldMailNext},
		{"the-read-service-pulls-from-every-reader-of-mail", reviewedCrossing, service(readService, mailboxes, everyReadersNext), RuleReviewedCrossing, everyReadersNext},
		{"a-right-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, readService, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES")
		}, RuleRightWithoutCrossing, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"},
		{"a-lane-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, clients, "notifications.legion.*.worker")
		}, RuleRightWithoutCrossing, "notifications.legion.*.worker"},
		{"github-readings-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, clients, "notifications.envoy.github_rate.*.*")
		}, RuleRightWithoutCrossing, "notifications.envoy.github_rate.>"},
		{"a-github-reading-of-another-length", rightWithoutCrossing, func(t *testing.T, in *Input) {
			o := natslayout.Occupant{Kind: natsgrant.KindDispatch, User: natscred.ServiceUser}
			grant := in.Grants[o]
			require.NotEmpty(t, grant.Publish)
			grant.PublishDeny = slices.DeleteFunc(slices.Clone(grant.PublishDeny), func(deny string) bool { return deny == "notifications.envoy.github_rate.*.*.>" })
			in.Grants[o] = grant
		}, RuleRightWithoutCrossing, "notifications.envoy.github_rate.>"},
		{"a-write-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) { dropServiceImport(t, &in.Layout, role, "$KV.envoy_role_outcomes.>") }, RuleRightWithoutCrossing, "$KV.envoy_role_outcomes.>"},
		{"a-crossing-that-no-right-needs", crossingWithoutRight, service(readService, mailboxes, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0"), RuleCrossingWithoutRight, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0"},
		{"a-stream-that-no-right-needs", crossingWithoutRight, stream(sessions, clients, "notifications.envoy.deliver.*", natslayout.SameName()), RuleCrossingWithoutRight, "notifications.envoy.deliver.*"},
	}
}

func TestTheVerifierRefusesEachHoleAtNative(t *testing.T) {
	t.Parallel()
	require.Empty(t, Check(nativeInput(t)), "the declaration draws a refusal before any change")
	holes := nativeHoles()
	for _, hole := range holes {
		t.Run(hole.name, func(t *testing.T) {
			t.Parallel()
			in := nativeInput(t)
			hole.mutate(t, &in)
			requireRefusal(t, Check(in), hole.rule, hole.subject)
			alone := newJudge(in)
			hole.judges(alone)
			requireRefusal(t, alone.refusals, hole.rule, hole.subject)
			for _, rule := range rules {
				if _, silent := silentAtNative[ruleName(rule)]; silent {
					judged := newJudge(in)
					rule(judged)
					require.Empty(t, judged.refusals, "%s is listed as a rule with nothing to judge at native", ruleName(rule))
				}
			}
		})
	}
	t.Run("each-rule-judges-or-says-why-not", func(t *testing.T) {
		t.Parallel()
		var names []string
		for _, rule := range rules {
			name := ruleName(rule)
			names = append(names, name)
			_, silent := silentAtNative[name]
			require.NotEqual(t, silent, slices.ContainsFunc(holes, func(hole nativeHole) bool { return ruleName(hole.judges) == name }), "%s has a hole that it refuses, or a reason in silentAtNative", name)
		}
		for name := range silentAtNative {
			require.Contains(t, names, name)
		}
	})
}

func TestNoStepOfTheMoveTakesAcksFromTwoAccounts(t *testing.T) {
	t.Parallel()
	const acks = "$JS.ACK.ENVOY_NOTIFICATIONS.*.>"
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			in := productionInput(t, step)
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: natslayout.WakesAccount}, natslayout.Account{Name: natslayout.DaemonAccount})
			for _, from := range []string{natslayout.DaemonAccount, natslayout.ClientsAccount} {
				importStream(t, &in.Layout, natslayout.WakesAccount, from, acks, natslayout.SameName())
			}
			requireRefusal(t, Check(in), RuleDeliveryPrefix, acks)
		})
	}
}

func TestACrossingByAPatternStaysOutOfTheExactNameRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject string }{
		{"a-stores-keys", "$KV.envoy_role_outcomes.>"},
		{"the-keys-of-one-level", "$KV.envoy_role_outcomes.*"},
		{"a-read", "$JS.API.STREAM.INFO.KV_envoy_role_outcomes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := nativeInput(t)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, row.subject)
			requireNoRefusal(t, Check(in), RuleExactCrossing)
		})
	}
}
