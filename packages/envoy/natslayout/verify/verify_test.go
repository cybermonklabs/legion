package verify

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

const testMachine = "m1"

var (
	fixtureServices = []natslayout.ContextService{
		{
			Subject:  "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
			Local:    "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
			Response: natslayout.Response{Type: topology.ResponseSingleton},
		},
		{
			Subject:  "$JS.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
			Local:    "$JS.envoyctx.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
			Response: natslayout.Response{Type: topology.ResponseSingleton},
		},
		{Subject: "$JS.FC.KV_envoy_context_records.>", Local: "$JS.FC.KV_envoy_context_records.>", Response: natslayout.Response{Type: topology.ResponseSingleton}},
		{Subject: "$JS.FC.*.*.KV_envoy_context_records.>", Local: "$JS.FC.*.*.KV_envoy_context_records.>", Response: natslayout.Response{Type: topology.ResponseSingleton}},
	}
	fixtureStreams = []natslayout.ContextStream{{Subject: "envoyctx.deliver.>"}}
	fixtureReaders = []natslayout.Reader{
		{Stream: "KV_envoy_presence", Durable: "fanout-presence-0"},
		{Stream: "KV_envoy_session_positions", Durable: "fanout-positions-0"},
	}
)

func declared(t *testing.T, step natslayout.Step, in natslayout.Inputs) natslayout.Layout {
	t.Helper()
	l, err := natslayout.Declared(step, in)
	require.NoError(t, err, "natslayout.Declared(%q)", step)
	return l
}

func kindGrants(t *testing.T, l natslayout.Layout) Grants {
	t.Helper()
	writers := reviewed.WriterGrants()
	edge, err := natsgrant.Edge(testMachine, []string{"P1"})
	require.NoError(t, err)
	proof, err := natsgrant.ProofFrontier([]string{"P1"})
	require.NoError(t, err)
	grants := Grants{}
	for _, p := range l.Placements {
		var grant natsgrant.Permissions
		switch p.Kind {
		case natsgrant.KindDispatch:
			grant = natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
		case natsgrant.KindListener:
			grant = natsgrant.FamilyDeny(natsgrant.Listener(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
		case natsgrant.KindWebhookListener:
			grant = natsgrant.FamilyDeny(natsgrant.WebhookListener(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
		case natsgrant.KindIntakeReceiver:
			grant = natsgrant.IntakeReceiver()
		case natsgrant.KindDaemon:
			grant = natsgrant.Daemon()
		case natsgrant.KindMeasure:
			grant = natsgrant.Measure()
		case natsgrant.KindBrokerWake:
			grant = natsgrant.BrokerWake()
		case natsgrant.KindJSRead:
			grant = natsgrant.JSRead()
		case natsgrant.KindProofFrontier:
			grant = proof
		case natsgrant.KindStepDown:
			grant = natsgrant.StepDown()
		case natsgrant.KindOSSVFind:
			grant = natsgrant.OSSVFind()
		case natsgrant.KindOSSVFindConsumers:
			grant = natsgrant.OSSVFindConsumers()
		case natsgrant.KindTopology:
			grant = natsgrant.Topology()
		case natsgrant.KindEdgeListener:
			grant = edge
		case natsgrant.KindAuditRead:
			grant = natsgrant.AuditRead()
		case natsgrant.KindAuditDrill:
			grant = natsgrant.AuditDrill()
		case natsgrant.KindAuditDrillControl:
			grant = natsgrant.AuditDrillControl()
		case natsgrant.KindProbe:
			grant = natsgrant.HoldProbe()
		case natsgrant.KindConsumerAge:
			grant = natsgrant.ConsumerAge()
		case natsgrant.KindConsumerDrill:
			grant = natsgrant.ConsumerDrill()
		case natsgrant.KindCaptureRead:
			grant = natsgrant.CaptureRead()
		case natsgrant.KindClickHouse:
			grant = natsgrant.ClickHouse()
		case natsgrant.KindFanout:
			grant = writers[reviewed.IdentityFanout]
		case natsgrant.KindCatchupStore:
			grant = writers[reviewed.IdentityCatchupStore]
		case natslayout.KindSession:
			grant = natsgrant.SessionPattern()
		case natsgrant.KindOperator:
			switch {
			case p.Account == natslayout.SystemAccount:
				grant = natsgrant.HoldCensus()
			case p.Account == natslayout.ClientsAccount:
				grant = natsgrant.Operator(natsgrant.OperatorPhasePrepare)
			default:
				a, ok := l.Account(p.Account)
				require.True(t, ok, "the operator user %s sits in %s, which the step does not declare", p.User, p.Account)
				grant = natsgrant.OperatorHeldIn(a.JetStream.Streams)
			}
		default:
			continue
		}
		grants[p.Occupant] = grant
	}
	return grants
}

func productionInput(t *testing.T, step natslayout.Step) Input {
	t.Helper()
	in, err := natslayout.TopologyInputs(nil)
	require.NoError(t, err)
	l := declared(t, step, in)
	return InputFor(l, kindGrants(t, l))
}

func fixtureInput(t *testing.T, step natslayout.Step) Input {
	t.Helper()
	l := declared(t, step, natslayout.Inputs{
		ContextSourceServices: fixtureServices,
		ContextSourceStreams:  fixtureStreams,
		FanoutReaders:         fixtureReaders,
	})
	return InputFor(l, kindGrants(t, l))
}

func TestTheDeclaredStepsPass(t *testing.T) {
	in := productionInput(t, session)
	require.NotEmpty(t, in.CutWriters, "the session step is judged against the writer sets each planned cut leaves")
	require.Equal(t, CutWriters(session), in.CutWriters)
	require.Empty(t, Check(in))
	t.Run("edge-machines", func(t *testing.T) {
		edged, err := natslayout.TopologyInputs([]string{testMachine, "host.example"})
		require.NoError(t, err)
		l := declared(t, session, edged)
		require.Empty(t, Check(InputFor(l, kindGrants(t, l))))
	})
}

// Judged against today's listener and webhook listener grants in place of their cut writer sets,
// the session step draws only stream-config-cut refusals, each naming the creator and the
// stream it creates consumers on or configures.
func TestTheSessionStepRefusesTodaysListenerGrant(t *testing.T) {
	in := productionInput(t, natslayout.StepSession)
	in.CutWriters[natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}] = natsgrant.Listener(testMachine, natslayout.StoreAccountWords())
	in.CutWriters[natslayout.Occupant{Kind: natsgrant.KindWebhookListener, User: "service"}] = natsgrant.WebhookListener(testMachine, natslayout.StoreAccountWords())
	refusals := Check(in)
	require.NotEmpty(t, refusals)
	for _, r := range refusals {
		require.Equal(t, RuleStreamConfigCut, r.Rule, "%v", r)
		require.NotEmpty(t, r.Creator, "%v", r)
		require.NotEmpty(t, r.Stream, "%v", r)
	}
	for _, want := range []struct{ creator, stream, subject string }{
		{"listener/service", "ENVOY_NOTIFICATIONS", "$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS"},
		{"listener/service", "ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"},
		{"listener/service", "KV_envoy_consumer_repairs", "$JS.API.STREAM.CREATE.KV_envoy_consumer_repairs"},
		{"webhook-listener/service", "ENVOY_CI_EVENTS", "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS"},
		{"webhook-listener/service", "ENVOY_CI_EVENTS", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>"},
	} {
		require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool {
			return r.Subject == want.subject && r.Creator == want.creator && r.Stream == want.stream
		}), "no refusal names %s's %s on %s: %v", want.creator, want.subject, want.stream, refusals)
	}
}

func TestTheCoverageGuardRefusesAnUnknownDeclaredSubject(t *testing.T) {
	captures := bus.StreamCarriedSubjects()
	require.Empty(t, UncoveredCaptures(captures), "the stream's own captures")

	unknown := []string{"notifications.envoy.zz.x", "notifications.envoy.zz.>", "notifications.envoy.deadletter.>", "notifications.>"}
	require.Equal(t, unknown, UncoveredCaptures(append(slices.Clone(captures), unknown...)))
	require.Empty(t, UncoveredCaptures([]string{"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.r.*.*", "notifications.envoy.mailbox.>", "$KV.envoy_interests.>"}))

	for _, c := range []struct{ subject, row string }{
		{"notifications.envoy.mailbox.hold.barrier", "notifications.envoy.mailbox.hold.barrier"},
		{"notifications.envoy.mailbox.session.s1", "notifications.envoy.mailbox.session.>"},
		{"notifications.envoy.mailbox.>", "notifications.envoy.mailbox.>"},
		{"notifications.envoy.kept.role.p1", "notifications.envoy.kept.role.>"},
	} {
		family, ok := Covered(c.subject)
		require.True(t, ok, "%s lies under no row", c.subject)
		require.Equal(t, c.row, family.Pattern, c.subject)
	}
	for _, subject := range []string{"notifications.envoy.zz", "notifications.envoy.kept.>", "notifications.envoy.kept.zz.x"} {
		_, ok := Covered(subject)
		require.False(t, ok, subject)
	}

	in := productionInput(t, session)
	in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.x")
	requireRefusal(t, Check(in), RuleFamilyCoverage, "notifications.envoy.zz.x")
}

func TestTheClosedListHoldsOnlyCapturedFamilies(t *testing.T) {
	in := productionInput(t, session)
	captures := in.Captures[bus.Stream]
	for _, family := range append(reviewed.ClosedCrossings(), reviewed.LegionLanes()...) {
		require.True(t, slices.ContainsFunc(captures, func(c string) bool { return subjectUnder(family, c) }), "no capture of %s covers %s", bus.Stream, family)
	}
	require.Empty(t, Check(in))

	in.rows.closed = append(in.rows.closed, "notifications.envoy.deliver.>")
	requireRefusal(t, Check(in), RuleClosedListCaptured, "notifications.envoy.deliver.>")
}

func requireRefusal(t *testing.T, refusals []Refusal, rule Rule, subject string) {
	t.Helper()
	require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool { return r.Rule == rule && r.Subject == subject }),
		"no %s refusal names %s among %v", rule, subject, refusals)
}

func requireNoRefusal(t *testing.T, refusals []Refusal, rule Rule) {
	t.Helper()
	require.False(t, slices.ContainsFunc(refusals, func(r Refusal) bool { return r.Rule == rule }), "a %s refusal among %v", rule, refusals)
}

func mustAccount(t *testing.T, l *natslayout.Layout, name string) *natslayout.Account {
	t.Helper()
	i := slices.IndexFunc(l.Accounts, func(a natslayout.Account) bool { return a.Name == name })
	require.GreaterOrEqual(t, i, 0, "the step declares no account %s", name)
	return &l.Accounts[i]
}

var (
	wideStatic      = natslayout.Occupant{Kind: natslayout.KindStatic, User: "fixture-wide"}
	plannedStatic   = natslayout.Occupant{Kind: natslayout.KindStatic, User: "role-marker-collector"}
	fixtureOperator = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "fixture"}
)

func wideGrant(denied ...string) natsgrant.Permissions {
	return natsgrant.Permissions{Publish: []string{">"}, PublishDeny: append([]string{
		bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier, "$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>",
	}, denied...)}
}

func importService(t *testing.T, l *natslayout.Layout, to, from, subject, alias string) {
	t.Helper()
	exporter := mustAccount(t, l, from)
	if i := slices.IndexFunc(exporter.ServiceExports, func(e natslayout.ServiceExport) bool { return e.Subject == subject }); i >= 0 {
		exporter.ServiceExports[i].To = append(exporter.ServiceExports[i].To, to)
	} else {
		exporter.ServiceExports = append(exporter.ServiceExports, natslayout.ServiceExport{Subject: subject, To: []string{to}})
	}
	importer := mustAccount(t, l, to)
	importer.ServiceImports = append(importer.ServiceImports, natslayout.ServiceImport{Subject: subject, From: from, Alias: alias})
}

func importStream(t *testing.T, l *natslayout.Layout, to, from, subject string, local natslayout.Local) {
	t.Helper()
	exporter := mustAccount(t, l, from)
	exporter.StreamExports = append(exporter.StreamExports, natslayout.StreamExport{Subject: subject, To: []string{to}})
	importer := mustAccount(t, l, to)
	importer.StreamImports = append(importer.StreamImports, natslayout.StreamImport{Subject: subject, From: from, Local: local})
}

func dropServiceImport(t *testing.T, l *natslayout.Layout, account, subject string) {
	t.Helper()
	a := mustAccount(t, l, account)
	before := len(a.ServiceImports)
	a.ServiceImports = slices.DeleteFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == subject })
	require.Less(t, len(a.ServiceImports), before, "%s imports no service %s", account, subject)
}

func dropStreamImport(t *testing.T, l *natslayout.Layout, account, from, subject string) {
	t.Helper()
	a := mustAccount(t, l, account)
	before := len(a.StreamImports)
	a.StreamImports = slices.DeleteFunc(a.StreamImports, func(i natslayout.StreamImport) bool { return i.From == from && i.Subject == subject })
	require.Less(t, len(a.StreamImports), before, "%s imports no stream %s from %s", account, subject, from)
}

func serviceImport(t *testing.T, l *natslayout.Layout, account, subject string) *natslayout.ServiceImport {
	t.Helper()
	a := mustAccount(t, l, account)
	i := slices.IndexFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == subject })
	require.GreaterOrEqual(t, i, 0, "%s imports no service %s", account, subject)
	return &a.ServiceImports[i]
}

func serviceExport(t *testing.T, l *natslayout.Layout, account, subject string) *natslayout.ServiceExport {
	t.Helper()
	a := mustAccount(t, l, account)
	i := slices.IndexFunc(a.ServiceExports, func(e natslayout.ServiceExport) bool { return e.Subject == subject })
	require.GreaterOrEqual(t, i, 0, "%s exports no service %s", account, subject)
	return &a.ServiceExports[i]
}

func moveStream(t *testing.T, l *natslayout.Layout, stream, to string) {
	t.Helper()
	moved := false
	for i := range l.Accounts {
		if js := l.Accounts[i].JetStream; js != nil && slices.Contains(js.Streams, stream) {
			js.Streams = slices.DeleteFunc(js.Streams, func(s string) bool { return s == stream })
			moved = true
		}
	}
	require.True(t, moved, "no account holds %s", stream)
	target := mustAccount(t, l, to)
	if target.JetStream == nil {
		target.JetStream = &natslayout.JetStream{}
	}
	target.JetStream.Streams = append(target.JetStream.Streams, stream)
}

func place(l *natslayout.Layout, o natslayout.Occupant, account string) {
	l.Placements = slices.DeleteFunc(l.Placements, func(p natslayout.Placement) bool { return p.Occupant == o })
	l.Placements = append(l.Placements, natslayout.Placement{Occupant: o, Account: account})
}

func dropAccount(t *testing.T, l *natslayout.Layout, name string) {
	t.Helper()
	before := len(l.Accounts)
	l.Accounts = slices.DeleteFunc(l.Accounts, func(a natslayout.Account) bool { return a.Name == name })
	require.Less(t, len(l.Accounts), before, "the step declares no account %s", name)
}

var (
	fanoutOccupant       = natslayout.Occupant{Kind: natsgrant.KindFanout, User: "service"}
	roleStorage          = natslayout.Occupant{Kind: reviewed.IdentityRoleStorage, User: "service"}
	roleNonWriter        = natslayout.Occupant{Kind: reviewed.IdentityRoleNonWriter, User: "service"}
	sessionOccupant      = natslayout.Occupant{Kind: natslayout.KindSession}
	daemonOccupant       = natslayout.Occupant{Kind: natsgrant.KindDaemon, User: natscred.ServiceUser}
	catchupAnswer        = natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.ServiceUser}
	intakeReceiver       = natslayout.Occupant{Kind: natsgrant.KindIntakeReceiver, User: natscred.ServiceUser}
	releasedOperator     = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "service"}
	notificationsCreate  = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS"
	readinessKeyGet      = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
	fanoutStreamGet      = "$JS.API.DIRECT.GET.KV_envoy_fanout"
	checkpointKeyGet     = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.*"
	checkpointOneKeyGet  = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0"
	notificationsDelete  = "$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS"
	mailboxesDelete      = "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES"
	session              = natslayout.StepSession
	contextInfo          = fixtureServices[0]
	contextReset         = fixtureServices[1]
	contextFlowFirst     = fixtureServices[2]
	contextFlowSecond    = fixtureServices[3]
	mailboxCapture       = []string{"notifications.envoy.mailbox.>"}
	readerPresenceReset  = "$JS.API.CONSUMER.RESET.KV_envoy_presence.fanout-presence-0"
	readerPresenceCreate = "$JS.API.CONSUMER.CREATE.KV_envoy_presence.fanout-presence-0"
	dispatchOccupant     = natslayout.Occupant{Kind: natsgrant.KindDispatch, User: natscred.ServiceUser}
	controlKeyGets       = "$JS.API.DIRECT.GET.ENVOY_CONTROL.>"
	operatorFanoutLane   = natsgrant.Permissions{Publish: []string{"notifications.envoy.control.fanout.zz"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
)

type verifierRow struct {
	name    string
	step    natslayout.Step
	mutate  func(t *testing.T, in *Input)
	rule    Rule
	subject string
	pass    bool
}

func verifierRows() []verifierRow {
	intakeDeliveries := bus.IntakeDeliverySubjects + ".github.>"
	intakeBodies := "$O." + bus.IntakeBodiesBucket + ".C.>"
	rows := []verifierRow{
		{"intake-deliveries-crossing-into-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, intakeDeliveries, "")
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"intake-bodies-crossing-into-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, intakeBodies, "")
		}, RuleClassification, "$O." + bus.IntakeBodiesBucket + ".>", false},
		{"intake-crossing-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, intakeDeliveries, "")
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"intake-receiver-in-clients", session, func(t *testing.T, in *Input) {
			i := slices.IndexFunc(in.Layout.Placements, func(p natslayout.Placement) bool { return p.Occupant == intakeReceiver })
			require.GreaterOrEqual(t, i, 0, "the step places no intake receiver")
			in.Layout.Placements[i].Account = natslayout.ClientsAccount
		}, RuleClassification, natsgrant.KindIntakeReceiver + "/" + natscred.ServiceUser, false},
		{"intake-fence-crossed", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.GlobalAccount, bus.IntakeDeliverySubjects+".>", "")
		}, RuleClassification, bus.IntakeDeliveryFenceSubject, false},
		{"intake-fence-row-dropped", session, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == bus.IntakeDeliveryFenceSubject })
		}, RuleFamilyCoverage, bus.IntakeDeliveryFenceSubject, false},
		{"intake-store-left-out", session, func(t *testing.T, in *Input) {
			global := mustAccount(t, &in.Layout, natslayout.GlobalAccount)
			global.JetStream.Streams = slices.DeleteFunc(slices.Clone(global.JetStream.Streams), func(s string) bool { return s == bus.IntakeDeliveriesStream })
		}, RuleStorePlaced, bus.IntakeDeliveriesStream, false},
		{"intake-bodies-store-left-out", session, func(t *testing.T, in *Input) {
			global := mustAccount(t, &in.Layout, natslayout.GlobalAccount)
			global.JetStream.Streams = slices.DeleteFunc(slices.Clone(global.JetStream.Streams), func(s string) bool { return s == "OBJ_"+bus.IntakeBodiesBucket })
		}, RuleStorePlaced, "OBJ_" + bus.IntakeBodiesBucket, false},
		{"intake-store-in-two-accounts", session, func(t *testing.T, in *Input) {
			store := mustAccount(t, &in.Layout, natslayout.StoreAccount)
			store.JetStream.Streams = append(slices.Clone(store.JetStream.Streams), bus.IntakeDeliveriesStream)
		}, RuleStorePlaced, bus.IntakeDeliveriesStream, false},
		{"intake-export-from-clients", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, intakeDeliveries, natslayout.SameName())
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"fc-export-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.>", "")
		}, RuleFlowControlExport, "$JS.FC.>", false},
		{"fc-export-first-form-row-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.KV_envoy_context_records.>", "")
		}, RuleFlowControlExport, "$JS.FC.KV_envoy_context_records.>", false},
		{"fc-export-second-form-row-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.*.*.KV_envoy_context_records.>", "")
		}, RuleFlowControlExport, "$JS.FC.*.*.KV_envoy_context_records.>", false},
		{"fc-export-under-first-form-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.KV_envoy_context_records.zz.>", "")
		}, RuleFlowControlExport, "$JS.FC.KV_envoy_context_records.zz.>", false},
		{"fc-export-under-second-form-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC._.>", "")
		}, RuleFlowControlExport, "$JS.FC._.>", false},
		{"clients-imports-envoy-root", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.envoy.>", "")
		}, RuleClosedCrossing, "notifications.envoy.>", false},
		{"jetstream-imports-unlisted-family", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "notifications.envoy.authority.>", natslayout.SameName())
		}, RuleClosedCrossing, "notifications.envoy.authority.>", false},
		{"legion-root-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.legion.>", "")
		}, RuleLegionLane, "notifications.legion.>", false},
		{"kept-root-crossed", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.envoy.kept.>", "")
		}, RuleClosedCrossing, "notifications.envoy.kept.>", false},
		{"legion-lane-dropped", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "notifications.legion.*.state")
		}, RuleClosedListCrossed, "notifications.legion.*.state", false},
		{"closed-list-family-added", session, func(t *testing.T, in *Input) {
			in.rows.closed = append(in.rows.closed, "notifications.envoy.kept.session.>")
		}, RuleClosedListCrossed, "notifications.envoy.kept.session.>", false},
		{"classification-row-dropped", session, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == "notifications.envoy.kept.role.>" })
		}, RuleClassification, "notifications.envoy.kept.role.>", false},
		{"role-occupant-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, roleStorage, natslayout.ClientsAccount)
			in.Grants[roleStorage] = reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
		}, RuleClassification, "notifications.envoy.kept.session.>", false},
		{"fanout-occupant-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, fanoutOccupant, natslayout.ClientsAccount)
		}, RuleClassification, "notifications.envoy.mailbox.session.>", false},
		{"session-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, sessionOccupant, natslayout.ClientsAccount)
		}, RuleClassification, "session/", false},
		{"non-writer-beside-role-storage", session, func(t *testing.T, in *Input) {
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
			place(&in.Layout, roleNonWriter, natslayout.RoleAccount)
			in.Grants[roleStorage] = reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
		}, RuleClassification, "notifications.envoy.kept.session.>", false},
		{"never-joins-from-other-account", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.GlobalAccount, "notifications.envoy.authority.>", "")
		}, RuleClassification, "notifications.envoy.authority.>", false},
		{"visibility-from-clients-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.catchup.visibility", "")
		}, RuleRouteExclusion, "notifications.envoy.catchup.visibility", false},
		{"legacy-relay-from-clients-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "$KV.envoy_retirements.legacy-relay", "")
		}, RuleRouteExclusion, "$KV.envoy_retirements.legacy-relay", false},
		{"hold-barrier-from-clients-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.hold.barrier", "")
		}, RuleRouteExclusion, "notifications.envoy.hold.barrier", false},
		{"mailbox-barrier-from-clients-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.mailbox.hold.barrier", "")
		}, RuleRouteExclusion, "notifications.envoy.mailbox.hold.barrier", false},
		{"barrier-from-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, bus.NotificationsHoldBarrier, "")
		}, RuleRouteExclusion, bus.NotificationsHoldBarrier, false},
		{"fanout-publishes-mailbox-barrier", session, func(t *testing.T, in *Input) {
			grant := in.Grants[fanoutOccupant]
			grant.Publish = append(slices.Clone(grant.Publish), bus.MailboxHoldBarrier)
			in.Grants[fanoutOccupant] = grant
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.MailboxesAccount, bus.MailboxHoldBarrier, "")
		}, RuleRouteExclusion, bus.MailboxHoldBarrier, false},
		{"role-publishes-mailbox-barrier", session, func(t *testing.T, in *Input) {
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
			grant := reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
			grant.Publish = append(grant.Publish, bus.MailboxHoldBarrier)
			in.Grants[roleStorage] = grant
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, bus.MailboxHoldBarrier, "")
		}, RuleRouteExclusion, bus.MailboxHoldBarrier, false},
		{"map-authority-pass", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.authority.pass"))
		}, RuleProtectedStreamImport, "notifications.envoy.authority.pass", false},
		{"prefix-authority-pass", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "pass", natslayout.WithPrefix("notifications.envoy.authority"))
		}, RuleProtectedStreamImport, "notifications.envoy.authority.pass", false},
		{"map-kept-session", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.kept.session.p1.s1"))
		}, RuleProtectedStreamImport, "notifications.envoy.kept.session.p1.s1", false},
		{"map-dollar-placeholder", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session.>"))
		}, RuleProtectedStreamImport, "notifications.envoy.*.session.>", false},
		{"map-wildcard-function", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.{{wildcard(1)}}.session.>"))
		}, RuleProtectedStreamImport, "notifications.envoy.*.session.>", false},
		{"map-bad-placeholder", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>"))
		}, RuleImportMapping, "notifications.envoy.$2.session.>", false},
		{"map-unused-placeholder", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.x.session.>"))
		}, RuleImportMapping, "notifications.envoy.x.session.>", false},
		{"map-unsupported-function", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.{{partition(3,1)}}.session.>"))
		}, RuleImportMapping, "notifications.envoy.{{partition(3,1)}}.session.>", false},
		{"map-terminal-mismatch", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session"))
		}, RuleImportMapping, "notifications.envoy.$1.session", false},
		{"map-mailbox-fence-after-cut", session, func(t *testing.T, in *Input) {
			in.Captures["ENVOY_MAILBOXES"] = mailboxCapture
			importStream(t, &in.Layout, natslayout.MailboxesAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.mailbox.fence.p1"))
		}, RuleProtectedStreamImport, "notifications.envoy.mailbox.fence.p1", false},
		{"map-context-head", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.StoreAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("$KV.envoy_context_records.head.c1"))
		}, RuleProtectedStreamImport, "$KV.envoy_context_records.head.c1", false},
		{"map-partial-overlap", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.*", natslayout.MapTo("notifications.envoy.kept.$1.p1"))
		}, RuleProtectedStreamImport, "notifications.envoy.kept.*.p1", false},
		{"extra-account-forbidden-import", session, func(t *testing.T, in *Input) {
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: "EXTRA", Why: "fixture"})
			importService(t, &in.Layout, "EXTRA", natslayout.StoreAccount, "$JS.API.>", "")
		}, RuleFanoutCrossing, "$JS.API.>", false},
		{"export-empty-to", session, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, natslayout.GlobalAccount, "$JS.API.STREAM.NAMES").To = nil
		}, RuleExportDestination, "$JS.API.STREAM.NAMES", false},
		{"static-user-in-reader", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ReaderAccount(natslayout.GlobalAccount))
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-clickhouse", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ClickHouseAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-the-sessions-account", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.SessionAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ClientsAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"agentinput-cut-from-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.envoy.agentinput.cut", "")
		}, RuleClassification, "notifications.envoy.agentinput.cut", false},
		{"notifications-named-otherwise", session, func(t *testing.T, in *Input) {
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: "NOTIFICATIONS", Why: "fixture"})
			moveStream(t, &in.Layout, bus.Stream, "NOTIFICATIONS")
		}, RuleStorePlaced, bus.Stream, false},
		{"fanout-without-info", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, "$JS.API.INFO")
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"reader-info-from-another-store", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), "$JS.API.INFO").From = natslayout.StoreAccount
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"info-import-by-wildcard", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.IntakeAccount, "$JS.API.INFO")
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.CatchupStoreAccount, "$JS.>", "")
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"clickhouse-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindClickHouse, User: "clickhouse"}, natslayout.ClientsAccount)
		}, RuleClickHouseAccount, "clickhouse/clickhouse", false},
		{"jsread-in-store", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindJSRead, User: "service"}, natslayout.StoreAccount)
		}, RuleReaderAccount, "jsread/service", false},
		{"reader-pattern-two-stores", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), natslayout.StoreAccount, "$JS.API.STREAM.INFO.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.INFO.*", false},
		{"reader-foreign-store", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), "$JS.API.CONSUMER.INFO.*.*").From = natslayout.StoreAccount
		}, RuleReaderAccount, "$JS.API.CONSUMER.INFO.*.*", false},
		{"reader-stepdown-elsewhere", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), natslayout.MailboxesAccount, natsgrant.StepDown().Publish[0], "")
		}, RuleReaderAccount, natsgrant.StepDown().Publish[0], false},
		{"reader-import-mapped", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.GlobalAccount), "$JS.API.STREAM.INFO.*").Alias = "notifications.envoy.kept.role.x"
		}, RuleReaderAccount, "$JS.API.STREAM.INFO.*", false},
		{"reader-import-outside-patterns", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.GlobalAccount), natslayout.GlobalAccount, "$JS.API.STREAM.MSG.GET.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.MSG.GET.*", false},
		{"reader-purge-import", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), natslayout.MailboxesAccount, "$JS.API.STREAM.PURGE.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.PURGE.*", false},
		{"reader-stream-import", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), natslayout.MailboxesAccount, "notifications.team.deliver", natslayout.SameName())
		}, RuleReaderAccount, "notifications.team.deliver", false},
		{"mailboxes-delete-into-serving", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.MailboxesAccount, mailboxesDelete, "")
		}, RuleDeleteImport, mailboxesDelete, false},
		{"notifications-delete-elsewhere", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.GlobalAccount, notificationsDelete, "")
		}, RuleDeleteImport, notificationsDelete, false},
		{"wake-crossing-as-stream-import", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, "notifications.legion.*.wake")
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.FanoutAccount, "notifications.legion.*.wake", natslayout.SameName())
		}, RuleWakeCrossing, "notifications.legion.*.wake", false},
		{"wake-crossing-onto-shared-wake", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, bus.LegionWakeTopic, "")
		}, RuleWakeCrossing, bus.LegionWakeTopic, false},
		{"wake-crossing-widened", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, "notifications.legion.>", "")
		}, RuleWakeCrossing, "notifications.legion.>", false},
		{"kind-in-store", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindDaemon, User: "service"}, natslayout.StoreAccount)
		}, RuleStoreOccupant, "daemon/service", false},
		{"kind-in-system-account", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindDaemon, User: "service"}, natslayout.SystemAccount)
		}, RuleSystemAccount, "daemon/service", false},
		{"hold-census-user-of-another-kind", session, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: "hold-census"}, natslayout.SystemAccount)
		}, RuleSystemAccount, "catchup-answer/hold-census", false},
		{"roleleases-imports-api", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleLeasesAccount, natslayout.RoleSuccessionAccount, "$JS.API.>", "")
		}, RuleOperatorImport, "$JS.API.>", false},
		{"global-imports-api", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.STREAM.INFO.KV_envoy_refusals", "")
		}, RuleOperatorImport, "$JS.API.STREAM.INFO.KV_envoy_refusals", false},
		{"uncovered-wildcard-capture", session, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.>")
		}, RuleFamilyCoverage, "notifications.envoy.zz.>", false},
		{"unknown-literal-capture", session, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.x")
		}, RuleFamilyCoverage, "notifications.envoy.zz.x", false},
		{"closed-list-family-uncaptured", session, func(t *testing.T, in *Input) {
			in.rows.closed = append(in.rows.closed, "notifications.envoy.deliver.>")
		}, RuleClosedListCaptured, "notifications.envoy.deliver.>", false},
		{"catchup-store-account-undeclared", session, func(t *testing.T, in *Input) {
			dropAccount(t, &in.Layout, natslayout.CatchupStoreAccount)
		}, RulePlacementAccount, "catchup-store/service", false},
		{"role-occupant-account-undeclared", session, func(t *testing.T, in *Input) {
			dropAccount(t, &in.Layout, natslayout.RoleAccount)
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
		}, RulePlacementAccount, "role-storage/service", false},
		{"deadletter-captured-whole", session, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.deadletter.>")
		}, RuleFamilyCoverage, "notifications.envoy.deadletter.>", false},
		{"new-store-in-global", session, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_context_records", natslayout.GlobalAccount)
		}, RuleStorePlaced, "KV_envoy_context_records", false},
		{"unknown-store-in-global", session, func(t *testing.T, in *Input) {
			global := mustAccount(t, &in.Layout, natslayout.GlobalAccount)
			global.JetStream.Streams = append(slices.Clone(global.JetStream.Streams), "KV_envoy_new")
		}, RuleStorePlaced, "KV_envoy_new", false},
		{"roles-in-store", session, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_roles", natslayout.StoreAccount)
		}, RuleStorePlaced, "KV_envoy_roles", false},
		{"consumers-beside-stores-their-maker-does-not-write", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.CREATE.KV_envoy_refusals.>", "")
		}, RuleContainmentAccount, "$KV.envoy_fanout.>", false},
		{"mailboxes-in-global", session, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "ENVOY_MAILBOXES", natslayout.GlobalAccount)
		}, RuleStorePlaced, "ENVOY_MAILBOXES", false},
		{"leases-and-succession-together", session, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_role_succession", natslayout.RoleLeasesAccount)
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.RoleLeasesAccount, "$JS.API.CONSUMER.CREATE.KV_envoy_role_succession.role-markers.>", "")
		}, RuleContainmentAccount, "$KV.envoy_role_leases.>", false},
		{"shared-delivery-prefix", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.MailboxesAccount)), natslayout.SameName())
		}, RuleDeliveryPrefix, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.MailboxesAccount)), false},
		{"imported-deliver-over-capture", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.StoreAccount, natslayout.GlobalAccount, "notifications.envoy.control.fanout.zz", natslayout.SameName())
		}, RuleJetStreamAccountImport, "notifications.envoy.control.fanout.zz", false},
		{"imported-deliver-over-a-capture-of-global", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "notifications.team.deliver", natslayout.SameName())
		}, RuleJetStreamAccountImport, "notifications.team.deliver", false},
		{"five-token-create", session, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, notificationsCreate)
			in.CutWriters[listener] = grant
		}, RuleFiveTokenCreate, notificationsCreate, false},
		{"durable-create", session, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.*")
			in.CutWriters[listener] = grant
		}, RuleFiveTokenCreate, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.*", false},
		{"free-name-without-deny", session, func(t *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
		}, RuleFreeNameDeny, notificationsCreate + ".ctx-epoch-1", false},
		{"free-name-with-deny", session, func(t *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
			deny := []string{notificationsCreate + ".ctx-epoch-1", notificationsCreate + ".ctx-epoch-1.>"}
			for _, judged := range []Grants{in.Grants, in.CutWriters} {
				for o, grant := range judged {
					grant.PublishDeny = append(slices.Clone(grant.PublishDeny), deny...)
					judged[o] = grant
				}
			}
		}, RuleFreeNameDeny, "", true},
		{"fanout-direct-get-elsewhere", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-third-importer", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClickHouseAccount, natslayout.StoreAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"readiness-widened", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, readinessKeyGet)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fanoutStreamGet+".>", "")
		}, RuleFanoutCrossing, fanoutStreamGet + ".>", false},
		{"readiness-widened-stream-level", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.RoleAccount, readinessKeyGet)
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"fanout-wildcard-into-role", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.*.$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.GET.*.$KV.envoy_fanout.>", false},
		{"fanout-wildcard-into-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.*.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.GET.*.>", false},
		{"fanout-wildcard-verb-into-role", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, "$JS.API.DIRECT.*.*.$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.*.*.$KV.envoy_fanout.>", false},
		{"fanout-get-from-another-exporter", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, fanoutStreamGet)
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-get-from-another-exporter", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.RoleAccount, readinessKeyGet)
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.GlobalAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"fanout-whole-api-from-holder", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleFanoutCrossing, "$JS.>", false},
		{"fanout-any-domain-api-from-holder", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.StoreAccount, "$JS.*.API.>", "")
		}, RuleFanoutCrossing, "$JS.*.API.>", false},
		{"fanout-keys-by-wildcard", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.StoreAccount, "$KV.>", "")
		}, RuleFanoutCrossing, "$KV.>", false},
		{"reader-reset-elsewhere", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, readerPresenceReset, "")
		}, RuleReaderReset, readerPresenceReset, false},
		{"reader-create-form", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, readerPresenceCreate, "")
		}, RuleReaderReset, readerPresenceCreate, false},
		{"relay-through-role", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.role.>", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.role.>", false},
		{"relay-of-part-of-an-import", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.role.p1.r1", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.role.p1.r1", false},
		{"relay-by-a-wider-export", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.>", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.>", false},
		{"relay-of-a-jetstream-call", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "$JS.API.INFO", "")
		}, RuleServiceRelay, "$JS.API.INFO", false},
		{"relay-through-an-alias", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, "notifications.envoy.mailbox.role.>", "relayed.role.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "relayed.role.>", "")
		}, RuleServiceRelay, "relayed.role.>", false},
		{"closed-list-family-under-another-name", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "notifications.envoy.kept.role.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.envoy.kept.role.>", "elsewhere.role.>")
		}, RuleClosedListCrossed, "notifications.envoy.kept.role.>", false},
		{"context-source-wider-subject-to-clients", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "envoyctx.>", natslayout.SameName())
		}, RuleContextSourceCrossing, "envoyctx.>", false},
		{"context-source-any-reset-to-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.RESET.KV_envoy_context_records.*", "")
		}, RuleContextSourceCrossing, "$JS.API.CONSUMER.RESET.KV_envoy_context_records.*", false},
		{"context-source-any-info-to-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.INFO.*.*", "")
		}, RuleContextSourceCrossing, "$JS.API.CONSUMER.INFO.*.*", false},
		{"context-source-subject-to-clients", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fixtureStreams[0].Subject, natslayout.SameName())
		}, RuleContextSourceCrossing, fixtureStreams[0].Subject, false},
		{"context-source-first-flow-control-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextFlowFirst.Subject, "")
		}, RuleContextSourceCrossing, contextFlowFirst.Subject, false},
		{"context-source-second-flow-control-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextFlowSecond.Subject, "")
		}, RuleContextSourceCrossing, contextFlowSecond.Subject, false},
		{"context-source-info-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextInfo.Subject, "")
		}, RuleContextSourceCrossing, contextInfo.Subject, false},
		{"context-source-reset-to-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextReset.Subject, "")
		}, RuleContextSourceCrossing, contextReset.Subject, false},
		{"context-source-unnamed-service", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "envoyctx.other", "")
		}, RuleJetStreamAccountImport, "envoyctx.other", false},
		{"store-import-by-wildcard", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleJetStreamAccountImport, "$JS.>", false},
		{"unrelated-api-between-store-and-notifications", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.STREAM.INFO.KV_envoy_context_records", "$JS.envoyctx.API.STREAM.INFO.KV_envoy_context_records")
		}, RuleOperatorImport, "$JS.API.STREAM.INFO.KV_envoy_context_records", false},
		{"double-delivery-declared", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.STREAM.INFO.*", "")
		}, RuleDoubleDelivery, "$JS.API.STREAM.INFO.*", false},
		{"double-delivery-server-import", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.STREAM.INFO.KV_envoy_context_records", "")
		}, RuleDoubleDelivery, "$JS.API.STREAM.INFO.KV_envoy_context_records", false},
		{"disjoint-forms-intersect", session, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].SecondForm = in.Layout.Disjoint[0].FirstForm
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-removed", session, func(t *testing.T, in *Input) {
			in.Grants[natslayout.Occupant{Kind: natsgrant.KindOperator, User: natslayout.OperatorUser(natslayout.GlobalAccount)}] = natsgrant.Permissions{
				Publish: []string{"$JS.FC.>"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"},
			}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-partial", session, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].ClientDeny = []string{"$JS.FC._.*.KV_envoy_context_records.>"}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-overlap-only", session, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].ClientDeny = []string{"$JS.FC.KV_envoy_context_records.c1.>"}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"same-name-jsapi-into-js-account", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = ""
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"same-name-reset-into-js-account", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextReset.Subject).Alias = ""
		}, RuleDoubleDelivery, contextReset.Subject, false},
		{"alias-under-jsapi", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-9"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.ACK.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-fc", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.FC.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-snapshot", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.SNAPSHOT.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-event", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.EVENT.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-not-js-prefix", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "envoyctx.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-names-local-stream", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.envoyctx.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-names-local-consumer", session, func(t *testing.T, in *Input) {
			in.AccountConsumers[natslayout.GlobalAccount] = append(in.AccountConsumers[natslayout.GlobalAccount], "ctx-epoch-1")
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-covered", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.envoyctx.API.>", natslayout.SameName())
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-covered-by-service-import", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.envoyctx.API.CONSUMER.INFO.>", "")
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-protected", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "notifications.envoy.authority.cinfo"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-in-protected-family", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.CTX.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
			in.rows.families = append(in.rows.families, reviewed.Family{Pattern: "$JS.CTX.API.>"})
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-outside-protected-family", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.CTX.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, "", true},
		{"alias-maps-wide", session, func(t *testing.T, in *Input) {
			wide := "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*"
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Subject = wide
			serviceExport(t, &in.Layout, natslayout.StoreAccount, contextInfo.Subject).Subject = wide
		}, RuleJSAPIAlias, "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*", false},
		{"jsapi-alias-wildcard-import", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.MailboxesAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleJSAPIAlias, "$JS.>", false},
		{"jsapi-alias-empty-token", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS..API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"jsapi-alias-space-token", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextInfo.Subject).Alias = "$JS.envoy ctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"disjoint-form-uncovered", session, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].FirstForm = "$JS.FC.other.*.*"
		}, RuleDisjointPair, "$JS.FC.other.*.*", false},
		{"disjoint-form-covered-twice", session, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.GlobalAccount, contextFlowFirst.Subject).Subject = "$JS.FC.>"
			serviceExport(t, &in.Layout, natslayout.StoreAccount, contextFlowFirst.Subject).Subject = "$JS.FC.>"
			in.Layout.Disjoint[0].First = "$JS.FC.>"
		}, RuleDisjointPair, "$JS.FC._.*.KV_envoy_context_records.*.*", false},
		{"disjoint-extra-listing", session, func(t *testing.T, in *Input) {
			pair := in.Layout.Disjoint[0]
			pair.Account = natslayout.ClientsAccount
			in.Layout.Disjoint = append(in.Layout.Disjoint, pair)
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"direct-get-and-next-same-name-alias-rule", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.KV_envoy_context_records.>", "")
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1", "")
		}, RuleJSAPIAlias, "", true},
		{"direct-get-and-next-same-name-delivery-rule", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.KV_envoy_context_records.>", "")
			importService(t, &in.Layout, natslayout.GlobalAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1", "")
		}, RuleDoubleDelivery, "", true},
		{"webhook-ci-creates-kept", session, func(t *testing.T, in *Input) {
			webhook := natslayout.Occupant{Kind: natsgrant.KindWebhookListener, User: "service"}
			grant := in.CutWriters[webhook]
			grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci")
			in.CutWriters[webhook] = grant
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", false},
		{"listener-bucket-update-kept", session, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs")
			in.CutWriters[listener] = grant
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"two-imports-one-under-a-placeholder", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.IntakeAccount, "plain.one.read", "")
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.IntakeAccount, "ordinary.*", "plain.$1.read")
		}, RuleNamePlaceholder, "plain.$1.read", false},
		{"static-users-written-into-another-callout-account", session, func(_ *testing.T, in *Input) {
			in.Layout.CalloutAccount = natslayout.FanoutAccount
			in.Grants[wideStatic] = wideGrant(bus.CatchupSessionSubjects)
		}, RuleStaticUserAccount, "static/fixture-wide", false},
		{"planned-static-user-publishes-a-catchup-session", session, func(_ *testing.T, in *Input) {
			place(&in.Layout, plannedStatic, natslayout.ClientsAccount)
			in.Grants[plannedStatic] = wideGrant()
		}, RuleCatchupSessionPublish, "static/role-marker-collector", false},
		{"planned-static-user-creates-the-context-consumer", session, func(_ *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ctx-epoch-1"}}
		}, RuleFreeNameDeny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ctx-epoch-1", false},
		{"planned-static-user-names-no-consumer", session, func(_ *testing.T, in *Input) {
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{notificationsCreate}}
		}, RuleFiveTokenCreate, notificationsCreate, false},
		{"static-user-denied-the-create-that-names-no-consumer", session, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant("$JS.API.>")
		}, RuleFiveTokenCreate, "", true},
		{"static-user-denied-one-streams-create", session, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant(notificationsCreate)
		}, RuleFiveTokenCreate, ">", false},
		{"static-user-updates-a-bucket", session, func(_ *testing.T, in *Input) {
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs"}}
		}, RuleStreamConfigCut, "", true},
		{"bucket-update-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"bucket-update-imported-under-another-name", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.StoreAccount, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", "elsewhere.update")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"any-stream-create-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.GlobalAccount, "$JS.API.STREAM.CREATE.*", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.CREATE.*", false},
		{"ci-stream-create-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS", false},
		{"ci-stream-update-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS", false},
		{"ci-consumer-create-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.>", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.>", false},
		{"ci-nameless-consumer-create-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS", false},
		{"ci-durable-create-imported", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_CI_EVENTS.*", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_CI_EVENTS.*", false},
		{"creator-denied-a-capture-beside-its-stream", session, func(_ *testing.T, in *Input) {
			place(&in.Layout, fixtureOperator, natslayout.StoreAccount)
			in.Grants[fixtureOperator] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.KV_envoy_refusals.*.>", "$KV.>"}, PublishDeny: []string{"$KV.envoy_fanout.>"}}
		}, RuleContainmentAccount, "$KV.envoy_fanout.>", false},
		{"creator-denied-one-key-beside-its-stream", session, func(_ *testing.T, in *Input) {
			place(&in.Layout, fixtureOperator, natslayout.StoreAccount)
			in.Grants[fixtureOperator] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.KV_envoy_refusals.*.>", "$KV.>"}, PublishDeny: []string{"$KV.envoy_fanout.s1"}}
		}, RuleContainmentAccount, "$KV.envoy_fanout.>", false},
		{"writer-denied-every-create", session, func(_ *testing.T, in *Input) {
			place(&in.Layout, fixtureOperator, natslayout.StoreAccount)
			in.Grants[fixtureOperator] = natsgrant.Permissions{Publish: []string{"$JS.API.>", "$KV.envoy_refusals.>"}, PublishDeny: []string{"$JS.API.CONSUMER.>"}}
		}, RuleContainmentAccount, "", true},
		{"residual-grant", session, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.StoreAccount)
			in.Grants[releasedOperator] = natsgrant.Permissions{Publish: []string{"notifications.envoy.control.zz.>"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
		}, RuleCaptureResidual, "notifications.envoy.control.zz.>", false},
		{"residual-crossing", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.kept.zz.x"))
		}, RuleCaptureResidual, "notifications.envoy.kept.zz.x", false},
		{"residual-aimed-answer", session, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.StoreAccount)
			in.Grants[releasedOperator] = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
		}, RuleCaptureResidual, "notifications.envoy.control.>", false},
		{"booking-checkpoint-exact", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, checkpointKeyGet, "")
		}, RuleBookingImport, checkpointKeyGet, false},
		{"booking-checkpoint-one-key", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, checkpointOneKeyGet, "")
		}, RuleBookingImport, checkpointOneKeyGet, false},
		{"booking-checkpoint-wide", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, fanoutStreamGet+".>", "")
		}, RuleBookingImport, fanoutStreamGet + ".>", false},
		{"booking-stream-level-into-role", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleBookingImport, fanoutStreamGet, false},
		{"booking-delete-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, notificationsDelete, "")
		}, RuleBookingImport, notificationsDelete, false},
		{"booking-delete-into-role", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.GlobalAccount, notificationsDelete, "")
		}, RuleBookingImport, notificationsDelete, false},
		{"booking-delete-wide", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, "$JS.API.STREAM.MSG.DELETE.*", "")
		}, RuleBookingImport, "$JS.API.STREAM.MSG.DELETE.*", false},
		{"booking-delete-remapped", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, notificationsDelete, "fanout.fixture.delete")
		}, RuleBookingImport, notificationsDelete, false},
		{"control-direct-get-in-dispatchs-grant", session, func(t *testing.T, in *Input) {
			grant, ok := in.CutWriters[dispatchOccupant]
			require.True(t, ok, "the planned cuts' grants hold no %v", dispatchOccupant)
			grant.Publish = append(slices.Clone(grant.Publish), controlKeyGets)
			in.CutWriters[dispatchOccupant] = grant
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-in-static-dispatch", session, func(t *testing.T, in *Input) {
			static := natslayout.Occupant{Kind: natslayout.KindStatic, User: "example-dispatch"}
			grant := natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
			grant.Publish = append(grant.Publish, controlKeyGets)
			in.Grants[static] = grant
			in.StaticKinds = map[string]string{static.User: natsgrant.KindDispatch}
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-clients", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-fanout", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-catchup-store", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.CatchupStoreAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-lane-row-dropped", session, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == "notifications.envoy.control.catchup.>" })
		}, RuleFamilyCoverage, "notifications.envoy.control.>", false},
		{"third-writer-under-catchup-lane", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "notifications.envoy.control.catchup.zz", "")
		}, RuleClassification, "notifications.envoy.control.catchup.>", false},
		{"third-writer-under-fanout-lane", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "notifications.envoy.control.fanout.zz", "")
		}, RuleClassification, "notifications.envoy.control.fanout.zz", false},
		{"witness-route-excluded", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.IntakeAccount, "notifications.envoy.catchup.witness", "")
		}, RuleRouteExclusion, "notifications.envoy.catchup.witness", false},
		{"catchup-lane-route-excluded", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.IntakeAccount, "notifications.envoy.control.catchup.zz", "")
		}, RuleRouteExclusion, "notifications.envoy.control.catchup.>", false},
		{"fanout-lane-residual-operator-grant", session, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.StoreAccount)
			in.Grants[releasedOperator] = operatorFanoutLane
		}, RuleCaptureResidual, "notifications.envoy.control.fanout.zz", false},
		{"fanout-lane-residual-crossing", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "notifications.envoy.control.fanout.zz", "")
		}, RuleCaptureResidual, "notifications.envoy.control.fanout.zz", false},
		{"fanout-lane-residual-held-operator-grant", session, func(t *testing.T, in *Input) {
			in.Grants[natslayout.Occupant{Kind: natsgrant.KindOperator, User: natslayout.OperatorUser(natslayout.StoreAccount)}] = operatorFanoutLane
		}, RuleCaptureResidual, "", true},
		{"wake-by-its-exact-name", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, natslayout.SharedWakeCrossing)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, bus.LegionWakeTopic, "")
		}, RuleExactCrossing, bus.LegionWakeTopic, false},
		{"wake-by-a-pattern-a-second-store-takes", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, natslayout.SharedWakeCrossing)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "*.legion.wake", "")
		}, RuleOneStore, "*.legion.wake", false},
		{"pattern-over-names-no-store-takes", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, natslayout.SharedWakeCrossing)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "*.legion.wake", "")
		}, RulePatternCrossing, "*.legion.wake", false},
		{"pattern-over-names-of-a-store-beside-one-whose-names-the-input-lacks", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.CatchupStoreAccount, natslayout.StoreAccount, "*.envoy.control.fanout.*", "")
		}, RulePatternCrossing, "*.envoy.control.fanout.*", false},
		{"pattern-into-a-store-whose-names-the-input-lacks", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.CatchupStoreAccount, natslayout.StoreAccount, "plain.requests.>", "")
		}, RulePatternCrossing, "", true},
		{"pattern-over-a-protected-family", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, natslayout.SharedWakeCrossing)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "notifications.legion.>", "")
		}, RulePatternCrossing, "notifications.legion.>", false},
		{"call-that-reaches-every-store", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "$KV.*.k", "")
		}, RuleOneStore, "$KV.*.k", false},
		{"call-that-reaches-no-store", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.GlobalAccount, "plain.nowhere.>", "")
		}, RuleOneStore, "plain.nowhere.>", false},
		{"service-from-an-account-without-a-store", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.IntakeAccount, "plain.nowhere.>", "")
		}, RuleOneStore, "plain.nowhere.>", false},
		{"service-under-another-name", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.GlobalAccount, "$JS.API.STREAM.INFO.ENVOY_MEASURE", "elsewhere.measure")
		}, RuleServiceAlias, "$JS.API.STREAM.INFO.ENVOY_MEASURE", false},
		{"clients-without-info", session, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "$JS.API.INFO")
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"relay-from-global-left-out", session, func(t *testing.T, in *Input) {
			dropStreamImport(t, &in.Layout, natslayout.SessionAccount, natslayout.GlobalAccount, bus.DeliverSubject("*"))
		}, RuleStreamCrossing, bus.DeliverSubject("*"), false},
		{"relay-both-ways", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.GlobalAccount, natslayout.SessionAccount, bus.DeliverSubject("*"), natslayout.SameName())
		}, RuleStreamCrossing, bus.DeliverSubject("*"), false},
		{"stream-exported-and-not-imported", session, func(t *testing.T, in *Input) {
			global := mustAccount(t, &in.Layout, natslayout.GlobalAccount)
			global.StreamExports = append(global.StreamExports, natslayout.StreamExport{Subject: "plain.deliver.>", To: []string{natslayout.ClientsAccount}})
		}, RuleStreamCrossing, "plain.deliver.>", false},
		{"right-to-a-store-out-of-reach", session, func(t *testing.T, in *Input) {
			grant := in.Grants[intakeReceiver]
			grant.Publish = append(slices.Clone(grant.Publish), "$KV.envoy_fanout.x")
			in.Grants[intakeReceiver] = grant
		}, RuleRightWithoutCrossing, "$KV.envoy_fanout.x", false},
		{"kind-not-yet-changed-over-reaches-both-flow-control-imports", session, func(t *testing.T, in *Input) {
			in.Grants[daemonOccupant] = natsgrant.Permissions{Publish: []string{"$JS.FC.>"}}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"answering-login-writes-a-store", session, func(t *testing.T, in *Input) {
			in.Grants[catchupAnswer] = natsgrant.Permissions{Publish: []string{"$KV.envoy_roles.x"}, Subscribe: []string{bus.CatchupSessionSubjects}}
		}, RuleAnswerWritesStore, "$KV.envoy_roles.>", false},
		{"answering-login-answers-its-sessions", session, func(t *testing.T, in *Input) {
			in.Grants[catchupAnswer] = natsgrant.Permissions{Publish: []string{"_INBOX_envoy.session.*.*.catchup.>"}, Subscribe: []string{bus.CatchupSessionSubjects}}
		}, RuleAnswerWritesStore, "", true},
		{"live-subject-from-a-third-account", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.SessionAccount, natslayout.FanoutAccount, natslayout.LiveSubjects, natslayout.SameName())
		}, RuleLiveCrossing, natslayout.LiveSubjects, false},
		{"live-subject-into-clients", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.MailboxesAccount, "envoy.live.session.ses_a.>", natslayout.SameName())
		}, RuleLiveCrossing, "envoy.live.session.ses_a.>", false},
		{"live-subject-under-another-name", session, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.FanoutAccount, natslayout.MailboxesAccount, "envoy.live.session.*.*", natslayout.MapTo("elsewhere.*.*"))
		}, RuleLiveCrossing, "elsewhere.*.*", false},
		{"live-service-offered-to-another-account", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.SessionAccount, natslayout.LiveSubjects, "")
		}, RuleLiveCrossing, natslayout.LiveSubjects, false},
		{"live-service-of-another-account", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "envoy.live.session.ses_a.*", "")
		}, RuleLiveCrossing, "envoy.live.session.ses_a.*", false},
		{"another-service-of-the-sessions-account", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.SessionAccount, "_INBOX_envoy.session.*.*.>", "")
		}, RuleLiveCrossing, "_INBOX_envoy.session.*.*.>", false},
		{"live-subject-published-in-clients", session, func(t *testing.T, in *Input) {
			in.Grants[daemonOccupant] = natsgrant.Permissions{Publish: []string{"envoy.live.session.ses_a.x"}}
		}, RuleLiveCrossing, "daemon/service", false},
		{"live-subject-heard-in-clients", session, func(t *testing.T, in *Input) {
			in.Grants[daemonOccupant] = natsgrant.Permissions{Subscribe: []string{"envoy.live.>"}}
		}, RuleLiveCrossing, "daemon/service", false},
		{"live-subject-denied-in-clients", session, func(t *testing.T, in *Input) {
			in.Grants[daemonOccupant] = natsgrant.Permissions{Subscribe: []string{"envoy.>"}, SubscribeDeny: []string{"envoy.live.>"}}
		}, RuleLiveCrossing, "", true},
		{"live-subject-heard-by-a-static-user-in-clients", session, func(t *testing.T, in *Input) {
			place(&in.Layout, wideStatic, natslayout.ClientsAccount)
			in.Grants[wideStatic] = natsgrant.Permissions{Subscribe: []string{">"}}
		}, RuleLiveCrossing, "static/fixture-wide", false},
		{"session-may-ask-jetstream", session, func(t *testing.T, in *Input) {
			in.Grants[sessionOccupant] = natsgrant.Permissions{Publish: []string{"$JS.API.INFO"}}
		}, RuleSessionServerCall, "$JS.API.INFO", false},
		{"session-may-ask-the-server", session, func(t *testing.T, in *Input) {
			in.Grants[sessionOccupant] = natsgrant.Permissions{Publish: []string{"$SYS.REQ.USER.INFO"}}
		}, RuleSessionServerCall, "$SYS.REQ.USER.INFO", false},
		{"session-denied-the-server", session, func(t *testing.T, in *Input) {
			in.Grants[sessionOccupant] = natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$JS.>", "$SYS.>"}}
		}, RuleSessionServerCall, "", true},
		{"sessions-account-takes-a-service", session, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.SessionAccount, natslayout.GlobalAccount, "$KV.envoy_roles.>", "")
		}, RuleSessionServerCall, "$KV.envoy_roles.>", false},
	}
	serviceLabels := map[string]string{"envoy.live.session.*.*": "live", "_INBOX_envoy.session.*.*.catchup.>": "catchup-answers", "_INBOX_envoy.session.*.*.roles.>": "roles-answers"}
	for _, subject := range reviewed.SessionServices() {
		label := cmp.Or(serviceLabels[subject], subject)
		rows = append(rows,
			verifierRow{"stream-from-clients-" + label, session, func(t *testing.T, in *Input) {
				dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, subject)
				importStream(t, &in.Layout, natslayout.SessionAccount, natslayout.ClientsAccount, subject, natslayout.SameName())
			}, RuleLiveCrossing, subject, false},
			verifierRow{"service-left-out-" + label, session, func(t *testing.T, in *Input) {
				dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, subject)
			}, RuleLiveCrossing, subject, false},
		)
	}
	for _, get := range []struct{ label, subject string }{
		{"key", "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.visibility"},
		{"stream-level", "$JS.API.DIRECT.GET.ENVOY_CONTROL"},
		{"any-stream", "$JS.API.DIRECT.GET.*.>"},
		{"whole-api", "$JS.API.>"},
	} {
		rows = append(rows,
			verifierRow{"control-direct-get-" + get.label + "-in-dispatchs-grant", session, func(t *testing.T, in *Input) {
				grant, ok := in.CutWriters[dispatchOccupant]
				require.True(t, ok, "the planned cuts' grants hold no %v", dispatchOccupant)
				grant.Publish = append(slices.Clone(grant.Publish), get.subject)
				in.CutWriters[dispatchOccupant] = grant
			}, RuleControlDirectGet, get.subject, false},
			verifierRow{"control-direct-get-" + get.label + "-in-static-dispatch", session, func(t *testing.T, in *Input) {
				static := natslayout.Occupant{Kind: natslayout.KindStatic, User: "example-dispatch"}
				grant := natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
				grant.Publish = append(grant.Publish, get.subject)
				in.Grants[static] = grant
				in.StaticKinds = map[string]string{static.User: natsgrant.KindDispatch}
			}, RuleControlDirectGet, get.subject, false},
		)
		for _, into := range []struct{ label, account string }{
			{"clients", natslayout.ClientsAccount},
			{"fanout", natslayout.FanoutAccount},
			{"catchup-store", natslayout.CatchupStoreAccount},
		} {
			rows = append(rows, verifierRow{"control-direct-get-" + get.label + "-into-" + into.label, session, func(t *testing.T, in *Input) {
				importService(t, &in.Layout, into.account, natslayout.StoreAccount, get.subject, "")
			}, RuleControlDirectGet, get.subject, false})
		}
	}
	return rows
}

var rowReaches = map[string]struct{ creator, stream, capture string }{
	"consumers-beside-stores-their-maker-does-not-write": {natslayout.ClientsAccount, "KV_envoy_refusals", "$KV.envoy_fanout.>"},
	"leases-and-succession-together":                     {natslayout.RoleAccount, "KV_envoy_role_succession", "$KV.envoy_role_leases.>"},
	"shared-delivery-prefix":                             {natslayout.ClientsAccount, "KV_envoy_interests", "_INBOX_envoy.listener.*.mailboxes.>"},
	"imported-deliver-over-capture":                      {natslayout.ClientsAccount, "KV_envoy_interests", "notifications.envoy.control.>"},
	"five-token-create":                                  {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"planned-static-user-creates-the-context-consumer":   {"static/role-marker-collector", "ENVOY_NOTIFICATIONS", ""},
	"planned-static-user-names-no-consumer":              {"static/role-marker-collector", "ENVOY_NOTIFICATIONS", ""},
	"durable-create":                                     {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"free-name-without-deny":                             {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"webhook-ci-creates-kept":                            {"webhook-listener/service", "ENVOY_CI_EVENTS", ""},
	"listener-bucket-update-kept":                        {"listener/service", "KV_envoy_consumer_repairs", ""},
}

func sessionCallRows() []verifierRow {
	service := func(account, from, subject, alias string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, account, from, subject, alias) }
	}
	stream := func(account, from, subject string, local natslayout.Local) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importStream(t, &in.Layout, account, from, subject, local) }
	}
	static := func(grant natsgrant.Permissions) func(*testing.T, *Input) {
		return func(_ *testing.T, in *Input) {
			place(&in.Layout, wideStatic, natslayout.ClientsAccount)
			in.Grants[wideStatic] = grant
		}
	}
	clients, fanout, sessions, other := natslayout.ClientsAccount, natslayout.FanoutAccount, natslayout.SessionAccount, natslayout.IntakeAccount
	same := natslayout.SameName()
	var rows []verifierRow
	for _, call := range []struct{ label, all, one, wide string }{
		{"catchup", "envoy.catchup.v1.*.session.>", "envoy.catchup.v1.ses_a.session.>", "envoy.catchup.v1.*.>"},
		{"roles", "envoy.roles.v1.*.session.>", "envoy.roles.v1.ses_a.session.>", "envoy.roles.v1.*.>"},
	} {
		for _, row := range []verifierRow{
			{"as-a-service", session, service(clients, sessions, call.all, ""), RuleCatchupSessionImport, call.all, false},
			{"service-under-an-alias", session, service(fanout, sessions, call.all, "elsewhere.*.session.>"), RuleCatchupSessionImport, call.all, false},
			{"service-onto-the-local-name", session, service(fanout, other, "elsewhere.*.session.>", call.all), RuleCatchupSessionImport, "elsewhere.*.session.>", false},
			{"elsewhere", session, stream(fanout, sessions, call.all, same), RuleCatchupSessionImport, call.all, false},
			{"from-another-exporter", session, stream(clients, natslayout.CatchupStoreAccount, call.all, same), RuleCatchupSessionImport, call.all, false},
			{"stream-onto-the-local-name", session, stream(fanout, other, "elsewhere.*.session.>", natslayout.MapTo(call.all)), RuleCatchupSessionImport, call.all, false},
			{"into-clients-under-another-name", session, stream(clients, sessions, call.all, natslayout.MapTo("elsewhere.*.session.>")), RuleCatchupSessionImport, "elsewhere.*.session.>", false},
			{"into-clients-under-a-prefix", session, stream(clients, sessions, call.all, natslayout.WithPrefix("elsewhere")), RuleCatchupSessionImport, "elsewhere." + call.all, false},
			{"wider", session, stream(clients, sessions, call.wide, same), RuleCatchupSessionImport, call.wide, false},
			{"of-one-session", session, stream(clients, sessions, call.one, same), RuleCatchupSessionImport, call.one, false},
			{"left-out", session, func(t *testing.T, in *Input) {
				dropStreamImport(t, &in.Layout, clients, sessions, call.all)
			}, RuleStreamCrossing, call.all, false},
			{"static-user", session, static(wideGrant()), RuleCatchupSessionPublish, "static/fixture-wide", false},
			{"static-user-in-the-global-account", session, func(_ *testing.T, in *Input) {
				in.Grants[wideStatic] = natsgrant.Permissions{Publish: []string{call.one}}
			}, RuleCatchupSessionPublish, "static/fixture-wide", false},
			{"static-user-denied", session, static(wideGrant(bus.CatchupSessionSubjects, "envoy.roles.v1.*.session.>")), RuleCatchupSessionPublish, "", true},
			{"static-user-of-one-session", session, static(natsgrant.Permissions{Publish: []string{call.one}}), RuleCatchupSessionPublish, "static/fixture-wide", false},
			{"static-user-denied-one-session", session, static(wideGrant(call.one)), RuleCatchupSessionPublish, "static/fixture-wide", false},
		} {
			row.name = call.label + "-session-" + row.name
			rows = append(rows, row)
		}
	}
	for _, row := range []verifierRow{
		{"import-under-a-numbered-placeholder", session, service(fanout, other, "ordinary.*", "envoy.catchup.v1.ses_a.$1.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.$1.read", false},
		{"import-under-a-function-placeholder", session, service(fanout, other, "ordinary.*", "envoy.catchup.v1.ses_a.{{wildcard(1)}}.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.{{wildcard(1)}}.read", false},
		{"import-under-an-unsupported-function", session, service(fanout, other, "ordinary.*", "envoy.catchup.v1.ses_a.{{partition(3,1)}}.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.{{partition(3,1)}}.read", false},
		{"import-of-a-placeholder", session, service(fanout, other, "envoy.catchup.v1.*.$1.>", "elsewhere.*.*.>"), RuleNamePlaceholder, "envoy.catchup.v1.*.$1.>", false},
		{"stream-under-a-placeholder-prefix", session, stream(fanout, other, "ordinary.*", natslayout.WithPrefix("envoy.catchup.v1.ses_a.$1")), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.$1", false},
		{"stream-onto-a-name-filled-at-delivery", session, stream(fanout, other, "ordinary.*", natslayout.MapTo("envoy.catchup.v1.ses_a.$01.read")), RuleImportMapping, "envoy.catchup.v1.ses_a.$01.read", false},
	} {
		row.name = "catchup-session-" + row.name
		rows = append(rows, row)
	}
	return rows
}

func TestTheVerifierRefuses(t *testing.T) {
	require.Empty(t, Check(fixtureInput(t, session)), "the session declaration with the fixture rows draws a refusal before any mutation")
	rows := append(verifierRows(), sessionCallRows()...)
	for name := range rowReaches {
		require.True(t, slices.ContainsFunc(rows, func(row verifierRow) bool { return row.name == name }), "no row %s", name)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			in := fixtureInput(t, row.step)
			row.mutate(t, &in)
			refusals := Check(in)
			requireDistinctLines(t, refusals)
			if row.pass {
				requireNoRefusal(t, refusals, row.rule)
				return
			}
			requireRefusal(t, refusals, row.rule, row.subject)
			if want, ok := rowReaches[row.name]; ok {
				require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool {
					return r.Rule == row.rule && r.Subject == row.subject && r.Creator == want.creator && r.Stream == want.stream && r.Capture == want.capture
				}), "no %s refusal of %s names the creator %s, the stream %s and the capture %q among %v", row.rule, row.subject, want.creator, want.stream, want.capture, refusals)
			}
		})
	}
}

func requireDistinctLines(t *testing.T, refusals []Refusal) {
	t.Helper()
	printed := map[string]int{}
	for _, r := range refusals {
		printed[r.Error()]++
	}
	for line, n := range printed {
		require.Equal(t, 1, n, "%d refusals print the same line: %s", n, line)
	}
}

// The context-source-crossing rule refuses a context-source row exported outside $G: on
// the session declaration with the fixture rows, each row (the source's subject, the epoch
// consumer's info and reset, and both flow-control forms) exported from the account that holds the
// context records to any declared account but $G draws a context-source-crossing refusal
// naming that row.
func TestTheVerifierRefusesEachContextSourceCrossingOutsideNotifications(t *testing.T) {
	var into []string
	for _, a := range fixtureInput(t, session).Layout.Accounts {
		if a.Name != natslayout.GlobalAccount && a.Name != natslayout.StoreAccount {
			into = append(into, a.Name)
		}
	}
	require.Subset(t, into, []string{natslayout.ClientsAccount, natslayout.FanoutAccount, natslayout.RoleAccount, natslayout.MailboxesAccount, natslayout.SessionAccount})
	crossings := []struct {
		label, subject string
		stream         bool
	}{
		{"subject", "envoyctx.deliver.>", true},
		{"info", "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1", false},
		{"reset", "$JS.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1", false},
		{"first-flow-control", "$JS.FC.KV_envoy_context_records.>", false},
		{"second-flow-control", "$JS.FC.*.*.KV_envoy_context_records.>", false},
	}
	for _, account := range into {
		for _, c := range crossings {
			t.Run(account+"/"+c.label, func(t *testing.T) {
				in := fixtureInput(t, session)
				if c.stream {
					importStream(t, &in.Layout, account, natslayout.StoreAccount, c.subject, natslayout.SameName())
				} else {
					importService(t, &in.Layout, account, natslayout.StoreAccount, c.subject, "")
				}
				requireRefusal(t, Check(in), RuleContextSourceCrossing, c.subject)
			})
		}
	}
}

// On the session declaration with a fixture catch-up input, whose rows are catch-up's storage
// identity's stored publishes of catch-up's two records into the notification stream with the
// pair as the captures the input adds there, and its input with the pair added to that stream's
// captures as the input adds them, the verifier refuses no family-coverage or classification:
// catch-up's crossing of the witness from CATCHUP_STORE passes the family table as the visibility
// record's does. Both cross by their exact names, since each login of that account writes them, and
// a login beside it that does not is refused.
func TestCatchupsRecordCapturesPassTheFamilyTable(t *testing.T) {
	pair := []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness"}
	catchup := natslayout.Inputs{CatchupStreamSubjects: map[string][]string{bus.Stream: pair}}
	for _, subject := range pair {
		catchup.CatchupStorageCalls = append(catchup.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: subject, Target: bus.Stream, Response: topology.ResponseSingleton})
	}
	l := declared(t, session, catchup)
	for _, subject := range pair {
		require.Contains(t, mustAccount(t, &l, natslayout.CatchupStoreAccount).ServiceImports, natslayout.ServiceImport{Subject: subject, From: natslayout.GlobalAccount}, "CATCHUP_STORE's imports")
	}
	in := InputFor(l, kindGrants(t, l))
	in.Captures[bus.Stream] = append(in.Captures[bus.Stream], pair...)
	refusals := Check(in)
	requireNoRefusal(t, refusals, RuleFamilyCoverage)
	requireNoRefusal(t, refusals, RuleClassification)
	requireNoRefusal(t, refusals, RuleExactCrossing)

	place(&in.Layout, roleNonWriter, natslayout.CatchupStoreAccount)
	for _, subject := range pair {
		requireRefusal(t, Check(in), RuleExactCrossing, subject)
	}
}

func TestARefusalNamesItsRuleFirst(t *testing.T) {
	r := Refusal{Rule: RuleWakeCrossing, Account: natslayout.FanoutAccount, Subject: bus.LegionWakeTopic, Detail: "fixture"}
	require.True(t, strings.HasPrefix(r.Error(), string(RuleWakeCrossing)+":"), r.Error())
	require.Contains(t, r.Error(), bus.LegionWakeTopic)
}

func TestEffectiveImportSubjectMatchesTheServersTransform(t *testing.T) {
	for _, c := range []struct {
		subject string
		local   natslayout.Local
		want    string
		refused bool
	}{
		{"a.b", natslayout.SameName(), "a.b", false},
		{"pass", natslayout.WithPrefix("notifications.envoy.authority"), "notifications.envoy.authority.pass", false},
		{"pass", natslayout.WithPrefix("notifications.envoy.authority."), "notifications.envoy.authority.pass", false},
		{"pass", natslayout.WithPrefix("notifications.*"), "", true},
		{"ordinary.x", natslayout.MapTo("notifications.envoy.authority.pass"), "notifications.envoy.authority.pass", false},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session.>"), "notifications.envoy.*.session.>", false},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.{{wildcard(1)}}.session.>"), "notifications.envoy.*.session.>", false},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.{{ Wildcard( 1 ) }}.session.>"), "notifications.envoy.*.session.>", false},
		{"ordinary.*.*", natslayout.MapTo("dest.$2.$1"), "dest.*.*", false},
		{"ordinary.*.*", natslayout.MapTo("dest.*.*"), "dest.*.*", false},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.kept.$1.p1"), "notifications.envoy.kept.*.p1", false},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>"), "", true},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.x.session.>"), "", true},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.{{partition(3,1)}}.session.>"), "", true},
		{"ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session"), "", true},
		{"ordinary.x", natslayout.MapTo("notifications.envoy.$1"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$0"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$01"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$+1"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$1.x{{wildcard(1)}}"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$1.$1x"), "", true},
		{"ordinary.*", natslayout.MapTo("notifications.envoy.$1.{{wildcard(0)}}"), "", true},
		{"*.*.*.*.*.*.*.*.*.*", natslayout.MapTo("a.$1.$2.$3.$4.$5.$6.$7.$8.$9.$10"), "", true},
	} {
		got, err := EffectiveImportSubject(natslayout.StreamImport{Subject: c.subject, From: natslayout.ClientsAccount, Local: c.local})
		if c.refused {
			require.Error(t, err, "%s onto %+v", c.subject, c.local)
			continue
		}
		require.NoError(t, err, "%s onto %+v", c.subject, c.local)
		require.Equal(t, c.want, got, "%s onto %+v", c.subject, c.local)
	}
}

func TestPlaceholderFindsEachTokenTheServerDoesNotReadAsWritten(t *testing.T) {
	for _, token := range []string{"$1", "$12", "$1x", "$0", "$01", "$+1", "$-1", "{{wildcard(1)}}", "{{ Wildcard( 1 ) }}", "x{{wildcard(1)}}", "{{partition(3,1)}}", "{{account-hash()}}"} {
		require.Equal(t, token, Placeholder(token))
		require.Equal(t, token, Placeholder("a."+token+".>"))
	}
	for _, name := range []string{"", "$", "$JS.API.>", "$KV.envoy_roles.>", "$O.b.C.>", "$x1", "a$1", "$+", "a.{x}.*.>"} {
		require.Empty(t, Placeholder(name), "the first placeholder of %q", name)
	}
	for _, token := range []string{"$1", "$0", "$01", "$+1", "$-1", "$x1", "a$1", "$+", "$"} {
		_, err := server.NewSubjectTransformStrict("ordinary.*", "a."+token)
		require.Equal(t, err == nil, Placeholder(token) != "", "%s: whether nats-server fills it in: %v", token, err)
	}
}

type nameField struct {
	path string
	set  func(name string)
}

func nameFields(t *testing.T, path string, v reflect.Value) []nameField {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		require.True(t, v.CanSet(), "%s is not settable", path)
		return []nameField{{path, v.SetString}}
	case reflect.Bool, reflect.Int, reflect.Int64:
		return nil
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return nameFields(t, path, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		return nameFields(t, path+"[0]", v.Index(0))
	case reflect.Struct:
		if local, ok := v.Addr().Interface().(*natslayout.Local); ok {
			return []nameField{{path + ".Prefix", func(name string) { *local = natslayout.WithPrefix(name) }}}
		}
		var fields []nameField
		for k := range v.NumField() {
			fields = append(fields, nameFields(t, path+"."+v.Type().Field(k).Name, v.Field(k))...)
		}
		return fields
	default:
		require.Fail(t, "a field of a kind this walk does not know", "%s is a %s", path, v.Kind())
		return nil
	}
}

// Each string field that natslayout.Layout can hold, whatever its place in the layout's types,
// refuses the layout when its name holds a placeholder, naming the field, and draws no other rule's
// refusal of a name read as written. A stream import's prefix is one of them. Its mapping's
// destination is not: a placeholder there is legitimate, and EffectiveImportSubject judges it. The
// walk has to reach at least each name that the render writes into a hub's file.
func TestAPlaceholderInAnyNameOfALayoutIsRefused(t *testing.T) {
	var l natslayout.Layout
	fields := nameFields(t, "", reflect.ValueOf(&l).Elem())
	var paths []string
	for _, f := range fields {
		paths = append(paths, f.path)
	}
	require.Subset(t, paths, []string{
		".CalloutAccount", ".Accounts[0].Name", ".Accounts[0].JetStream.Streams[0]",
		".Accounts[0].ServiceImports[0].Subject", ".Accounts[0].ServiceImports[0].From", ".Accounts[0].ServiceImports[0].Alias",
		".Accounts[0].StreamImports[0].Subject", ".Accounts[0].StreamImports[0].From", ".Accounts[0].StreamImports[0].Local.Prefix",
		".Accounts[0].ServiceExports[0].Subject", ".Accounts[0].ServiceExports[0].To[0]",
		".Accounts[0].StreamExports[0].Subject", ".Accounts[0].StreamExports[0].To[0]",
	}, "a name that the render writes into a hub's file is missing from the walk, so a placeholder in it is tried nowhere below")
	for _, f := range fields {
		f.set("plain")
	}
	require.Empty(t, NamePlaceholders(l))
	for _, f := range fields {
		for _, token := range []string{"$1", "$1x", "$0", "$01", "$-1", "x{{wildcard(1)}}", "{{account-hash()}}"} {
			name := "a." + token + ".b"
			f.set(name)
			refusals := Check(Input{Layout: l})
			require.Len(t, refusals, 1, "%s holding %s", f.path, name)
			require.Equal(t, RuleNamePlaceholder, refusals[0].Rule, "%s holding %s", f.path, name)
			require.Equal(t, name, refusals[0].Subject, "%s holding %s", f.path, name)
			require.True(t, strings.HasPrefix(refusals[0].Detail, strings.TrimPrefix(f.path, ".")+" holds "), "%s holding %s: %s", f.path, name, refusals[0].Detail)
		}
		f.set("plain")
	}
}
