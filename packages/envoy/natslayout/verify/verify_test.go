package verify

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
		{Stream: "KV_envoy_fanout", Durable: "fanout-rows-0"},
		{Stream: "ENVOY_NOTIFICATIONS", Durable: "fanout-log-0"},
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
			grant = natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
		case natsgrant.KindDispatchListener:
			grant = natsgrant.FamilyDeny(natsgrant.DispatchListener(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatchListener)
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
		case natsgrant.KindConnectionCut:
			grant = natsgrant.ConnectionCut()
		case natsgrant.KindProbe:
			grant = natsgrant.HoldProbe()
		case natsgrant.KindConsumerAge:
			grant = natsgrant.ConsumerAge()
		case natsgrant.KindConsumerDrill:
			grant = natsgrant.ConsumerDrill()
		case natsgrant.KindCaptureRead:
			grant = natsgrant.CaptureRead()
		case natsgrant.KindRoleService:
			grant = natsgrant.RoleService()
		case natsgrant.KindRoleStorage:
			grant = natsgrant.RoleStorage()
		case natsgrant.KindSessionMove:
			grant = natsgrant.SessionMove()
		case natsgrant.KindClickHouse:
			grant = natsgrant.ClickHouse()
		case natsgrant.KindFanout:
			grant = natsgrant.Fanout()
		case natsgrant.KindFanoutAnswer:
			grant = natsgrant.FanoutAnswer()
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
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			in := productionInput(t, step)
			if step == natslayout.StepContainment {
				require.NotEmpty(t, in.CutWriters, "the containment step is judged against the writer sets each planned cut leaves")
				require.Equal(t, CutWriters(step), in.CutWriters)
			}
			require.Empty(t, Check(in))
			t.Run("edge-machines", func(t *testing.T) {
				edged, err := natslayout.TopologyInputs([]string{testMachine, "host.example"})
				require.NoError(t, err)
				l := declared(t, step, edged)
				require.Empty(t, Check(InputFor(l, kindGrants(t, l))))
			})
		})
	}
}

// Judged against today's listener and webhook listener grants in place of their cut writer sets,
// the containment step draws only stream-config-cut refusals, each naming the creator and the
// stream it creates consumers on or configures.
func TestTheContainmentStepRefusesTodaysListenerGrant(t *testing.T) {
	in := productionInput(t, natslayout.StepContainment)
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

	in := productionInput(t, natslayout.StepFirstHold)
	in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.x")
	requireRefusal(t, Check(in), RuleFamilyCoverage, "notifications.envoy.zz.x")
}

func TestTheClosedListHoldsOnlyCapturedFamilies(t *testing.T) {
	for _, step := range []natslayout.Step{firstHold, containment} {
		in := productionInput(t, step)
		for _, family := range append(reviewed.ClosedCrossings(), reviewed.LegionLanes()...) {
			var captures []string
			account := natslayout.JetStreamAccount
			if row, ok := Covered(family); ok {
				account = row.CaptureAccount[string(step)]
			}
			for _, placed := range in.Layout.Accounts {
				if placed.Name == account && placed.JetStream != nil {
					for _, stream := range placed.JetStream.Streams {
						captures = append(captures, in.Captures[stream]...)
					}
				}
			}
			require.True(t, slices.ContainsFunc(captures, func(c string) bool { return subjectUnder(family, c) }), "no capture in %s covers %s at %s", account, family, step)
		}
		require.Empty(t, Check(in))
		in.rows.closed = append(in.rows.closed, "notifications.envoy.deliver.>")
		requireRefusal(t, Check(in), RuleClosedListCaptured, "notifications.envoy.deliver.>")
	}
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
	wideStatic     = natslayout.Occupant{Kind: natslayout.KindStatic, User: "fixture-wide"}
	plannedStatic  = natslayout.Occupant{Kind: natslayout.KindStatic, User: "role-marker-collector"}
	legacyOccupant = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "fixture-legacy"}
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
	fanoutOccupant      = natslayout.Occupant{Kind: natsgrant.KindFanout, User: "fanout"}
	roleStorage         = natslayout.Occupant{Kind: reviewed.IdentityRoleStorage, User: "role-storage"}
	roleNonWriter       = natslayout.Occupant{Kind: reviewed.IdentityRoleNonWriter, User: "service"}
	releasedOperator    = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "service"}
	notificationsCreate = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS"
	readinessKeyGet     = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
	fanoutStreamGet     = "$JS.API.DIRECT.GET.KV_envoy_fanout"
	wakeKeyGet          = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key"
	checkpointKeyGet    = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.*"
	checkpointOneKeyGet = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0"
	signKeys            = "$KV.envoy_fanout.sign.*"
	signKeyGet          = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.sign.*"
	notificationsDelete = "$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS"
	roleMailboxesPurge  = "$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES"
	mailboxesDelete     = "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES"
	firstHold           = natslayout.StepFirstHold
	containment         = natslayout.StepContainment
	contextInfo         = fixtureServices[0]
	contextReset        = fixtureServices[1]
	contextFlowFirst    = fixtureServices[2]
	contextFlowSecond   = fixtureServices[3]
	mailboxCapture      = []string{"notifications.envoy.mailbox.>"}
	readerRowsReset     = "$JS.API.CONSUMER.RESET.KV_envoy_fanout.fanout-rows-0"
	readerRowsCreate    = "$JS.API.CONSUMER.CREATE.KV_envoy_fanout.fanout-rows-0"
	readerLogReset      = "$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.fanout-log-0"
	dispatchOccupant    = natslayout.Occupant{Kind: natsgrant.KindDispatch, User: natscred.ServiceUser}
	controlKeyGets      = "$JS.API.DIRECT.GET.ENVOY_CONTROL.>"
	operatorFanoutLane  = natsgrant.Permissions{Publish: []string{"notifications.envoy.control.fanout.zz"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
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
	intakeReceiver := natslayout.Occupant{Kind: natsgrant.KindIntakeReceiver, User: natscred.ServiceUser}
	rows := []verifierRow{
		{"private-project-keys-off-the-closed-list", firstHold, func(_ *testing.T, in *Input) {
			in.rows.closed = slices.DeleteFunc(in.rows.closed, func(subject string) bool { return subject == "$KV.envoy_private_projects.>" })
		}, RuleClosedCrossing, "$KV.envoy_private_projects.>", false},
		{"private-project-keys-off-list-in-another-store-account", firstHold, func(t *testing.T, in *Input) {
			const stream = "KV_envoy_private_projects"
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: natslayout.CIStateAccount, Why: "fixture"})
			moveStream(t, &in.Layout, stream, natslayout.CIStateAccount)
			for i := range in.rows.families {
				if in.rows.families[i].Pattern == "$KV.envoy_private_projects.>" {
					in.rows.families[i].CaptureAccount[string(firstHold)] = natslayout.CIStateAccount
				}
			}
			in.rows.closed = slices.DeleteFunc(in.rows.closed, func(subject string) bool { return subject == "$KV.envoy_private_projects.>" })
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "$KV.envoy_private_projects.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.CIStateAccount, "$KV.envoy_private_projects.>", "")
		}, RuleClosedCrossing, "$KV.envoy_private_projects.>", false},
		{"private-project-store-not-captured-first-hold", firstHold, func(_ *testing.T, in *Input) {
			delete(in.Captures, "KV_envoy_private_projects")
		}, RuleClosedListCaptured, "$KV.envoy_private_projects.>", false},
		{"private-project-store-not-captured-containment", containment, func(_ *testing.T, in *Input) {
			delete(in.Captures, "KV_envoy_private_projects")
		}, RuleClosedListCaptured, "$KV.envoy_private_projects.>", false},
		{"session-records-crossed-outside-the-closed-list", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "$KV.envoy_session_records.>", "")
		}, RuleClosedCrossing, "$KV.envoy_session_records.>", false},
		{"intake-crossing-into-clients-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, intakeDeliveries, "")
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"intake-crossing-into-clients-containment", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, intakeBodies, "")
		}, RuleClassification, "$O." + bus.IntakeBodiesBucket + ".>", false},
		{"intake-crossing-into-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, intakeDeliveries, "")
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"intake-receiver-in-clients", containment, func(t *testing.T, in *Input) {
			i := slices.IndexFunc(in.Layout.Placements, func(p natslayout.Placement) bool { return p.Occupant == intakeReceiver })
			require.GreaterOrEqual(t, i, 0, "the step places no intake receiver")
			in.Layout.Placements[i].Account = natslayout.ClientsAccount
		}, RuleClassification, natsgrant.KindIntakeReceiver + "/" + natscred.ServiceUser, false},
		{"intake-fence-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.IntakeAccount, natslayout.JetStreamAccount, bus.IntakeDeliverySubjects+".>", "")
		}, RuleClassification, bus.IntakeDeliveryFenceSubject, false},
		{"intake-fence-row-dropped", containment, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == bus.IntakeDeliveryFenceSubject })
		}, RuleFamilyCoverage, bus.IntakeDeliveryFenceSubject, false},
		{"intake-store-left-out", containment, func(t *testing.T, in *Input) {
			store := mustAccount(t, &in.Layout, natslayout.StoreAccount)
			store.JetStream.Streams = slices.DeleteFunc(slices.Clone(store.JetStream.Streams), func(s string) bool { return s == bus.IntakeDeliveriesStream })
		}, RuleStorePlaced, bus.IntakeDeliveriesStream, false},
		{"intake-store-left-out-first-hold", firstHold, func(t *testing.T, in *Input) {
			jetstream := mustAccount(t, &in.Layout, natslayout.JetStreamAccount)
			jetstream.JetStream.Streams = slices.DeleteFunc(slices.Clone(jetstream.JetStream.Streams), func(s string) bool { return s == "OBJ_"+bus.IntakeBodiesBucket })
		}, RuleStorePlaced, "OBJ_" + bus.IntakeBodiesBucket, false},
		{"intake-store-in-two-accounts", containment, func(t *testing.T, in *Input) {
			jetstream := mustAccount(t, &in.Layout, natslayout.JetStreamAccount)
			jetstream.JetStream.Streams = append(slices.Clone(jetstream.JetStream.Streams), bus.IntakeDeliveriesStream)
		}, RuleStorePlaced, bus.IntakeDeliveriesStream, false},
		{"intake-export-from-clients", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.StoreAccount, natslayout.ClientsAccount, intakeDeliveries, natslayout.SameName())
		}, RuleClassification, bus.IntakeDeliverySubjects + ".>", false},
		{"fc-export-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.>", "")
		}, RuleFlowControlExport, "$JS.FC.>", false},
		{"fc-export-first-form-row-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.KV_envoy_context_records.>", "")
		}, RuleFlowControlExport, "$JS.FC.KV_envoy_context_records.>", false},
		{"fc-export-second-form-row-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.*.*.KV_envoy_context_records.>", "")
		}, RuleFlowControlExport, "$JS.FC.*.*.KV_envoy_context_records.>", false},
		{"fc-export-under-first-form-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC.KV_envoy_context_records.zz.>", "")
		}, RuleFlowControlExport, "$JS.FC.KV_envoy_context_records.zz.>", false},
		{"fc-export-under-second-form-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.FC._.>", "")
		}, RuleFlowControlExport, "$JS.FC._.>", false},
		{"refused-message-end-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.refused_message_end.>", "")
		}, RuleClosedCrossing, "notifications.envoy.refused_message_end.>", false},
		{"relay-frames-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.deliver.>", "")
		}, RuleClosedCrossing, "notifications.envoy.deliver.>", false},
		{"relay-receipts-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.relayreply.>", "")
		}, RuleClosedCrossing, "notifications.envoy.relayreply.>", false},
		{"role-exceptions-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.exceptions.notifications.role.>", "")
		}, RuleClosedCrossing, "notifications.envoy.exceptions.notifications.role.>", false},
		{"clients-imports-envoy-root", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.>", "")
		}, RuleClosedCrossing, "notifications.envoy.>", false},
		{"jetstream-imports-unlisted-family", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "notifications.envoy.authority.>", natslayout.SameName())
		}, RuleClosedCrossing, "notifications.envoy.authority.>", false},
		{"legion-root-imported", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.legion.>", "")
		}, RuleLegionLane, "notifications.legion.>", false},
		{"kept-root-crossed", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.kept.>", "")
		}, RuleClosedCrossing, "notifications.envoy.kept.>", false},
		{"legion-lane-dropped", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "notifications.legion.*.state")
		}, RuleClosedListCrossed, "notifications.legion.*.state", false},
		{"closed-list-family-added", firstHold, func(t *testing.T, in *Input) {
			in.rows.closed = append(in.rows.closed, "notifications.envoy.kept.session.>")
		}, RuleClosedListCrossed, "notifications.envoy.kept.session.>", false},
		{"classification-row-dropped", firstHold, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == "notifications.envoy.kept.role.>" })
		}, RuleClassification, "notifications.envoy.kept.role.>", false},
		{"role-occupant-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, roleStorage, natslayout.ClientsAccount)
		}, RuleClassification, "notifications.envoy.kept.daemon.>", false},
		{"fanout-occupant-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, fanoutOccupant, natslayout.ClientsAccount)
		}, RuleClassification, "notifications.envoy.mailbox.session.>", false},
		{"catchup-census-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindCatchupCensus, User: "service"}, natslayout.ClientsAccount)
		}, RuleClassification, "catchup-census/service", false},
		{"non-writer-beside-role-storage", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, roleNonWriter, natslayout.RoleAccount)
		}, RuleClassification, "notifications.envoy.kept.daemon.>", false},
		{"never-joins-from-other-account", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, "notifications.envoy.authority.>", "")
		}, RuleClassification, "notifications.envoy.authority.>", false},
		{"visibility-from-clients-into-fanout", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.catchup.visibility", "")
		}, RuleRouteExclusion, "notifications.envoy.catchup.visibility", false},
		{"legacy-relay-from-clients-into-fanout", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "$KV.envoy_retirements.legacy-relay", "")
		}, RuleRouteExclusion, "$KV.envoy_retirements.legacy-relay", false},
		{"hold-barrier-from-clients-into-fanout", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.hold.barrier", "")
		}, RuleRouteExclusion, "notifications.envoy.hold.barrier", false},
		{"mailbox-barrier-from-clients-into-fanout", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.FanoutAccount, "notifications.envoy.mailbox.hold.barrier", "")
		}, RuleRouteExclusion, "notifications.envoy.mailbox.hold.barrier", false},
		{"barrier-from-clients", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, bus.NotificationsHoldBarrier, "")
		}, RuleRouteExclusion, bus.NotificationsHoldBarrier, false},
		{"fanout-publishes-mailbox-barrier", firstHold, func(t *testing.T, in *Input) {
			grant := in.Grants[fanoutOccupant]
			grant.Publish = append(slices.Clone(grant.Publish), bus.MailboxHoldBarrier)
			in.Grants[fanoutOccupant] = grant
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, bus.MailboxHoldBarrier, "")
		}, RuleRouteExclusion, bus.MailboxHoldBarrier, false},
		{"role-publishes-mailbox-barrier", containment, func(t *testing.T, in *Input) {
			grant := in.Grants[roleStorage]
			grant.Publish = append(slices.Clone(grant.Publish), bus.MailboxHoldBarrier)
			in.Grants[roleStorage] = grant
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, bus.MailboxHoldBarrier, "")
		}, RuleRouteExclusion, bus.MailboxHoldBarrier, false},
		{"role-mail-crossed-with-its-barrier", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.RoleAccount, "notifications.envoy.mailbox.role.*.*.*")
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, "notifications.envoy.mailbox.role.>", "")
		}, RuleClassification, bus.RoleMailboxHoldBarrier, false},
		{"map-authority-pass", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.authority.pass"))
		}, RuleProtectedStreamImport, "notifications.envoy.authority.pass", false},
		{"prefix-authority-pass", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "pass", natslayout.WithPrefix("notifications.envoy.authority"))
		}, RuleProtectedStreamImport, "notifications.envoy.authority.pass", false},
		{"map-kept-session", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.kept.session.p1.s1"))
		}, RuleProtectedStreamImport, "notifications.envoy.kept.session.p1.s1", false},
		{"map-dollar-placeholder", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session.>"))
		}, RuleProtectedStreamImport, "notifications.envoy.*.session.>", false},
		{"map-wildcard-function", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.{{wildcard(1)}}.session.>"))
		}, RuleProtectedStreamImport, "notifications.envoy.*.session.>", false},
		{"map-bad-placeholder", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>"))
		}, RuleImportMapping, "notifications.envoy.$2.session.>", false},
		{"map-unused-placeholder", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.x.session.>"))
		}, RuleImportMapping, "notifications.envoy.x.session.>", false},
		{"map-unsupported-function", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.{{partition(3,1)}}.session.>"))
		}, RuleImportMapping, "notifications.envoy.{{partition(3,1)}}.session.>", false},
		{"map-terminal-mismatch", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session"))
		}, RuleImportMapping, "notifications.envoy.$1.session", false},
		{"map-mailbox-fence-after-cut", containment, func(t *testing.T, in *Input) {
			in.Captures["ENVOY_MAILBOXES"] = mailboxCapture
			importStream(t, &in.Layout, natslayout.MailboxesAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.mailbox.fence.p1"))
		}, RuleProtectedStreamImport, "notifications.envoy.mailbox.fence.p1", false},
		{"map-context-head", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.StoreAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("$KV.envoy_context_records.head.c1"))
		}, RuleProtectedStreamImport, "$KV.envoy_context_records.head.c1", false},
		{"map-partial-overlap", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.*", natslayout.MapTo("notifications.envoy.kept.$1.p1"))
		}, RuleProtectedStreamImport, "notifications.envoy.kept.*.p1", false},
		{"extra-account-forbidden-import", firstHold, func(t *testing.T, in *Input) {
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: "EXTRA", Why: "fixture"})
			importService(t, &in.Layout, "EXTRA", natslayout.JetStreamAccount, "$JS.API.>", "")
		}, RuleFanoutCrossing, "$JS.API.>", false},
		{"user-in-global", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "alice"}, natslayout.SourceGlobal)
		}, RuleUserInGlobal, "static/alice", false},
		{"export-empty-to", containment, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, natslayout.JetStreamAccount, "$JS.API.STREAM.NAMES").To = nil
		}, RuleExportDestination, "$JS.API.STREAM.NAMES", false},
		{"static-user-in-reader", containment, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ReaderAccount(natslayout.JetStreamAccount))
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-clickhouse", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ClickHouseAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-serving", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.ServingAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"static-user-in-jetstream", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natslayout.KindStatic, User: "diag"}, natslayout.JetStreamAccount)
		}, RuleStaticUserAccount, "static/diag", false},
		{"agentinput-cut-from-clients", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.agentinput.cut", "")
		}, RuleClassification, "notifications.envoy.agentinput.cut", false},
		{"notifications-named-otherwise", containment, func(t *testing.T, in *Input) {
			in.Layout.Accounts = append(in.Layout.Accounts, natslayout.Account{Name: "NOTIFICATIONS", Why: "fixture"})
			moveStream(t, &in.Layout, bus.Stream, "NOTIFICATIONS")
		}, RuleNotificationsAccount, bus.Stream, false},
		{"fanout-without-info", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, "$JS.API.INFO")
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"reader-info-from-legacy", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.MailboxesAccount), "$JS.API.INFO").From = natslayout.LegacyAccount
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"info-import-by-wildcard", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ServingAccount, "$JS.API.INFO")
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.CatchupStoreAccount, "$JS.>", "")
		}, RuleJSAPIInfo, "$JS.API.INFO", false},
		{"clickhouse-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindClickHouse, User: "clickhouse"}, natslayout.ClientsAccount)
		}, RuleClickHouseAccount, "clickhouse/clickhouse", false},
		{"jsread-in-jetstream", containment, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindJSRead, User: "service"}, natslayout.JetStreamAccount)
		}, RuleReaderAccount, "jsread/service", false},
		{"reader-pattern-two-stores", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.LegacyAccount), natslayout.StoreAccount, "$JS.API.STREAM.INFO.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.INFO.*", false},
		{"reader-foreign-store", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.LegacyAccount), "$JS.API.CONSUMER.INFO.*.*").From = natslayout.StoreAccount
		}, RuleReaderAccount, "$JS.API.CONSUMER.INFO.*.*", false},
		{"reader-stepdown-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.LegacyAccount), natslayout.LegacyAccount, natsgrant.StepDown().Publish[0], "")
		}, RuleReaderAccount, natsgrant.StepDown().Publish[0], false},
		{"reader-import-mapped", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.ReaderAccount(natslayout.JetStreamAccount), "$JS.API.STREAM.INFO.*").Alias = "notifications.envoy.kept.role.x"
		}, RuleReaderAccount, "$JS.API.STREAM.INFO.*", false},
		{"reader-import-outside-patterns", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.JetStreamAccount), natslayout.JetStreamAccount, "$JS.API.STREAM.MSG.GET.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.MSG.GET.*", false},
		{"reader-purge-import", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ReaderAccount(natslayout.LegacyAccount), natslayout.LegacyAccount, "$JS.API.STREAM.PURGE.*", "")
		}, RuleReaderAccount, "$JS.API.STREAM.PURGE.*", false},
		{"reader-stream-import", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ReaderAccount(natslayout.LegacyAccount), natslayout.LegacyAccount, "notifications.team.deliver", natslayout.SameName())
		}, RuleReaderAccount, "notifications.team.deliver", false},
		{"mailboxes-delete-into-serving", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, mailboxesDelete, "")
		}, RuleDeleteImport, mailboxesDelete, false},
		{"mailboxes-delete-into-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.MailboxesAccount, mailboxesDelete, "")
		}, RuleDeleteImport, mailboxesDelete, false},
		{"notifications-delete-elsewhere", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, notificationsDelete, "")
		}, RuleDeleteImport, notificationsDelete, false},
		{"mailboxes-delete-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, mailboxesDelete, "")
		}, RuleDeleteImport, mailboxesDelete, false},
		{"role-mailboxes-purge-into-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.MailboxesAccount, roleMailboxesPurge, "")
		}, RuleDeleteImport, roleMailboxesPurge, false},
		{"role-mailboxes-purge-by-wildcard", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, "$JS.API.STREAM.PURGE.*", "")
		}, RuleDeleteImport, "$JS.API.STREAM.PURGE.*", false},
		{"wake-crossing-as-stream-import", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, "notifications.legion.*.wake")
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.FanoutAccount, "notifications.legion.*.wake", natslayout.SameName())
		}, RuleWakeCrossing, "notifications.legion.*.wake", false},
		{"wake-crossing-onto-shared-wake", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, bus.LegionWakeTopic, "")
		}, RuleWakeCrossing, bus.LegionWakeTopic, false},
		{"wake-crossing-widened", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, "notifications.legion.>", "")
		}, RuleWakeCrossing, "notifications.legion.>", false},
		{"kind-in-jetstream", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindDaemon, User: "service"}, natslayout.JetStreamAccount)
		}, RuleStoreOccupant, "daemon/service", false},
		{"kind-in-system-account", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindDaemon, User: "service"}, natslayout.SystemAccount)
		}, RuleSystemAccount, "daemon/service", false},
		{"census-kind-in-system-account", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindCatchupCensus, User: "hold-census"}, natslayout.SystemAccount)
		}, RuleSystemAccount, "catchup-census/hold-census", false},
		{"another-kind-as-connection-cut-in-system-account", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindDaemon, User: "connection-cut"}, natslayout.SystemAccount)
		}, RuleSystemAccount, "daemon/connection-cut", false},
		{"roleclaims-imports-api", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleClaimsAccount, natslayout.LegacyAccount, "$JS.API.>", "")
		}, RuleOperatorImport, "$JS.API.>", false},
		{"uncovered-wildcard-capture", firstHold, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.>")
		}, RuleFamilyCoverage, "notifications.envoy.zz.>", false},
		{"unknown-literal-capture", firstHold, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.zz.x")
		}, RuleFamilyCoverage, "notifications.envoy.zz.x", false},
		{"closed-list-family-uncaptured", firstHold, func(t *testing.T, in *Input) {
			in.rows.closed = append(in.rows.closed, "notifications.envoy.deliver.>")
		}, RuleClosedListCaptured, "notifications.envoy.deliver.>", false},
		{"catchup-store-account-undeclared", firstHold, func(t *testing.T, in *Input) {
			dropAccount(t, &in.Layout, natslayout.CatchupStoreAccount)
		}, RulePlacementAccount, "catchup-store/catchup-store", false},
		{"role-occupant-account-undeclared", firstHold, func(t *testing.T, in *Input) {
			dropAccount(t, &in.Layout, natslayout.RoleAccount)
		}, RulePlacementAccount, "role-storage/role-storage", false},
		{"deadletter-captured-whole", firstHold, func(t *testing.T, in *Input) {
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], "notifications.envoy.deadletter.>")
		}, RuleFamilyCoverage, "notifications.envoy.deadletter.>", false},
		{"context-records-in-legacy", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_context_records", natslayout.LegacyAccount)
		}, RuleContainmentAccount, "$KV.envoy_context_records.>", false},
		{"roles-in-legacy", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_roles", natslayout.LegacyAccount)
		}, RuleContainmentAccount, "$KV.envoy_roles.>", false},
		{"ci-state-in-legacy", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_ci_state", natslayout.LegacyAccount)
		}, RuleContainmentAccount, "$KV.envoy_ci_state.>", false},
		{"redelivery-in-legacy", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_webhook_redelivery", natslayout.LegacyAccount)
		}, RuleContainmentAccount, "$KV.envoy_webhook_redelivery.>", false},
		{"mailboxes-in-notifications", containment, func(t *testing.T, in *Input) {
			in.Captures["ENVOY_MAILBOXES"] = mailboxCapture
			moveStream(t, &in.Layout, "ENVOY_MAILBOXES", natslayout.JetStreamAccount)
		}, RuleContainmentAccount, "notifications.envoy.mailbox.>", false},
		{"presence-beside-leases", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_presence", natslayout.RoleLeasesAccount)
		}, RuleContainmentAccount, "$KV.envoy_presence.>", false},
		{"shared-delivery-prefix", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.CIStateAccount, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.LegacyAccount)), natslayout.SameName())
		}, RuleDeliveryPrefix, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.LegacyAccount)), false},
		{"imported-deliver-over-capture", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.LegacyAccount, "notifications.team.deliver", natslayout.SameName())
		}, RuleJetStreamAccountImport, "notifications.team.deliver", false},
		{"five-token-create", containment, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, notificationsCreate)
			in.CutWriters[listener] = grant
		}, RuleFiveTokenCreate, notificationsCreate, false},
		{"durable-create", containment, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.*")
			in.CutWriters[listener] = grant
		}, RuleFiveTokenCreate, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.*", false},
		{"free-name-without-deny", containment, func(t *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
		}, RuleFreeNameDeny, notificationsCreate + ".ctx-epoch-1", false},
		{"free-name-with-deny", containment, func(t *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
			deny := []string{notificationsCreate + ".ctx-epoch-1", notificationsCreate + ".ctx-epoch-1.>"}
			for _, judged := range []Grants{in.Grants, in.CutWriters} {
				for o, grant := range judged {
					grant.PublishDeny = append(slices.Clone(grant.PublishDeny), deny...)
					judged[o] = grant
				}
			}
		}, RuleFreeNameDeny, "", true},
		{"live-export-from-catchup-store", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, "envoy.catchup.v1.*.other.>", natslayout.SameName())
		}, RuleCatchupLiveExport, "envoy.catchup.v1.*.other.>", false},
		{"session-export-without-threshold", firstHold, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, natslayout.ServingAccount, bus.CatchupSessionSubjects).Response.Threshold = 0
		}, RuleCatchupLiveExport, bus.CatchupSessionSubjects, false},
		{"session-export-other-threshold", firstHold, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, natslayout.ServingAccount, bus.CatchupSessionSubjects).Response.Threshold = time.Minute
		}, RuleCatchupLiveExport, bus.CatchupSessionSubjects, false},
		{"catchup_live_pattern_export", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, "envoy.live.session.>", natslayout.SameName())
		}, RuleCatchupLiveExport, "envoy.live.session.>", false},
		{"catchup_live_from_serving", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "envoy.live.session.>", natslayout.SameName())
		}, RuleCatchupLiveExport, "envoy.live.session.>", false},
		{"catchup_live_mapped_from_serving", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "ordinary.x", natslayout.MapTo("envoy.live.session.ses_a.ctx"))
		}, RuleCatchupLiveExport, "envoy.live.session.ses_a.ctx", false},
		{"catchup_live_prefixed_from_serving", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "ses_a.ctx", natslayout.WithPrefix("envoy.live.session"))
		}, RuleCatchupLiveExport, "envoy.live.session.ses_a.ctx", false},
		{"fanout-leader-get-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "")
		}, RuleFanoutCrossing, "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", false},
		{"fanout-key-prefix-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$KV.envoy_fanout.>", false},
		{"fanout-key-prefix-into-clients-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$KV.envoy_fanout.>", false},
		{"fanout-key-get-prefix-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fanoutStreamGet+".$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, fanoutStreamGet + ".$KV.envoy_fanout.>", false},
		{"sign-keys-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, signKeys, "")
		}, RuleFanoutCrossing, signKeys, false},
		{"sign-key-get-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, signKeyGet, "")
		}, RuleFanoutCrossing, signKeyGet, false},
		{"sign-keys-from-another-exporter", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, signKeys)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, signKeys, "")
		}, RuleFanoutCrossing, signKeys, false},
		{"sign-keys-under-another-name", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, signKeys)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, signKeys, "envoy.sign.*")
		}, RuleFanoutCrossing, signKeys, false},
		{"fanout-direct-get-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-third-importer", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClickHouseAccount, natslayout.StoreAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"readiness-widened", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fanoutStreamGet+".>", "")
		}, RuleFanoutCrossing, fanoutStreamGet + ".>", false},
		{"readiness-widened-stream-level", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-clients-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"fanout-wildcard-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.*.$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.GET.*.$KV.envoy_fanout.>", false},
		{"fanout-wildcard-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.*.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.GET.*.>", false},
		{"fanout-wildcard-verb-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, "$JS.API.DIRECT.*.*.$KV.envoy_fanout.>", "")
		}, RuleFanoutCrossing, "$JS.API.DIRECT.*.*.$KV.envoy_fanout.>", false},
		{"fanout-call-from-another-exporter", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, readerRowsReset)
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, readerRowsReset, "")
		}, RuleFanoutCrossing, readerRowsReset, false},
		{"fanout-direct-get", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"readiness-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"wake-key-into-role", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, wakeKeyGet, "")
		}, RuleFanoutCrossing, wakeKeyGet, false},
		{"fanout-msg-get-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "")
		}, RuleFanoutCrossing, "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", false},
		{"fanout-whole-api-from-holder", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleFanoutCrossing, "$JS.>", false},
		{"fanout-any-domain-api-from-holder", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, "$JS.*.API.>", "")
		}, RuleFanoutCrossing, "$JS.*.API.>", false},
		{"fanout-keys-by-wildcard", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, "$KV.>", "")
		}, RuleFanoutCrossing, "$KV.>", false},
		{"reader-reset-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, readerRowsReset, "")
		}, RuleReaderReset, readerRowsReset, false},
		{"log-reader-reset-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, readerLogReset, "")
		}, RuleReaderReset, readerLogReset, false},
		{"reader-create-form", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, readerRowsCreate, "")
		}, RuleReaderReset, readerRowsCreate, false},
		{"relay-at-the-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.role.>", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.role.>", false},
		{"relay-at-containment", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.role.>", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.role.>", false},
		{"relay-of-part-of-an-import", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.role.p1.r1.c1", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.role.p1.r1.c1", false},
		{"relay-by-a-wider-export", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "notifications.envoy.mailbox.>", "")
		}, RuleServiceRelay, "notifications.envoy.mailbox.>", false},
		{"relay-of-a-jetstream-call", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "$JS.API.INFO", "")
		}, RuleServiceRelay, "$JS.API.INFO", false},
		{"relay-through-an-alias-at-the-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, "notifications.envoy.mailbox.role.>", "relayed.role.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "relayed.role.>", "")
		}, RuleServiceRelay, "relayed.role.>", false},
		{"relay-through-an-alias-at-containment", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, "notifications.envoy.mailbox.role.>", "relayed.role.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, "relayed.role.>", "")
		}, RuleServiceRelay, "relayed.role.>", false},
		{"closed-list-family-under-another-name", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, "notifications.envoy.kept.role.>")
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.kept.role.>", "elsewhere.role.>")
		}, RuleClosedListCrossed, "notifications.envoy.kept.role.>", false},
		{"context-source-wider-subject-to-clients", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "envoyctx.>", natslayout.SameName())
		}, RuleContextSourceCrossing, "envoyctx.>", false},
		{"context-source-any-reset-to-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.RESET.KV_envoy_context_records.*", "")
		}, RuleContextSourceCrossing, "$JS.API.CONSUMER.RESET.KV_envoy_context_records.*", false},
		{"context-source-any-info-to-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.INFO.*.*", "")
		}, RuleContextSourceCrossing, "$JS.API.CONSUMER.INFO.*.*", false},
		{"context-source-subject-to-clients", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fixtureStreams[0].Subject, natslayout.SameName())
		}, RuleContextSourceCrossing, fixtureStreams[0].Subject, false},
		{"context-source-first-flow-control-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextFlowFirst.Subject, "")
		}, RuleContextSourceCrossing, contextFlowFirst.Subject, false},
		{"context-source-second-flow-control-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextFlowSecond.Subject, "")
		}, RuleContextSourceCrossing, contextFlowSecond.Subject, false},
		{"context-source-info-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextInfo.Subject, "")
		}, RuleContextSourceCrossing, contextInfo.Subject, false},
		{"context-source-reset-to-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, contextReset.Subject, "")
		}, RuleContextSourceCrossing, contextReset.Subject, false},
		{"context-source-unnamed-service", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "envoyctx.other", "")
		}, RuleJetStreamAccountImport, "envoyctx.other", false},
		{"store-import-by-wildcard", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleJetStreamAccountImport, "$JS.>", false},
		{"unrelated-api-between-store-and-notifications", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.STREAM.INFO.KV_envoy_context_records", "$JS.envoyctx.API.STREAM.INFO.KV_envoy_context_records")
		}, RuleOperatorImport, "$JS.API.STREAM.INFO.KV_envoy_context_records", false},
		{"double-delivery-declared", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "$JS.API.STREAM.INFO.*", "")
		}, RuleDoubleDelivery, "$JS.API.STREAM.INFO.*", false},
		{"double-delivery-server-import", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.STREAM.INFO.KV_envoy_context_records", "")
		}, RuleDoubleDelivery, "$JS.API.STREAM.INFO.KV_envoy_context_records", false},
		{"disjoint-forms-intersect", containment, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].SecondForm = in.Layout.Disjoint[0].FirstForm
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-removed", containment, func(t *testing.T, in *Input) {
			in.Grants[natslayout.Occupant{Kind: natsgrant.KindOperator, User: natslayout.OperatorUser(natslayout.JetStreamAccount)}] = natsgrant.Permissions{
				Publish: []string{"$JS.FC.>"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"},
			}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-partial", containment, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].ClientDeny = []string{"$JS.FC._.*.KV_envoy_context_records.>"}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"disjoint-deny-overlap-only", containment, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].ClientDeny = []string{"$JS.FC.KV_envoy_context_records.c1.>"}
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"same-name-jsapi-into-js-account", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = ""
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"same-name-reset-into-js-account", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextReset.Subject).Alias = ""
		}, RuleDoubleDelivery, contextReset.Subject, false},
		{"alias-under-jsapi", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-9"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.ACK.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-fc", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.FC.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-snapshot", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.SNAPSHOT.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-reserved-token-event", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.EVENT.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-not-js-prefix", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "envoyctx.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-names-local-stream", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.envoyctx.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-names-local-consumer", containment, func(t *testing.T, in *Input) {
			in.AccountConsumers[natslayout.JetStreamAccount] = append(in.AccountConsumers[natslayout.JetStreamAccount], "ctx-epoch-1")
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-covered", containment, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.envoyctx.API.>", natslayout.SameName())
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-covered-by-service-import", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.envoyctx.API.CONSUMER.INFO.>", "")
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-protected", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "notifications.envoy.authority.cinfo"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-in-protected-family", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.CTX.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
			in.rows.families = append(in.rows.families, reviewed.Family{Pattern: "$JS.CTX.API.>"})
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"alias-outside-protected-family", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.CTX.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, "", true},
		{"alias-maps-wide", containment, func(t *testing.T, in *Input) {
			wide := "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*"
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Subject = wide
			serviceExport(t, &in.Layout, natslayout.StoreAccount, contextInfo.Subject).Subject = wide
		}, RuleJSAPIAlias, "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*", false},
		{"jsapi-alias-wildcard-import", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.LegacyAccount, natslayout.StoreAccount, "$JS.>", "")
		}, RuleJSAPIAlias, "$JS.>", false},
		{"jsapi-alias-empty-token", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS..API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"jsapi-alias-space-token", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextInfo.Subject).Alias = "$JS.envoy ctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, RuleJSAPIAlias, contextInfo.Subject, false},
		{"disjoint-form-uncovered", containment, func(t *testing.T, in *Input) {
			in.Layout.Disjoint[0].FirstForm = "$JS.FC.other.*.*"
		}, RuleDisjointPair, "$JS.FC.other.*.*", false},
		{"disjoint-form-covered-twice", containment, func(t *testing.T, in *Input) {
			serviceImport(t, &in.Layout, natslayout.JetStreamAccount, contextFlowFirst.Subject).Subject = "$JS.FC.>"
			serviceExport(t, &in.Layout, natslayout.StoreAccount, contextFlowFirst.Subject).Subject = "$JS.FC.>"
			in.Layout.Disjoint[0].First = "$JS.FC.>"
		}, RuleDisjointPair, "$JS.FC._.*.KV_envoy_context_records.*.*", false},
		{"disjoint-extra-listing", containment, func(t *testing.T, in *Input) {
			pair := in.Layout.Disjoint[0]
			pair.Account = natslayout.ClientsAccount
			in.Layout.Disjoint = append(in.Layout.Disjoint, pair)
		}, RuleDisjointPair, contextFlowSecond.Local, false},
		{"direct-get-and-next-same-name-alias-rule", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.KV_envoy_context_records.>", "")
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1", "")
		}, RuleJSAPIAlias, "", true},
		{"direct-get-and-next-same-name-delivery-rule", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.DIRECT.GET.KV_envoy_context_records.>", "")
			importService(t, &in.Layout, natslayout.JetStreamAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1", "")
		}, RuleDoubleDelivery, "", true},
		{"webhook-ci-creates-kept", containment, func(t *testing.T, in *Input) {
			webhook := natslayout.Occupant{Kind: natsgrant.KindWebhookListener, User: "service"}
			grant := in.CutWriters[webhook]
			grant.Publish = append(grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci")
			in.CutWriters[webhook] = grant
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", false},
		{"listener-bucket-update-kept", containment, func(t *testing.T, in *Input) {
			listener := natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}
			grant := in.CutWriters[listener]
			grant.Publish = append(grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs")
			in.CutWriters[listener] = grant
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"two-imports-one-under-a-placeholder", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.ServingAccount, "plain.one.read", "")
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.ServingAccount, "ordinary.*", "plain.$1.read")
		}, RuleNamePlaceholder, "plain.$1.read", false},
		{"static-users-written-into-another-callout-account", firstHold, func(_ *testing.T, in *Input) {
			in.Layout.CalloutAccount = natslayout.FanoutAccount
			in.Grants[wideStatic] = wideGrant(bus.CatchupSessionSubjects)
		}, RuleStaticUserAccount, "static/fixture-wide", false},
		{"static-users-written-into-another-callout-account-at-containment", containment, func(_ *testing.T, in *Input) {
			in.Layout.CalloutAccount = natslayout.FanoutAccount
			in.Grants[wideStatic] = wideGrant(bus.CatchupSessionSubjects)
		}, RuleStaticUserAccount, "static/fixture-wide", false},
		{"planned-static-user-publishes-a-catchup-session", containment, func(_ *testing.T, in *Input) {
			in.Grants[plannedStatic] = wideGrant()
		}, RuleCatchupSessionPublish, "static/role-marker-collector", false},
		{"planned-static-user-creates-the-context-consumer", containment, func(_ *testing.T, in *Input) {
			in.ConsumerNames = []string{"ctx-epoch-1"}
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ctx-epoch-1"}}
		}, RuleFreeNameDeny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ctx-epoch-1", false},
		{"planned-static-user-names-no-consumer", containment, func(_ *testing.T, in *Input) {
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{notificationsCreate}}
		}, RuleFiveTokenCreate, notificationsCreate, false},
		{"static-user-denied-the-create-that-names-no-consumer", containment, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant("$JS.API.>")
		}, RuleFiveTokenCreate, "", true},
		{"static-user-denied-one-streams-create", containment, func(_ *testing.T, in *Input) {
			in.Grants[wideStatic] = wideGrant(notificationsCreate)
		}, RuleFiveTokenCreate, ">", false},
		{"static-user-updates-a-bucket", containment, func(_ *testing.T, in *Input) {
			in.Grants[plannedStatic] = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs"}}
		}, RuleStreamConfigCut, "", true},
		{"bucket-update-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"bucket-update-imported-under-another-name", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", "elsewhere.update")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.KV_envoy_consumer_repairs", false},
		{"any-stream-create-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, "$JS.API.STREAM.CREATE.*", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.CREATE.*", false},
		{"ci-stream-create-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS", false},
		{"ci-stream-update-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS", false},
		{"ci-consumer-create-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.>", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.>", false},
		{"ci-nameless-consumer-create-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS", false},
		{"ci-durable-create-imported", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_CI_EVENTS.*", "")
		}, RuleStreamConfigCut, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_CI_EVENTS.*", false},
		{"creator-denied-a-capture-beside-its-stream", containment, func(_ *testing.T, in *Input) {
			place(&in.Layout, legacyOccupant, natslayout.LegacyAccount)
			in.Grants[legacyOccupant] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.KV_envoy_interests.*.>", "$KV.>"}, PublishDeny: []string{"$KV.envoy_sessions.>"}}
		}, RuleContainmentAccount, "$KV.envoy_sessions.>", false},
		{"creator-denied-one-key-beside-its-stream", containment, func(_ *testing.T, in *Input) {
			place(&in.Layout, legacyOccupant, natslayout.LegacyAccount)
			in.Grants[legacyOccupant] = natsgrant.Permissions{Publish: []string{"$JS.API.CONSUMER.CREATE.KV_envoy_interests.*.>", "$KV.>"}, PublishDeny: []string{"$KV.envoy_sessions.s1"}}
		}, RuleContainmentAccount, "$KV.envoy_sessions.>", false},
		{"writer-denied-every-create", containment, func(_ *testing.T, in *Input) {
			place(&in.Layout, legacyOccupant, natslayout.LegacyAccount)
			in.Grants[legacyOccupant] = natsgrant.Permissions{Publish: []string{"$JS.API.>", "$KV.envoy_interests.>"}, PublishDeny: []string{"$JS.API.CONSUMER.>"}}
		}, RuleContainmentAccount, "", true},
		{"wide-session-export-other-threshold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "envoy.catchup.v1.>", "")
			serviceExport(t, &in.Layout, natslayout.ServingAccount, "envoy.catchup.v1.>").Response.Threshold = time.Second
		}, RuleCatchupLiveExport, "envoy.catchup.v1.>", false},
		{"session-export-longer-threshold", firstHold, func(t *testing.T, in *Input) {
			serviceExport(t, &in.Layout, natslayout.ServingAccount, bus.CatchupSessionSubjects).Response.Threshold = 2 * natslayout.CatchupSessionResponseThreshold
		}, RuleCatchupLiveExport, bus.CatchupSessionSubjects, false},
		{"stream-mapped-onto-a-live-subject", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, "ordinary.x", natslayout.MapTo("envoy.catchup.v1.ses_a.live.x"))
		}, RuleCatchupLiveExport, "envoy.catchup.v1.ses_a.live.x", false},
		{"residual-grant", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.JetStreamAccount)
			in.Grants[releasedOperator] = natsgrant.Permissions{Publish: []string{"notifications.envoy.kept.zz.>"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
		}, RuleCaptureResidual, "notifications.envoy.kept.zz.>", false},
		{"residual-crossing", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.ClientsAccount, "ordinary.x", natslayout.MapTo("notifications.envoy.kept.zz.x"))
		}, RuleCaptureResidual, "notifications.envoy.kept.zz.x", false},
		{"residual-aimed-answer", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.JetStreamAccount)
			in.Grants[releasedOperator] = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}}
		}, RuleCaptureResidual, "notifications.envoy.kept.>", false},
		{"booking-checkpoint-exact", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, checkpointKeyGet, "")
		}, RuleBookingImport, checkpointKeyGet, false},
		{"booking-checkpoint-one-key", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, checkpointOneKeyGet, "")
		}, RuleBookingImport, checkpointOneKeyGet, false},
		{"booking-checkpoint-wide", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, fanoutStreamGet+".>", "")
		}, RuleBookingImport, fanoutStreamGet + ".>", false},
		{"booking-stream-level-into-role", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleBookingImport, fanoutStreamGet, false},
		{"booking-delete-into-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, notificationsDelete, "")
		}, RuleBookingImport, notificationsDelete, false},
		{"booking-delete-into-role", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, notificationsDelete, "")
		}, RuleBookingImport, notificationsDelete, false},
		{"booking-delete-wide", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, "$JS.API.STREAM.MSG.DELETE.*", "")
		}, RuleBookingImport, "$JS.API.STREAM.MSG.DELETE.*", false},
		{"booking-delete-remapped", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, notificationsDelete, "fanout.fixture.delete")
		}, RuleBookingImport, notificationsDelete, false},
		{"control-direct-get-in-dispatchs-grant", firstHold, func(t *testing.T, in *Input) {
			grant, ok := in.Grants[dispatchOccupant]
			require.True(t, ok, "the step's grants hold no %v", dispatchOccupant)
			grant.Publish = append(slices.Clone(grant.Publish), controlKeyGets)
			in.Grants[dispatchOccupant] = grant
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-in-static-dispatch", firstHold, func(t *testing.T, in *Input) {
			static := natslayout.Occupant{Kind: natslayout.KindStatic, User: "example-dispatch"}
			grant := natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
			grant.Publish = append(grant.Publish, controlKeyGets)
			in.Grants[static] = grant
			in.StaticKinds = map[string]string{static.User: natsgrant.KindDispatch}
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-clients", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-fanout", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-direct-get-into-catchup-store", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.CatchupStoreAccount, natslayout.StoreAccount, controlKeyGets, "")
		}, RuleControlDirectGet, controlKeyGets, false},
		{"control-lane-row-dropped", containment, func(t *testing.T, in *Input) {
			in.rows.families = slices.DeleteFunc(in.rows.families, func(f reviewed.Family) bool { return f.Pattern == "notifications.envoy.control.catchup.>" })
		}, RuleFamilyCoverage, "notifications.envoy.control.>", false},
		{"third-writer-under-catchup-lane", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.StoreAccount, "notifications.envoy.control.catchup.zz", "")
		}, RuleClassification, "notifications.envoy.control.catchup.>", false},
		{"third-writer-under-fanout-lane", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.control.fanout.zz", "")
		}, RuleClassification, "notifications.envoy.control.fanout.zz", false},
		{"witness-route-excluded", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "notifications.envoy.catchup.witness", "")
		}, RuleRouteExclusion, "notifications.envoy.catchup.witness", false},
		{"catchup-lane-route-excluded", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.ServingAccount, "notifications.envoy.control.catchup.zz", "")
		}, RuleRouteExclusion, "notifications.envoy.control.catchup.>", false},
		{"fanout-lane-residual-operator-grant", containment, func(t *testing.T, in *Input) {
			place(&in.Layout, releasedOperator, natslayout.StoreAccount)
			in.Grants[releasedOperator] = operatorFanoutLane
		}, RuleCaptureResidual, "notifications.envoy.control.fanout.zz", false},
		{"fanout-lane-residual-crossing-first-hold", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.JetStreamAccount, "notifications.envoy.control.fanout.zz", "")
		}, RuleCaptureResidual, "notifications.envoy.control.fanout.zz", false},
		{"fanout-lane-residual-crossing", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, "notifications.envoy.control.fanout.zz", "")
		}, RuleCaptureResidual, "notifications.envoy.control.fanout.zz", false},
		{"fanout-lane-residual-held-operator-grant", containment, func(t *testing.T, in *Input) {
			in.Grants[natslayout.Occupant{Kind: natsgrant.KindOperator, User: natslayout.OperatorUser(natslayout.StoreAccount)}] = operatorFanoutLane
		}, RuleCaptureResidual, "", true},
	}
	for _, get := range []struct{ label, subject string }{
		{"key", "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.visibility"},
		{"stream-level", "$JS.API.DIRECT.GET.ENVOY_CONTROL"},
		{"any-stream", "$JS.API.DIRECT.GET.*.>"},
		{"whole-api", "$JS.API.>"},
	} {
		rows = append(rows,
			verifierRow{"control-direct-get-" + get.label + "-in-dispatchs-grant", firstHold, func(t *testing.T, in *Input) {
				grant, ok := in.Grants[dispatchOccupant]
				require.True(t, ok, "the step's grants hold no %v", dispatchOccupant)
				grant.Publish = append(slices.Clone(grant.Publish), get.subject)
				in.Grants[dispatchOccupant] = grant
			}, RuleControlDirectGet, get.subject, false},
			verifierRow{"control-direct-get-" + get.label + "-in-static-dispatch", firstHold, func(t *testing.T, in *Input) {
				static := natslayout.Occupant{Kind: natslayout.KindStatic, User: "example-dispatch"}
				grant := natsgrant.FamilyDeny(natsgrant.Dispatch(testMachine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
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
			rows = append(rows, verifierRow{"control-direct-get-" + get.label + "-into-" + into.label, containment, func(t *testing.T, in *Input) {
				importService(t, &in.Layout, into.account, natslayout.StoreAccount, get.subject, "")
			}, RuleControlDirectGet, get.subject, false})
		}
	}
	return rows
}

var rowReaches = map[string]struct{ creator, stream, capture string }{
	"context-records-in-legacy":                        {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_context_records.>"},
	"roles-in-legacy":                                  {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_roles.>"},
	"ci-state-in-legacy":                               {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_ci_state.>"},
	"redelivery-in-legacy":                             {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_webhook_redelivery.>"},
	"mailboxes-in-notifications":                       {natslayout.ClientsAccount, "ENVOY_NOTIFICATIONS", "notifications.envoy.mailbox.>"},
	"presence-beside-leases":                           {natslayout.RoleAccount, "KV_envoy_role_leases", "$KV.envoy_presence.>"},
	"shared-delivery-prefix":                           {natslayout.ClientsAccount, "KV_envoy_ci_state", "_INBOX_envoy.listener.*.legacy.>"},
	"imported-deliver-over-capture":                    {natslayout.ClientsAccount, "KV_envoy_interests", "notifications.team.>"},
	"five-token-create":                                {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"planned-static-user-creates-the-context-consumer": {"static/role-marker-collector", "ENVOY_NOTIFICATIONS", ""},
	"planned-static-user-names-no-consumer":            {"static/role-marker-collector", "ENVOY_NOTIFICATIONS", ""},
	"durable-create":                                   {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"free-name-without-deny":                           {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"webhook-ci-creates-kept":                          {"webhook-listener/service", "ENVOY_CI_EVENTS", ""},
	"listener-bucket-update-kept":                      {"listener/service", "KV_envoy_consumer_repairs", ""},
}

func catchupSessionRows() []verifierRow {
	const oneSession = "envoy.catchup.v1.ses_a.session.>"
	into := func(account, from, subject, alias string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, account, from, subject, alias) }
	}
	static := func(grant natsgrant.Permissions) func(*testing.T, *Input) {
		return func(_ *testing.T, in *Input) { in.Grants[wideStatic] = grant }
	}
	fanout, serving := natslayout.FanoutAccount, natslayout.ServingAccount
	var rows []verifierRow
	for _, at := range []struct {
		step   natslayout.Step
		suffix string
	}{{firstHold, ""}, {containment, "-at-containment"}} {
		for _, row := range []verifierRow{
			{"import-elsewhere", at.step, into(fanout, serving, bus.CatchupSessionSubjects, ""), RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"from-another-exporter", at.step, func(t *testing.T, in *Input) {
				dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, bus.CatchupSessionSubjects)
				importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, bus.CatchupSessionSubjects, "")
			}, RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"import-under-an-alias", at.step, into(fanout, serving, bus.CatchupSessionSubjects, "elsewhere.*.session.>"), RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"import-onto-the-local-name", at.step, into(fanout, serving, "elsewhere.*.session.>", bus.CatchupSessionSubjects), RuleCatchupSessionImport, "elsewhere.*.session.>", false},
			{"stream-onto-the-local-name", at.step, func(t *testing.T, in *Input) {
				importStream(t, &in.Layout, fanout, serving, "elsewhere.*.session.>", natslayout.MapTo(bus.CatchupSessionSubjects))
			}, RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"into-clients-under-an-alias", at.step, into(natslayout.ClientsAccount, natslayout.CatchupStoreAccount, bus.CatchupSessionSubjects, "elsewhere.*.session.>"), RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"from-serving-under-another-name", at.step, func(t *testing.T, in *Input) {
				dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, bus.CatchupSessionSubjects)
				importService(t, &in.Layout, natslayout.ClientsAccount, serving, bus.CatchupSessionSubjects, "alternate.*.>")
			}, RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
			{"into-clients-onto-the-local-name", at.step, into(natslayout.ClientsAccount, natslayout.CatchupStoreAccount, "elsewhere.*.session.>", bus.CatchupSessionSubjects), RuleCatchupSessionImport, "elsewhere.*.session.>", false},
			{"wider-import", at.step, into(fanout, serving, "envoy.catchup.v1.>", ""), RuleCatchupSessionImport, "envoy.catchup.v1.>", false},
			{"import-of-one-session", at.step, into(fanout, serving, oneSession, ""), RuleCatchupSessionImport, oneSession, false},
			{"import-under-a-numbered-placeholder", at.step, into(fanout, serving, "ordinary.*", "envoy.catchup.v1.ses_a.$1.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.$1.read", false},
			{"import-under-a-function-placeholder", at.step, into(fanout, serving, "ordinary.*", "envoy.catchup.v1.ses_a.{{wildcard(1)}}.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.{{wildcard(1)}}.read", false},
			{"import-under-an-unsupported-function", at.step, into(fanout, serving, "ordinary.*", "envoy.catchup.v1.ses_a.{{partition(3,1)}}.read"), RuleNamePlaceholder, "envoy.catchup.v1.ses_a.{{partition(3,1)}}.read", false},
			{"import-of-a-placeholder", at.step, into(fanout, serving, "envoy.catchup.v1.*.$1.>", "elsewhere.*.*.>"), RuleNamePlaceholder, "envoy.catchup.v1.*.$1.>", false},
			{"stream-under-a-placeholder-prefix", at.step, func(t *testing.T, in *Input) {
				importStream(t, &in.Layout, fanout, serving, "ordinary.*", natslayout.WithPrefix("envoy.catchup.v1.ses_a.$1"))
			}, RuleNamePlaceholder, "envoy.catchup.v1.ses_a.$1", false},
			{"stream-onto-a-name-filled-at-delivery", at.step, func(t *testing.T, in *Input) {
				importStream(t, &in.Layout, fanout, serving, "ordinary.*", natslayout.MapTo("envoy.catchup.v1.ses_a.$01.read"))
			}, RuleImportMapping, "envoy.catchup.v1.ses_a.$01.read", false},
			{"stream-under-a-prefix", at.step, func(t *testing.T, in *Input) {
				importStream(t, &in.Layout, fanout, serving, bus.CatchupSessionSubjects, natslayout.WithPrefix("elsewhere"))
			}, RuleCatchupSessionImport, "elsewhere." + bus.CatchupSessionSubjects, false},
			{"static-user", at.step, static(wideGrant()), RuleCatchupSessionPublish, "static/fixture-wide", false},
			{"static-user-denied", at.step, static(wideGrant(bus.CatchupSessionSubjects)), RuleCatchupSessionPublish, "", true},
			{"static-user-of-one-session", at.step, static(natsgrant.Permissions{Publish: []string{oneSession}}), RuleCatchupSessionPublish, "static/fixture-wide", false},
			{"static-user-denied-one-session", at.step, static(wideGrant(oneSession)), RuleCatchupSessionPublish, "static/fixture-wide", false},
		} {
			row.name = "catchup-session-" + row.name + at.suffix
			rows = append(rows, row)
		}
	}
	return rows
}

func TestTheVerifierRefuses(t *testing.T) {
	for _, step := range []natslayout.Step{firstHold, containment} {
		require.Empty(t, Check(fixtureInput(t, step)), "the %s declaration with the fixture rows draws a refusal before any mutation", step)
	}
	rows := append(verifierRows(), catchupSessionRows()...)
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

func TestTheVerifierRefusesAStaticUserThatReachesFanout(t *testing.T) {
	calls := natsgrant.FanoutCalls()
	var denies []string
	oneOfEach := map[string]natsgrant.FanoutCall{}
	for _, call := range calls {
		denies = append(denies, call.Subject)
		oneOfEach[call.Form] = call
	}
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			refusals := func(grant natsgrant.Permissions) []Refusal {
				in := fixtureInput(t, step)
				in.Grants[wideStatic] = grant
				refusals := Check(in)
				requireDistinctLines(t, refusals)
				return slices.DeleteFunc(refusals, func(r Refusal) bool { return r.Rule != RuleFanoutStaticUser })
			}
			requireNames := func(refusals []Refusal, call natsgrant.FanoutCall) {
				require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool {
					return r.Subject == "static/fixture-wide" && r.Account == natslayout.ClientsAccount && strings.Contains(r.Detail, " "+call.Form+",") && strings.Contains(r.Detail, " "+call.On+",")
				}), "no refusal names static/fixture-wide, %s and %s among %v", call.On, call.Form, refusals)
			}
			require.Empty(t, refusals(wideGrant(denies...)), "a static user with every deny")
			open := refusals(wideGrant())
			require.Len(t, open, 2, "a static user with no deny draws one line for the stores and one for the readers")
			for _, call := range calls {
				requireNames(open, call)
			}
			for form, call := range oneOfEach {
				allButOne := slices.DeleteFunc(slices.Clone(denies), func(deny string) bool { return deny == call.Subject })
				without := refusals(wideGrant(allButOne...))
				require.Len(t, without, 1, "a static user without the deny of %s", form)
				requireNames(without, call)
				only := refusals(natsgrant.Permissions{Publish: []string{call.Subject}})
				require.NotEmpty(t, only, "a static user with a right to %s alone", form)
				requireNames(only, call)
			}
			requireNames(refusals(natsgrant.Permissions{Publish: []string{"$KV.envoy_fanout.place.3"}}),
				natsgrant.FanoutCall{On: "envoy_fanout", Form: "$KV.<bucket>.>"})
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

// The context-source-crossing rule refuses a context-source row exported outside JETSTREAM: on
// the containment declaration with the fixture rows, each row (the source's subject, the epoch
// consumer's info and reset, and both flow-control forms) exported from the account that holds the
// context records to any declared account but JETSTREAM draws a context-source-crossing refusal
// naming that row.
func TestTheVerifierRefusesEachContextSourceCrossingOutsideNotifications(t *testing.T) {
	var into []string
	for _, a := range fixtureInput(t, containment).Layout.Accounts {
		if a.Name != natslayout.JetStreamAccount && a.Name != natslayout.StoreAccount {
			into = append(into, a.Name)
		}
	}
	require.Subset(t, into, []string{natslayout.ClientsAccount, natslayout.FanoutAccount, natslayout.RoleAccount, natslayout.LegacyAccount, natslayout.ServingAccount})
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
				in := fixtureInput(t, containment)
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

// On each step's declaration with a fixture catch-up input, whose rows are catch-up's storage
// identity's stored publishes of catch-up's two records into the notification stream with the
// pair as the captures the input adds there, and its input with the pair added to that stream's
// captures as the input adds them, the verifier refuses no family-coverage or classification:
// catch-up's crossing of the witness from CATCHUP_STORE passes the family table as the visibility
// record's does.
func TestCatchupsRecordCapturesPassTheFamilyTable(t *testing.T) {
	pair := []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness"}
	catchup := natslayout.Inputs{CatchupStreamSubjects: map[string][]string{bus.Stream: pair}}
	for _, subject := range pair {
		catchup.CatchupStorageCalls = append(catchup.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: subject, Target: bus.Stream, Response: topology.ResponseSingleton})
	}
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			l := declared(t, step, catchup)
			for _, subject := range pair {
				require.Contains(t, mustAccount(t, &l, natslayout.CatchupStoreAccount).ServiceImports, natslayout.ServiceImport{Subject: subject, From: natslayout.JetStreamAccount}, "CATCHUP_STORE's imports")
			}
			in := InputFor(l, kindGrants(t, l))
			in.Captures[bus.Stream] = append(in.Captures[bus.Stream], pair...)
			refusals := Check(in)
			requireNoRefusal(t, refusals, RuleFamilyCoverage)
			requireNoRefusal(t, refusals, RuleClassification)
		})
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
	case reflect.Int, reflect.Int64:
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
// destination is not: a placeholder there is legitimate, and EffectiveImportSubject judges it.
func TestAPlaceholderInAnyNameOfALayoutIsRefused(t *testing.T) {
	var l natslayout.Layout
	fields := nameFields(t, "", reflect.ValueOf(&l).Elem())
	require.Greater(t, len(fields), 30)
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
