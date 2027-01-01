package verify

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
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
	in.StaticKinds = map[string]string{authServiceUser: StaticAuthService}
	return in
}

func nativeGrants(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	session, err := natsgrant.NativeSession("ses_a", strings.Repeat("a", 64))
	require.NoError(t, err)
	roleServiceWithLiveMail := natsgrant.RoleService()
	roleServiceWithLiveMail.Publish = append(slices.Clone(roleServiceWithLiveMail.Publish), "envoy.live.session.>")
	return map[string]natsgrant.Permissions{
		natslayout.KindSession:     session,
		natsgrant.KindCatchupStore: natsgrant.CatchupStore(),
		natsgrant.KindRoleStorage:  natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage),
		natsgrant.KindRoleService:  roleServiceWithLiveMail,
		natsgrant.KindFanout: {
			Publish: []string{
				"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.fence.>", "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES",
				"$JS.API.STREAM.MSG.GET.KV_envoy_fanout_liveness", "$JS.API.DIRECT.GET.KV_envoy_fanout", "$JS.API.INFO",
			},
			Subscribe: []string{"_INBOX_fixture_fanout.>"},
		},
	}
}

func ruleName(rule func(*judge)) string {
	name := runtime.FuncForPC(reflect.ValueOf(rule).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

var silentAtNative = map[string]string{
	"notificationsAccount":  "it places the notification stream, which the new servers do not have",
	"closedCrossing":        "it judges the first hold alone, whose clients write into the notification stream",
	"legionLane":            "it judges what crosses into the notification stream",
	"wakeCrossing":          "it judges what crosses into the notification stream",
	"clickHouseAccount":     "ClickHouse's reader has no place there",
	"freeNameDeny":          "it judges a reader on the notification stream",
	"contextSourceCrossing": "the context records stand with the notification stream, which takes them as a source",
	"flowControlExport":     "it judges the flow control between the context records and the notification stream",
	"readerReset":           "it judges fan-out's readers, and a layout of the new servers names none",
	"closedListCaptured":    "its list is of what the notification stream captures",
	"closedListCrossed":     "its list is of what crosses into the notification stream at the first hold",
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
		readService                          = natslayout.CatchupStoreAccount
		sessionsMail                         = "notifications.envoy.mailbox.session.>"
		sessionsAnswers                      = "_INBOX_envoy.session.*.*.catchup.>"
		sessionsList                         = "envoy.catchup.v1.*.session.>"
		fanoutDirectGet                      = "$JS.API.DIRECT.GET.KV_envoy_fanout"
		sessionsRoleCalls                    = "envoy.roles.v1.*.session.>"
		sessionsRoleAnswers                  = "_INBOX_envoy.session.*.*.roles.>"
		outcomesPurge                        = "$JS.API.STREAM.PURGE.KV_envoy_role_outcomes"
		leasesCreate                         = "$JS.API.STREAM.CREATE.KV_envoy_role_leases"
		mailCreate                           = "$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES.>"
		daemonsAnswers                       = "_INBOX_envoy.daemon.example.role.>"
	)
	catchupStore := natslayout.Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.CatchupStoreUser}
	catchupAnswer := natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}
	auditRead := natslayout.Occupant{Kind: natsgrant.KindAuditRead, User: natscred.ServiceUser}
	session := natslayout.Occupant{Kind: natslayout.KindSession}
	unknown := natslayout.Occupant{Kind: "example-kind", User: "example-user"}
	service := func(to, from, subject, alias string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, to, from, subject, alias) }
	}
	stream := func(to, from, subject string, local natslayout.Local) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importStream(t, &in.Layout, to, from, subject, local) }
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
			streams.Streams = append(streams.Streams, "KV_envoy_presence")
		}, RuleStorePlaced, "KV_envoy_presence"},
		{"a-store-in-another-account", storePlaced, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, "KV_envoy_role_leases", store) }, RuleStorePlaced, "KV_envoy_role_leases"},
		{"an-export-to-everybody", exportDestination, func(t *testing.T, in *Input) { serviceExport(t, &in.Layout, mailboxes, sessionsMail).To = nil }, RuleExportDestination, sessionsMail},
		{"an-account-passes-a-call-on", serviceRelay, service(fanout, clients, natslayout.LiveSubjects, ""), RuleServiceRelay, natslayout.LiveSubjects},
		{"a-store-account-calls-another", operatorImport, service(store, mailboxes, mailboxesDelete, "$JS.mail.API.DELETE"), RuleOperatorImport, mailboxesDelete},
		{"a-store-account-calls-another-by-the-same-name", jsapiAlias, service(store, mailboxes, mailboxesDelete, ""), RuleJSAPIAlias, mailboxesDelete},
		{"a-store-account-takes-a-service", jetStreamAccountImport, service(store, clients, "ordinary.x", ""), RuleJetStreamAccountImport, "ordinary.x"},

		{"clients-write-a-sessions-mail", classification, service(clients, mailboxes, sessionsMail, ""), RuleClassification, sessionsMail},
		{"role-mail-without-its-number", classification, service(role, mailboxes, "notifications.envoy.mailbox.role.*.*.*", ""), RuleClassification, "notifications.envoy.mailbox.role.*.hold.barrier"},
		{"clients-write-a-repairs-barrier", routeExclusion, service(clients, mailboxes, bus.MailboxHoldBarrier, ""), RuleRouteExclusion, bus.MailboxHoldBarrier},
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
		{"a-reader-that-deletes", readerAccount, service("READER_STORE", store, "$JS.API.STREAM.PURGE.*", ""), RuleReaderAccount, "$JS.API.STREAM.PURGE.*"},
		{"a-reader-that-moves-a-leader", readerAccount, service("READER_STORE", store, "$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_role_outcomes", ""), RuleReaderAccount, "$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_role_outcomes"},
		{"clients-delete-mail", deleteImport, service(clients, mailboxes, mailboxesDelete, ""), RuleDeleteImport, mailboxesDelete},
		{"the-role-service-reads-a-checkpoint", bookingImport, service(role, store, checkpointKeyGet, ""), RuleBookingImport, checkpointKeyGet},
		{"clients-read-fan-outs-state", fanoutCrossing, service(clients, store, fanoutStreamGet, ""), RuleFanoutCrossing, fanoutStreamGet},
		{"dispatch-reads-the-control-stream", controlDirectGet, also(dispatchOccupant, one(controlKeyGets), nil), RuleControlDirectGet, controlKeyGets},
		{"clients-hear-the-watch-of-the-leases", leaseWatchCrossing, stream(clients, leases, natsgrant.RoleStorageInbox+".>", natslayout.SameName()), RuleLeaseWatchCrossing, natsgrant.RoleStorageInbox + ".>"},

		{"two-stores-and-somebody-who-writes-one", containmentAccount, service(readService, mailboxes, mailCreate, ""), RuleContainmentAccount, "notifications.envoy.mailbox.role.0.*.*.*"},
		{"a-reader-without-a-name", fiveTokenCreate, also(roleStorage, one("$JS.API.CONSUMER.CREATE.KV_envoy_role_leases"), nil), RuleFiveTokenCreate, "$JS.API.CONSUMER.CREATE.KV_envoy_role_leases"},
		{"another-login-makes-a-store", streamConfigCut, service(role, leases, leasesCreate, ""), RuleStreamConfigCut, leasesCreate},
		{"one-name-from-two-accounts", deliveryPrefix, stream(role, succession, natsgrant.RoleStorageInbox+".>", natslayout.SameName()), RuleDeliveryPrefix, natsgrant.RoleStorageInbox + ".>"},
		{"one-call-from-two-accounts", doubleDelivery, service(fanout, store, "$JS.API.STREAM.MSG.GET.*", ""), RuleDoubleDelivery, "$JS.API.STREAM.MSG.GET.*"},
		{"a-listed-pair", disjointPair, func(_ *testing.T, in *Input) {
			in.Layout.Disjoint = append(in.Layout.Disjoint, natslayout.DisjointPair{Account: store, First: "$JS.FC.a.>", Second: "$JS.FC.b.>", FirstForm: "$JS.FC.a.x", SecondForm: "$JS.FC.b.x"})
		}, RuleDisjointPair, "$JS.FC.b.>"},

		{"clients-stream-live-mail", liveCrossing, stream(sessions, clients, natslayout.LiveSubjects, natslayout.SameName()), RuleCatchupLiveExport, natslayout.LiveSubjects},
		{"the-mails-copies-do-not-cross", liveCrossing, func(t *testing.T, in *Input) {
			dropStream(t, &in.Layout, mailboxes, sessions, natslayout.LiveSubjects)
		}, RuleCatchupLiveExport, "envoy.live.session.>"},
		{"the-role-services-stores-offer-live-mail", liveCrossing, service(role, sessions, natslayout.LiveSubjects, ""), RuleCatchupLiveExport, natslayout.LiveSubjects},
		{"clients-stream-answers", sessionAnswer, stream(sessions, clients, sessionsAnswers, natslayout.SameName()), RuleSessionAnswer, sessionsAnswers},
		{"clients-stream-answers-under-another-name", sessionAnswer, stream(sessions, clients, "ordinary.x", natslayout.MapTo("_INBOX_envoy.session.ses_a.c.catchup.x")), RuleSessionAnswer, "_INBOX_envoy.session.ses_a.c.catchup.x"},
		{"another-account-answers", sessionAnswer, service(fanout, sessions, sessionsAnswers, ""), RuleSessionAnswer, sessionsAnswers},
		{"an-answer-by-its-exact-name", sessionAnswer, service(clients, sessions, "_INBOX_envoy.session.ses_a.c.catchup.x", ""), RuleSessionAnswer, "_INBOX_envoy.session.ses_a.c.catchup.x"},
		{"a-program-sends-a-sessions-call", sessionService, also(auditRead, one("envoy.roles.v1.send.session.>"), nil), RuleSessionService, sessionsRoleCalls},
		{"a-program-hears-a-sessions-call", sessionService, also(auditRead, nil, one(sessionsRoleCalls)), RuleSessionService, sessionsRoleCalls},
		{"a-program-answers-a-session", sessionService, also(auditRead, one(sessionsRoleAnswers), nil), RuleSessionService, sessionsRoleAnswers},
		{"clients-stream-a-name-of-catch-up", catchupLiveExport, stream(sessions, clients, "envoy.catchup.v1.ses_a.live.x", natslayout.SameName()), RuleCatchupLiveExport, "envoy.catchup.v1.ses_a.live.x"},
		{"a-sessions-call-as-a-service", catchupSessionImport, service(sessions, clients, sessionsList, ""), RuleCatchupSessionImport, sessionsList},
		{"a-sessions-call-into-another-account", catchupSessionImport, stream(readService, sessions, sessionsList, natslayout.SameName()), RuleCatchupSessionImport, sessionsList},

		{"a-session-asks-the-server", sessionServerCall, also(session, one("$JS.API.INFO"), nil), RuleSessionServerCall, "$JS.API.INFO"},
		{"a-session-asks-the-system-account", sessionServerCall, also(session, one("$SYS.REQ.USER.INFO"), nil), RuleSessionServerCall, "$SYS.REQ.USER.INFO"},
		{"a-session-beside-a-store", sessionServerCall, func(t *testing.T, in *Input) { moveStream(t, &in.Layout, "KV_envoy_role_outcomes", sessions) }, RuleSessionServerCall, "KV_envoy_role_outcomes"},
		{"the-sessions-call-a-store", sessionServerCall, service(sessions, mailboxes, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", ""), RuleSessionServerCall, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"},

		{"a-call-by-its-exact-name", exactCrossing, service(clients, store, outcomesPurge, ""), RuleExactCrossing, outcomesPurge},
		{"a-key-by-its-exact-name", exactCrossing, service(clients, store, "$KV.envoy_role_outcomes.x", ""), RuleExactCrossing, "$KV.envoy_role_outcomes.x"},
		{"a-call-under-another-name", serverCallAlias, service(clients, store, outcomesPurge, "ordinary.purge"), RuleServerCallAlias, outcomesPurge},
		{"a-service-under-a-calls-name", serverCallAlias, service(role, sessions, "ordinary.x", "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"), RuleServerCallAlias, "ordinary.x"},
		{"a-call-that-hides-who-asks", callerShared, func(t *testing.T, in *Input) { serviceImport(t, &in.Layout, role, "$JS.API.INFO").Share = false }, RuleCallerShared, "$JS.API.INFO"},
		{"mail-that-names-who-sends", callerShared, func(t *testing.T, in *Input) { serviceImport(t, &in.Layout, fanout, sessionsMail).Share = true }, RuleCallerShared, sessionsMail},
		{"one-login-writes-and-answers", writesAndAnswers, also(roleStorage, one(sessionsAnswers), nil), RuleWritesAndAnswers, sessionsAnswers},
		{"one-login-writes-and-answers-everybody", writesAndAnswers, also(roleStorage, one("*.ses_a.>"), nil), RuleWritesAndAnswers, "*.ses_a.>"},
		{"one-login-writes-and-answers-where-it-hears", writesAndAnswers, also(roleStorage, one("_INBOX.>"), one("_INBOX.>")), RuleWritesAndAnswers, "_INBOX.>"},

		{"another-login-sends-live-mail", liveMailSender, also(catchupAnswer, one("envoy.live.session.ses_a.c"), nil), RuleLiveMailSender, "catchup-answer/catchup-answer"},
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
		{"a-login-without-a-place", userInGlobal, func(_ *testing.T, in *Input) {
			in.Grants[unknown] = natsgrant.Permissions{Subscribe: one("ordinary.x")}
		}, RuleUserInGlobal, "example-kind/example-user"},
		{"a-service-that-nobody-reviewed", reviewedCrossing, service(readService, store, "$JS.API.STREAM.INFO.KV_envoy_role_outcomes", ""), RuleReviewedCrossing, "$JS.API.STREAM.INFO.KV_envoy_role_outcomes"},
		{"a-stream-that-nobody-reviewed", reviewedCrossing, stream(clients, role, "ordinary.x", natslayout.SameName()), RuleReviewedCrossing, "ordinary.x"},
		{"a-mapping-that-nobody-reviewed", reviewedCrossing, func(t *testing.T, in *Input) {
			a := mustAccount(t, &in.Layout, clients)
			i := slices.IndexFunc(a.StreamImports, func(i natslayout.StreamImport) bool { return i.Subject == natsgrant.AuditSubject })
			a.StreamImports[i].Local = natslayout.MapTo("envoy.audit.elsewhere")
		}, RuleReviewedCrossing, natsgrant.AuditSubject},
		{"a-crossing-that-is-missing", reviewedCrossing, func(t *testing.T, in *Input) { dropServiceImport(t, &in.Layout, clients, sessionsRoleAnswers) }, RuleReviewedCrossing, sessionsRoleAnswers},
		{"a-call-that-gets-one-answer-of-many", reviewedCrossing, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, store, fanoutDirectGet).Response = natslayout.Response{}
		}, RuleReviewedCrossing, fanoutDirectGet},
		{"a-right-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, readService, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES")
		}, RuleRightWithoutCrossing, "$JS.API.STREAM.INFO.ENVOY_MAILBOXES"},
		{"a-write-that-nothing-carries", rightWithoutCrossing, func(t *testing.T, in *Input) { dropServiceImport(t, &in.Layout, role, "$KV.envoy_role_outcomes.>") }, RuleRightWithoutCrossing, "$KV.envoy_role_outcomes.>"},
		{"a-crossing-that-no-right-needs", crossingWithoutRight, service(readService, mailboxes, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0", ""), RuleCrossingWithoutRight, "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0"},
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
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, row.subject, "")
			requireNoRefusal(t, Check(in), RuleExactCrossing)
		})
	}
}

func TestTheAuditReaderMayAskForTheServersInfoAtNative(t *testing.T) {
	t.Parallel()
	in := nativeInput(t)
	require.Equal(t, natslayout.StoreAccount, serviceImport(t, &in.Layout, natslayout.ClientsAccount, "$JS.API.INFO").From)
	require.True(t, serviceImport(t, &in.Layout, natslayout.ClientsAccount, "$JS.API.INFO").Share)
	mayAlso(&in, natslayout.Occupant{Kind: natsgrant.KindAuditRead, User: natscred.ServiceUser}, []string{"$JS.API.INFO"}, nil)
	require.Empty(t, Check(in))
}
