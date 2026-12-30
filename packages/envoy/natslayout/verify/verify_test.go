package verify

import (
	"slices"
	"strings"
	"testing"
	"time"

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

var fixtureLive = []string{"envoy.catchup.v1.*.live.>", "envoy.live.session.>"}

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
			grant = natsgrant.Dispatch(testMachine)
		case natsgrant.KindListener:
			grant = natsgrant.Listener(testMachine)
		case natsgrant.KindWebhookListener:
			grant = natsgrant.WebhookListener(testMachine)
		case natsgrant.KindIntakeReceiver:
			grant = natsgrant.IntakeReceiver()
		case natsgrant.KindDaemon:
			grant = natsgrant.Daemon()
		case natsgrant.KindMeasure:
			grant = natsgrant.Measure()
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
		case natsgrant.KindRoleRPC:
			grant = natsgrant.RoleRPC()
		case natsgrant.KindRoleStorage:
			grant = natsgrant.RoleStorage()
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
		CatchupLiveSubjects:   fixtureLive,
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
	in.CutWriters[natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}] = natsgrant.Listener(testMachine)
	in.CutWriters[natslayout.Occupant{Kind: natsgrant.KindWebhookListener, User: "service"}] = natsgrant.WebhookListener(testMachine)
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
	in := productionInput(t, natslayout.StepFirstHold)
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
	fanoutOccupant       = natslayout.Occupant{Kind: natsgrant.KindFanout, User: "service"}
	roleStorage          = natslayout.Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}
	roleNonWriter        = natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}
	releasedOperator     = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "service"}
	notificationsCreate  = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS"
	readinessKeyGet      = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
	fanoutStreamGet      = "$JS.API.DIRECT.GET.KV_envoy_fanout"
	checkpointKeyGet     = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.*"
	checkpointOneKeyGet  = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0"
	notificationsDelete  = "$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS"
	mailboxesDelete      = "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES"
	firstHold            = natslayout.StepFirstHold
	containment          = natslayout.StepContainment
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
	intakeReceiver := natslayout.Occupant{Kind: natsgrant.KindIntakeReceiver, User: natscred.ServiceUser}
	rows := []verifierRow{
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
		{"catchup-session-import-elsewhere", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.ServingAccount, bus.CatchupSessionSubjects, "")
		}, RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
		{"catchup-session-from-another-exporter", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, bus.CatchupSessionSubjects)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, bus.CatchupSessionSubjects, "")
		}, RuleCatchupSessionImport, bus.CatchupSessionSubjects, false},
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
			in.Grants[roleStorage] = reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
		}, RuleClassification, "notifications.envoy.kept.session.>", false},
		{"fanout-occupant-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, fanoutOccupant, natslayout.ClientsAccount)
		}, RuleClassification, "notifications.envoy.mailbox.session.>", false},
		{"catchup-census-in-clients", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindCatchupCensus, User: "service"}, natslayout.ClientsAccount)
		}, RuleClassification, "catchup-census/service", false},
		{"non-writer-beside-role-storage", firstHold, func(t *testing.T, in *Input) {
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
			place(&in.Layout, roleNonWriter, natslayout.RoleAccount)
			in.Grants[roleStorage] = reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
		}, RuleClassification, "notifications.envoy.kept.session.>", false},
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
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
			grant := reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
			grant.Publish = append(grant.Publish, bus.MailboxHoldBarrier)
			in.Grants[roleStorage] = grant
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.MailboxesAccount, bus.MailboxHoldBarrier, "")
		}, RuleRouteExclusion, bus.MailboxHoldBarrier, false},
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
		{"notifications-delete-elsewhere", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.JetStreamAccount, notificationsDelete, "")
		}, RuleDeleteImport, notificationsDelete, false},
		{"wake-crossing-as-stream-import", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, "notifications.legion.*.wake")
			importStream(t, &in.Layout, natslayout.JetStreamAccount, natslayout.FanoutAccount, "notifications.legion.*.wake", natslayout.SameName())
		}, RuleWakeCrossing, "notifications.legion.*.wake", false},
		{"wake-crossing-onto-shared-wake", firstHold, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, bus.LegionWakeTopic, "")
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
		}, RulePlacementAccount, "catchup-store/service", false},
		{"role-occupant-account-undeclared", firstHold, func(t *testing.T, in *Input) {
			dropAccount(t, &in.Layout, natslayout.RoleAccount)
			place(&in.Layout, roleStorage, natslayout.RoleAccount)
		}, RulePlacementAccount, natsgrant.KindRoleStorage + "/" + natscred.RoleStorageUser, false},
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
		{"leases-and-succession-together", containment, func(t *testing.T, in *Input) {
			moveStream(t, &in.Layout, "KV_envoy_role_succession", natslayout.RoleLeasesAccount)
		}, RuleContainmentAccount, "$KV.envoy_role_succession.>", false},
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
		{"catchup-live-pattern-export", firstHold, func(t *testing.T, in *Input) {
			importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.CatchupStoreAccount, fixtureLive[1], natslayout.SameName())
		}, RuleCatchupLiveExport, fixtureLive[1], false},
		{"fanout-direct-get-elsewhere", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ServingAccount, natslayout.StoreAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-third-importer", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.ClickHouseAccount, natslayout.StoreAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
		{"readiness-widened", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.ClientsAccount, readinessKeyGet)
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.StoreAccount, fanoutStreamGet+".>", "")
		}, RuleFanoutCrossing, fanoutStreamGet + ".>", false},
		{"readiness-widened-stream-level", firstHold, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.RoleAccount, readinessKeyGet)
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
		{"fanout-get-from-another-exporter", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.FanoutAccount, fanoutStreamGet)
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.JetStreamAccount, fanoutStreamGet, "")
		}, RuleFanoutCrossing, fanoutStreamGet, false},
		{"readiness-get-from-another-exporter", containment, func(t *testing.T, in *Input) {
			dropServiceImport(t, &in.Layout, natslayout.RoleAccount, readinessKeyGet)
			importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, readinessKeyGet, "")
		}, RuleFanoutCrossing, readinessKeyGet, false},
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
			importService(t, &in.Layout, natslayout.ClientsAccount, natslayout.PresenceAccount, readerPresenceReset, "")
		}, RuleReaderReset, readerPresenceReset, false},
		{"reader-create-form", containment, func(t *testing.T, in *Input) {
			importService(t, &in.Layout, natslayout.FanoutAccount, natslayout.PresenceAccount, readerPresenceCreate, "")
		}, RuleReaderReset, readerPresenceCreate, false},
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
			grant := natsgrant.Dispatch(testMachine)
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
				grant := natsgrant.Dispatch(testMachine)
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
	"context-records-in-legacy":      {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_context_records.>"},
	"roles-in-legacy":                {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_roles.>"},
	"ci-state-in-legacy":             {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_ci_state.>"},
	"redelivery-in-legacy":           {natslayout.ClientsAccount, "KV_envoy_interests", "$KV.envoy_webhook_redelivery.>"},
	"mailboxes-in-notifications":     {natslayout.ClientsAccount, "ENVOY_NOTIFICATIONS", "notifications.envoy.mailbox.>"},
	"leases-and-succession-together": {natslayout.RoleAccount, "KV_envoy_role_leases", "$KV.envoy_role_succession.>"},
	"shared-delivery-prefix":         {natslayout.ClientsAccount, "KV_envoy_ci_state", "_INBOX_envoy.listener.*.legacy.>"},
	"imported-deliver-over-capture":  {natslayout.ClientsAccount, "KV_envoy_interests", "notifications.team.>"},
	"five-token-create":              {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"durable-create":                 {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"free-name-without-deny":         {"listener/service", "ENVOY_NOTIFICATIONS", ""},
	"webhook-ci-creates-kept":        {"webhook-listener/service", "ENVOY_CI_EVENTS", ""},
	"listener-bucket-update-kept":    {"listener/service", "KV_envoy_consumer_repairs", ""},
}

func TestTheVerifierRefuses(t *testing.T) {
	for _, step := range []natslayout.Step{firstHold, containment} {
		require.Empty(t, Check(fixtureInput(t, step)), "the %s declaration with the fixture rows draws a refusal before any mutation", step)
	}
	rows := verifierRows()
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

func setJudgedGrant(in *Input, o natslayout.Occupant, grant natsgrant.Permissions) {
	in.Grants[o] = grant
	delete(in.CutWriters, o)
}

func TestRoleExecuteGrantRefusesUnauthorizedEffectiveAuthority(t *testing.T) {
	rule := RuleRoleExecuteGrant
	const (
		executeSubject = "envoy.roles.v1.execute"
		executeQueued  = "envoy.roles.v1.execute envoy-role-executors"
		replyPrefix    = "_INBOX_envoy.role-storage.service.>"
	)
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			for _, row := range []struct {
				name, kind, user, subject string
				grant                     natsgrant.Permissions
			}{
				{"static-sub-execute", natslayout.KindStatic, "custom", executeSubject, natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{executeSubject}}},
				{"static-sub-queued-execute", natslayout.KindStatic, "custom", "envoy.roles.v1.execute *", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"envoy.roles.v1.execute *"}}},
				{"static-sub-wildcard-execute", natslayout.KindStatic, "custom", "envoy.roles.>", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"envoy.roles.>"}}},
				{"static-sub-broad", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{">"}}},
				{"static-pub-execute", natslayout.KindStatic, "custom", executeSubject, natsgrant.Permissions{Publish: []string{executeSubject}, Subscribe: []string{"example.unused"}}},
				{"static-pub-wildcard-execute", natslayout.KindStatic, "custom", "envoy.roles.>", natsgrant.Permissions{Publish: []string{"envoy.roles.>"}, Subscribe: []string{"example.unused"}}},
				{"static-pub-exact-reply", natslayout.KindStatic, "custom", "_INBOX_envoy.role-storage.service.reply", natsgrant.Permissions{Publish: []string{"_INBOX_envoy.role-storage.service.reply"}, Subscribe: []string{"example.unused"}}},
				{"static-pub-wildcard-reply", natslayout.KindStatic, "custom", "_INBOX_envoy.*.service.>", natsgrant.Permissions{Publish: []string{"_INBOX_envoy.*.service.>"}, Subscribe: []string{"example.unused"}}},
				{"static-pub-broad", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"example.unused"}}},
				{"static-sub-exact-reply", natslayout.KindStatic, "custom", "_INBOX_envoy.role-storage.service.reply", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"_INBOX_envoy.role-storage.service.reply"}}},
				{"static-sub-prefix-reply", natslayout.KindStatic, "custom", "_INBOX_envoy.>", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"_INBOX_envoy.>"}}},
				{"static-sub-wildcard-reply", natslayout.KindStatic, "custom", "_INBOX_envoy.*.service.>", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"_INBOX_envoy.*.service.>"}}},
				{"static-broad-missing-pub-execute-deny", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{replyPrefix}, Subscribe: []string{">"}, SubscribeDeny: []string{executeSubject, replyPrefix}}},
				{"static-broad-missing-pub-reply-deny", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{executeSubject}, Subscribe: []string{">"}, SubscribeDeny: []string{executeSubject, replyPrefix}}},
				{"static-broad-missing-sub-execute-deny", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{executeSubject, replyPrefix}, Subscribe: []string{">"}, SubscribeDeny: []string{replyPrefix}}},
				{"static-broad-missing-sub-reply-deny", natslayout.KindStatic, "custom", ">", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{executeSubject, replyPrefix}, Subscribe: []string{">"}, SubscribeDeny: []string{executeSubject}}},
				{"static-partial-pub-reply-deny", natslayout.KindStatic, "custom", "_INBOX_envoy.>", natsgrant.Permissions{Publish: []string{"_INBOX_envoy.>"}, PublishDeny: []string{"_INBOX_envoy.role-storage.service.*"}, Subscribe: []string{"example.unused"}}},
				{"static-partial-sub-reply-deny", natslayout.KindStatic, "custom", "_INBOX_envoy.>", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"_INBOX_envoy.>"}, SubscribeDeny: []string{"_INBOX_envoy.role-storage.service.*"}}},
				{"static-unrelated-execute-deny", natslayout.KindStatic, "custom", "envoy.roles.>", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{"envoy.roles.>"}, SubscribeDeny: []string{"envoy.roles.v1.execute.extra"}}},
				{"listener-broad-execute", natsgrant.KindListener, "service", ">", natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{">"}}},
				{"listener-broad-reply", natsgrant.KindListener, "service", ">", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"example.unused"}}},
				{"listener-execute-without-delta", natsgrant.KindListener, "service", executeQueued, natsgrant.Permissions{Publish: []string{"example.unused"}, Subscribe: []string{executeQueued}}},
				{"listener-reply-without-delta", natsgrant.KindListener, "service", replyPrefix, natsgrant.Permissions{Publish: []string{replyPrefix}, Subscribe: []string{"example.unused"}}},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					setJudgedGrant(&in, natslayout.Occupant{Kind: row.kind, User: row.user}, row.grant)
					requireRefusal(t, Check(in), rule, row.subject)
				})
			}
			executor, err := natsgrant.ListenerExecutor(testMachine)
			require.NoError(t, err)
			for _, row := range []struct{ name, kind, user string }{
				{"edge-copied-executor", natsgrant.KindEdgeListener, "service"},
				{"static-copied-executor", natslayout.KindStatic, "listener-host"},
				{"webhook-copied-executor", natsgrant.KindWebhookListener, "service"},
				{"unknown-copied-executor", "host", "service"},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					setJudgedGrant(&in, natslayout.Occupant{Kind: row.kind, User: row.user}, executor)
					refusals := Check(in)
					requireRefusal(t, refusals, rule, executeQueued)
					requireRefusal(t, refusals, rule, replyPrefix)
				})
			}
			for _, mutation := range []struct {
				name string
				edit func(*natsgrant.Permissions)
			}{
				{"broad-subscribe", func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, ">") }},
				{"broad-publish", func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, ">") }},
				{"pub-execute", func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, executeSubject) }},
				{"sub-reply", func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, replyPrefix) }},
				{"wrong-completion-id", func(p *natsgrant.Permissions) {
					p.Publish[0] = strings.Replace(p.Publish[0], ".listener.m1.", ".listener.other.", 1)
				}},
				{"wrong-execute-queue", func(p *natsgrant.Permissions) { p.Subscribe[0] = executeSubject + " another-queue" }},
			} {
				t.Run("listener-"+mutation.name, func(t *testing.T) {
					in := productionInput(t, step)
					grant, err := natsgrant.ListenerExecutor(testMachine)
					require.NoError(t, err)
					mutation.edit(&grant)
					setJudgedGrant(&in, natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}, grant)
					require.True(t, slices.ContainsFunc(Check(in), func(r Refusal) bool { return r.Rule == rule }))
				})
			}
			for _, row := range []struct {
				name, subject string
				mutate        func(*testing.T, *Input)
			}{
				{"old-service-import-kept", executeSubject, func(t *testing.T, in *Input) {
					role := mustAccount(t, &in.Layout, natslayout.RoleAccount)
					if !slices.ContainsFunc(role.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == executeSubject }) {
						importService(t, &in.Layout, natslayout.RoleAccount, natslayout.ClientsAccount, executeSubject, "")
					}
				}},
				{"reply-stream-into-serving", replyPrefix, func(t *testing.T, in *Input) {
					importStream(t, &in.Layout, natslayout.ServingAccount, natslayout.ClientsAccount, replyPrefix, natslayout.SameName())
				}},
				{"execute-stream-into-serving", executeSubject, func(t *testing.T, in *Input) {
					importStream(t, &in.Layout, natslayout.ServingAccount, natslayout.RoleAccount, executeSubject, natslayout.SameName())
				}},
				{"reply-stream-aliased", "alt." + replyPrefix, func(t *testing.T, in *Input) {
					importStream(t, &in.Layout, natslayout.RoleAccount, natslayout.ClientsAccount, replyPrefix, natslayout.WithPrefix("alt"))
				}},
				{"execute-stream-aliased", "alt." + executeSubject, func(t *testing.T, in *Input) {
					importStream(t, &in.Layout, natslayout.ClientsAccount, natslayout.RoleAccount, executeSubject, natslayout.WithPrefix("alt"))
				}},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					row.mutate(t, &in)
					requireRefusal(t, Check(in), rule, row.subject)
				})
			}
		})
	}
}

func TestRoleExecuteGrantKeepsCanonicalExecutorAndEffectiveDenies(t *testing.T) {
	rule := RuleRoleExecuteGrant
	const (
		executeSubject = "envoy.roles.v1.execute"
		replyPrefix    = "_INBOX_envoy.role-storage.service.>"
	)
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			t.Run("canonical-listener", func(t *testing.T) {
				in := productionInput(t, step)
				grant := natsgrant.Listener(testMachine)
				executor, err := natsgrant.ListenerExecutor(testMachine)
				require.NoError(t, err)
				grant.Publish = append(grant.Publish, executor.Publish...)
				grant.Subscribe = append(grant.Subscribe, executor.Subscribe...)
				grant.PublishDeny = append(grant.PublishDeny, executor.PublishDeny...)
				grant.SubscribeDeny = append(grant.SubscribeDeny, executor.SubscribeDeny...)
				setJudgedGrant(&in, natslayout.Occupant{Kind: natsgrant.KindListener, User: "service"}, grant)
				requireNoRefusal(t, Check(in), rule)
			})
			for _, row := range []struct {
				name  string
				grant natsgrant.Permissions
			}{
				{"exact-denies", natsgrant.Permissions{
					Publish:       []string{">"},
					PublishDeny:   []string{executeSubject, replyPrefix},
					Subscribe:     []string{">"},
					SubscribeDeny: []string{executeSubject, replyPrefix},
				}},
				{"overlap-with-full-denies", natsgrant.Permissions{
					Publish:       []string{"_INBOX_envoy.*.service.>", "envoy.roles.v1.*"},
					PublishDeny:   []string{executeSubject, replyPrefix},
					Subscribe:     []string{"envoy.roles.v1.* envoy-role-executors", "_INBOX_envoy.>"},
					SubscribeDeny: []string{executeSubject, replyPrefix},
				}},
				{"only-reply-overlap-denied", natsgrant.Permissions{
					Publish:     []string{"_INBOX_envoy.role-storage.service.reply"},
					PublishDeny: []string{"_INBOX_envoy.role-storage.service.reply"},
					Subscribe:   []string{"example.unused"},
				}},
				{"unrelated-subjects", natsgrant.Permissions{
					Publish:   []string{"_INBOX_envoy.role-storage-other.service.reply"},
					Subscribe: []string{"envoy.roles.v1.execute.extra"},
				}},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					setJudgedGrant(&in, natslayout.Occupant{Kind: natslayout.KindStatic, User: "custom"}, row.grant)
					requireNoRefusal(t, Check(in), rule)
				})
			}
		})
	}
}

func listenerSendInput(t *testing.T, step natslayout.Step, kind string, edit func(*natsgrant.Permissions)) Input {
	t.Helper()
	var grant natsgrant.Permissions
	switch kind {
	case natsgrant.KindListener:
		grant = natsgrant.Listener(testMachine)
	case natsgrant.KindWebhookListener:
		grant = natsgrant.WebhookListener(testMachine)
	case natsgrant.KindDispatch:
		grant = natsgrant.Dispatch(testMachine)
	default:
		grant = natsgrant.Daemon()
	}
	edit(&grant)
	in := productionInput(t, step)
	setJudgedGrant(&in, natslayout.Occupant{Kind: kind, User: "service"}, grant)
	return in
}

func withDelta(t *testing.T, grant *natsgrant.Permissions, delta natsgrant.Permissions, err error) {
	t.Helper()
	require.NoError(t, err)
	grant.Publish = append(grant.Publish, delta.Publish...)
	grant.Subscribe = append(grant.Subscribe, delta.Subscribe...)
}

func TestRoleSendGrantTakesEachListenersOwnSend(t *testing.T) {
	for _, step := range []natslayout.Step{firstHold, containment} {
		for _, kind := range []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatch} {
			t.Run(string(step)+"/"+kind, func(t *testing.T) {
				in := listenerSendInput(t, step, kind, func(p *natsgrant.Permissions) {
					send, err := natsgrant.ListenerSend(testMachine)
					withDelta(t, p, send, err)
				})
				requireNoRefusal(t, Check(in), RuleRoleSendGrant)
			})
		}
		t.Run(string(step)+"/executor", func(t *testing.T) {
			in := listenerSendInput(t, step, natsgrant.KindListener, func(p *natsgrant.Permissions) {
				executor, err := natsgrant.ListenerExecutor(testMachine)
				withDelta(t, p, executor, err)
			})
			requireNoRefusal(t, Check(in), RuleRoleSendGrant)
		})
	}
}

func TestRoleSendGrantRefusesAnySendButAListenersOwn(t *testing.T) {
	const (
		foreignContext = "envoy.roles.v1.send.listener.m1.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		leaseInfo      = "$JS.API.STREAM.INFO.KV_envoy_role_leases"
		leaseGet       = "$JS.API.STREAM.MSG.GET.KV_envoy_role_leases"
		leaseDirect    = "$JS.API.DIRECT.GET.KV_envoy_role_leases.>"
	)
	foreign, err := natsgrant.ListenerSend("m2")
	require.NoError(t, err)
	publish := func(subject string) func(*natsgrant.Permissions) {
		return func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, subject) }
	}
	subscribe := func(subject string) func(*natsgrant.Permissions) {
		return func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, subject) }
	}
	for _, step := range []natslayout.Step{firstHold, containment} {
		for _, kind := range []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatch} {
			for _, row := range []struct {
				name, subject string
				edit          func(*natsgrant.Permissions)
			}{
				{"foreign-id", foreign.Publish[0], publish(foreign.Publish[0])},
				{"foreign-context", foreignContext, publish(foreignContext)},
				{"wildcard-context", "envoy.roles.v1.send.listener.m1.*", publish("envoy.roles.v1.send.listener.m1.*")},
				{"wildcard-id", "envoy.roles.v1.send.listener.*.*", publish("envoy.roles.v1.send.listener.*.*")},
				{"wildcard-send", "envoy.roles.v1.send.>", publish("envoy.roles.v1.send.>")},
				{"foreign-reply", foreign.Subscribe[0], subscribe(foreign.Subscribe[0])},
				{"wildcard-reply", "_INBOX_envoy.listener.>", subscribe("_INBOX_envoy.listener.>")},
				{"lease-info", leaseInfo, publish(leaseInfo)},
				{"lease-get", leaseGet, publish(leaseGet)},
				{"lease-direct-get", leaseDirect, publish(leaseDirect)},
			} {
				t.Run(string(step)+"/"+kind+"/"+row.name, func(t *testing.T) {
					in := listenerSendInput(t, step, kind, func(p *natsgrant.Permissions) {
						send, err := natsgrant.ListenerSend(testMachine)
						withDelta(t, p, send, err)
						row.edit(p)
					})
					requireRefusal(t, Check(in), RuleRoleSendGrant, row.subject)
				})
			}
		}
		t.Run(string(step)+"/daemon", func(t *testing.T) {
			own, err := natsgrant.ListenerSend(testMachine)
			in := listenerSendInput(t, step, natsgrant.KindDaemon, func(p *natsgrant.Permissions) { withDelta(t, p, own, err) })
			refusals := Check(in)
			requireRefusal(t, refusals, RuleRoleSendGrant, own.Publish[0])
			requireRefusal(t, refusals, RuleRoleSendGrant, own.Subscribe[0])
		})
	}
}

func TestRoleSharedWakeCrossingIsExactAndAccountBound(t *testing.T) {
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			t.Run("role-shared-wake", func(t *testing.T) {
				in := productionInput(t, step)
				role := mustAccount(t, &in.Layout, natslayout.RoleAccount)
				if !slices.ContainsFunc(role.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == bus.LegionWakeTopic }) {
					importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, bus.LegionWakeTopic, "")
				}
				requireNoRefusal(t, Check(in), RuleWakeCrossing)
			})
			t.Run("role-second-occupant", func(t *testing.T) {
				in := productionInput(t, step)
				role := mustAccount(t, &in.Layout, natslayout.RoleAccount)
				if !slices.ContainsFunc(role.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == bus.LegionWakeTopic }) {
					importService(t, &in.Layout, natslayout.RoleAccount, natslayout.JetStreamAccount, bus.LegionWakeTopic, "")
				}
				place(&in.Layout, natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}, natslayout.RoleAccount)
				requireRefusal(t, Check(in), RuleWakeCrossing, bus.LegionWakeTopic)
			})
			for _, row := range []struct {
				name, from, subject, alias string
				stream                     bool
			}{
				{"fanout-shared-wake", natslayout.FanoutAccount, "notifications.legion.wake", "", false},
				{"serving-shared-wake", natslayout.ServingAccount, "notifications.legion.wake", "", false},
				{"role-aliased-wake", natslayout.RoleAccount, "notifications.legion.wake", "other.wake", false},
				{"role-broad-wake", natslayout.RoleAccount, "notifications.legion.>", "", false},
				{"role-project-wake", natslayout.RoleAccount, "notifications.legion.*.wake", "", false},
				{"role-private-wake", natslayout.RoleAccount, bus.PrivateLegionWakeSubjects(), "", false},
				{"role-stream-wake", natslayout.RoleAccount, "notifications.legion.wake", "", true},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					if row.stream {
						importStream(t, &in.Layout, natslayout.JetStreamAccount, row.from, row.subject, natslayout.SameName())
					} else {
						importService(t, &in.Layout, row.from, natslayout.JetStreamAccount, row.subject, row.alias)
					}
					requireRefusal(t, Check(in), RuleWakeCrossing, row.subject)
				})
			}
		})
	}
}

func TestTheVerifierAcceptsOnlyRoleMarksReconciledLiteral(t *testing.T) {
	const get = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled"
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			holder := natslayout.StoreAccount
			if step == firstHold {
				holder = natslayout.JetStreamAccount
			}
			in := productionInput(t, step)
			role := mustAccount(t, &in.Layout, natslayout.RoleAccount)
			if !slices.ContainsFunc(role.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == get }) {
				importService(t, &in.Layout, natslayout.RoleAccount, holder, get, "")
			}
			refusals := Check(in)
			requireNoRefusal(t, refusals, RuleFanoutCrossing)
			requireNoRefusal(t, refusals, RuleBookingImport)
			for _, row := range []struct{ name, account, from, subject, alias string }{
				{"clients", natslayout.ClientsAccount, holder, get, ""},
				{"serving", natslayout.ServingAccount, holder, get, ""},
				{"fanout", natslayout.FanoutAccount, holder, get, ""},
				{"wrong-holder", natslayout.RoleAccount, natslayout.ServingAccount, get, ""},
				{"aliased", natslayout.RoleAccount, holder, get, "other.reconciled"},
				{"wildcard-key", natslayout.RoleAccount, holder, fanoutStreamGet + ".$KV.envoy_fanout.*", ""},
				{"wildcard-tail", natslayout.RoleAccount, holder, fanoutStreamGet + ".$KV.envoy_fanout.>", ""},
				{"wildcard-stream", natslayout.RoleAccount, holder, "$JS.API.DIRECT.GET.*.$KV.envoy_fanout.marks-reconciled", ""},
				{"stream-level", natslayout.RoleAccount, holder, fanoutStreamGet, ""},
				{"fanout-info", natslayout.RoleAccount, holder, "$JS.API.STREAM.INFO.KV_envoy_fanout", ""},
				{"fanout-msg-get", natslayout.RoleAccount, holder, "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", ""},
				{"other-key", natslayout.RoleAccount, holder, fanoutStreamGet + ".$KV.envoy_fanout.wake-key", ""},
				{"checkpoint", natslayout.RoleAccount, holder, checkpointOneKeyGet, ""},
				{"put", natslayout.RoleAccount, holder, "$KV.envoy_fanout.marks-reconciled", ""},
			} {
				t.Run(row.name, func(t *testing.T) {
					in := productionInput(t, step)
					importService(t, &in.Layout, row.account, row.from, row.subject, row.alias)
					requireRefusal(t, Check(in), RuleFanoutCrossing, row.subject)
				})
			}
			t.Run("stream-import", func(t *testing.T) {
				in := productionInput(t, step)
				importStream(t, &in.Layout, natslayout.RoleAccount, holder, get, natslayout.SameName())
				requireRefusal(t, Check(in), RuleFanoutCrossing, get)
			})
		})
	}
}

func TestTheVerifierRefusesOwnerWakeImportsOutsideItsWriters(t *testing.T) {
	const wake = "notifications.envoy.ownerwake.*"
	type shape struct {
		name, from, subject, alias, refused string
		local                               natslayout.Local
		stream                              bool
	}
	var shapes []shape
	for _, pattern := range []string{wake, "notifications.envoy.ownerwake.owner", "notifications.envoy.ownerwake.>", "notifications.envoy.*.*", "notifications.>", ">"} {
		shapes = append(shapes, shape{name: pattern, from: natslayout.JetStreamAccount, subject: pattern, refused: pattern})
	}
	shapes = append(shapes,
		shape{name: "aliased-target", from: natslayout.JetStreamAccount, subject: wake, alias: "ordinary.wake", refused: wake},
		shape{name: "aliased-local", from: natslayout.JetStreamAccount, subject: "ordinary.wake", alias: "notifications.envoy.ownerwake.owner", refused: "ordinary.wake"},
		shape{name: "stream", from: natslayout.FanoutAccount, subject: wake, stream: true, local: natslayout.SameName(), refused: wake},
		shape{name: "mapped-stream", from: natslayout.FanoutAccount, subject: "ordinary.wake", stream: true, local: natslayout.MapTo("notifications.envoy.ownerwake.owner"), refused: "notifications.envoy.ownerwake.owner"},
		shape{name: "through-role", from: natslayout.RoleAccount, subject: wake, refused: wake},
	)
	for _, step := range []natslayout.Step{firstHold, containment} {
		t.Run(string(step), func(t *testing.T) {
			base := productionInput(t, step)
			for _, account := range base.Layout.Accounts {
				if account.Name == natslayout.RoleAccount || account.Name == natslayout.FanoutAccount {
					continue
				}
				for _, shape := range shapes {
					t.Run(account.Name+"/"+shape.name, func(t *testing.T) {
						in, reached := base, shape.from
						in.Layout.Accounts = slices.Clone(base.Layout.Accounts)
						importer := mustAccount(t, &in.Layout, account.Name)
						if shape.stream {
							reached = account.Name
							importer.StreamImports = append(slices.Clone(importer.StreamImports), natslayout.StreamImport{Subject: shape.subject, From: shape.from, Local: shape.local})
						} else {
							importer.ServiceImports = append(slices.Clone(importer.ServiceImports), natslayout.ServiceImport{Subject: shape.subject, From: shape.from, Alias: shape.alias})
						}
						j := newJudge(in)
						ownerWakeCrossing(j)
						require.Len(t, j.refusals, 1)
						require.Equal(t, RuleWakeCrossing, j.refusals[0].Rule)
						require.Equal(t, reached, j.refusals[0].Account)
						require.Equal(t, shape.refused, j.refusals[0].Subject)
					})
				}
			}
			for _, account := range []string{natslayout.RoleAccount, natslayout.FanoutAccount} {
				t.Run(account+"/exact", func(t *testing.T) {
					in := productionInput(t, step)
					a := mustAccount(t, &in.Layout, account)
					if !slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == wake }) {
						importService(t, &in.Layout, account, natslayout.JetStreamAccount, wake, "")
					}
					requireNoRefusal(t, Check(in), RuleWakeCrossing)
				})
				t.Run(account+"/second-occupant", func(t *testing.T) {
					in := productionInput(t, step)
					a := mustAccount(t, &in.Layout, account)
					if !slices.ContainsFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == wake }) {
						importService(t, &in.Layout, account, natslayout.JetStreamAccount, wake, "")
					}
					place(&in.Layout, roleNonWriter, account)
					requireRefusal(t, Check(in), RuleWakeCrossing, wake)
				})
				for _, row := range []struct{ name, subject, alias, from string }{
					{"broad", "notifications.envoy.ownerwake.>", "", natslayout.JetStreamAccount},
					{"alias", wake, "ordinary.wake", natslayout.JetStreamAccount},
					{"local-alias", "ordinary.wake", "notifications.envoy.ownerwake.owner", natslayout.JetStreamAccount},
					{"wrong-holder", wake, "", natslayout.ServingAccount},
				} {
					t.Run(account+"/"+row.name, func(t *testing.T) {
						in := productionInput(t, step)
						importService(t, &in.Layout, account, row.from, row.subject, row.alias)
						requireRefusal(t, Check(in), RuleWakeCrossing, row.subject)
					})
				}
			}
		})
	}
}

func TestRoleMarksOwnerWakeFamilyNamesBothWriterAccounts(t *testing.T) {
	require.Empty(t, UncoveredCaptures([]string{"notifications.envoy.ownerwake.>"}))
	family, ok := Covered("notifications.envoy.ownerwake.owner")
	require.True(t, ok)
	require.Equal(t, reviewed.ClassNeverJoins, family.Class)
	require.ElementsMatch(t, []string{"fanout", "role-storage"}, family.Writers)
	for _, step := range []string{"first-hold", "containment"} {
		require.ElementsMatch(t, []string{"FANOUT", "ROLE"}, family.WriterAccounts[step])
		require.Equal(t, "JETSTREAM", family.CaptureAccount[step])
	}
	require.NotContains(t, reviewed.ClosedCrossings(), "notifications.envoy.ownerwake.*")
	require.NotContains(t, reviewed.ClosedCrossings(), "notifications.envoy.ownerwake.>")
	grant := reviewed.WriterGrants()[reviewed.IdentityRoleStorage]
	require.True(t, publishes(grant, "notifications.envoy.ownerwake.owner"))
}
