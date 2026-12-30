package natslayout

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	intakestores "github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	jsAPI       = "$JS.API."
	jsAck       = "$JS.ACK."
	jsFlow      = "$JS.FC."
	kvKeys      = "$KV."
	kvStream    = "KV_"
	objStream   = "OBJ_"
	objSubjects = "$O."
)

var (
	streamedResponse = Response{Type: topology.ResponseStream}
	singleResponse   = Response{Type: topology.ResponseSingleton}
	readResponse     = Response{Type: topology.ResponseSingleton, Threshold: 2 * time.Minute}
)

type perStackCrossing struct {
	step             Step
	exporter, suffix string
}

type perStackRowKind struct {
	prefix, importer string
	crossings        []perStackCrossing
}

var perStackRowKinds = [...]perStackRowKind{{
	prefix:    natsgrant.EdgeInboxPrefix(""),
	importer:  ClientsAccount,
	crossings: []perStackCrossing{{StepSession, GlobalAccount, ".notifications.>"}},
}}

type clientCalls int

const (
	noCalls clientCalls = iota
	flowReplies
	readCalls
	readerCalls
)

type store struct {
	stream  string
	account string
	clients clientCalls
}

const waitingItemsBucket = "envoy_waiting_items"

func stores() []store {
	deliveries, bodies, _ := intakeStores()
	rows := []store{
		{bus.Stream, GlobalAccount, readerCalls},
		{topology.MeasureStream, GlobalAccount, readCalls},
		{topology.CIEventsStream, GlobalAccount, readCalls},
		{topology.CICopiesStream, GlobalAccount, readCalls},
		{topology.CIReceiptsStream, GlobalAccount, readCalls},
		{deliveries, GlobalAccount, noCalls},
		{bodies, GlobalAccount, noCalls},
		{native.MailboxStream, MailboxesAccount, flowReplies},
		{topology.ControlStream, StoreAccount, noCalls},
	}
	for _, bucket := range []store{
		{bus.InterestBucket, GlobalAccount, readerCalls},
		{bus.SessionBucket, GlobalAccount, readerCalls},
		{bus.KnownSessionBucket, GlobalAccount, readerCalls},
		{bus.LegionAgentBucket, GlobalAccount, readerCalls},
		{bus.DPoPProofBucket, GlobalAccount, readerCalls},
		{bus.RoleClaimBucket, GlobalAccount, readerCalls},
		{bus.CIStateBucket, GlobalAccount, readerCalls},
		{bus.MergeStateBucket, GlobalAccount, readerCalls},
		{bus.PrivateProjectsBucket, GlobalAccount, readerCalls},
		{bus.WebhookRedeliveryBucket, GlobalAccount, readerCalls},
		{bus.ListenerStateBucket, GlobalAccount, readCalls},
		{legiontasks.Bucket, GlobalAccount, readCalls},
		{bus.LastSeenBucket, GlobalAccount, readCalls},
		{natsgrant.PrivacyAnswerBucket, GlobalAccount, readCalls},
		{waitingItemsBucket, GlobalAccount, readCalls},
		{native.PresenceBucket, GlobalAccount, flowReplies},
		{bus.RoleLeasesBucket, RoleLeasesAccount, flowReplies},
		{bus.RoleSuccessionBucket, RoleSuccessionAccount, flowReplies},
		{bus.RefusalsBucket, StoreAccount, readCalls},
		{consumernames.SessionBucket, StoreAccount, readCalls},
		{bus.ConsumerRepairsBucket, StoreAccount, readCalls},
		{native.MarksBucket, StoreAccount, noCalls},
		{native.FanoutBucket, StoreAccount, flowReplies},
		{topology.FanoutLivenessBucket, StoreAccount, flowReplies},
		{native.PositionsBucket, StoreAccount, flowReplies},
		{native.ContextRecordsBucket, StoreAccount, noCalls},
	} {
		bucket.stream = kvStream + bucket.stream
		rows = append(rows, bucket)
	}
	for _, stream := range catchupStores() {
		rows = append(rows, store{stream, StoreAccount, noCalls})
	}
	return rows
}

func intakeStores() (deliveries, bodies string, routes []string) {
	for _, s := range intakestores.Declared(intakestores.Copies) {
		switch {
		case s.Stream != nil:
			deliveries = s.Stream.Name
			routes = slices.DeleteFunc(slices.Clone(s.Stream.Subjects), func(subject string) bool { return subject == bus.IntakeDeliveryFenceSubject })
		case s.Object != nil:
			bodies = objStream + s.Object.Bucket
		}
	}
	return deliveries, bodies, routes
}

func storeAccountNames() []string {
	var accounts []string
	for _, st := range stores() {
		if !slices.Contains(accounts, st.account) {
			accounts = append(accounts, st.account)
		}
	}
	return accounts
}

var whys = map[string]string{
	GlobalAccount: "Today's stores, which stay where they are, the hub's own users, and each kind of program until the stack's setting names it. " +
		"Programs create consumers beside these stores, so what keeps one store's deliveries out of another is the server's refusal, not this account.",
	ClientsAccount:    "Every program that has changed over and has no account of its own. It holds no JetStream, so each of its requests reaches a store only through a crossing it imports.",
	SessionAccount:    "Every session, and nobody else. It holds no JetStream and imports no service, so a session reaches no store, and hears and answers no call between the services.",
	ClickHouseAccount: "ClickHouse's reader alone: it subscribes every reply inbox, which in a shared account would receive every other client's replies, and it imports only its two durables' reads.",
	RoleAccount:       "The role service's storage identity alone, the only account the role service's protected families cross from, so no other identity writes them.",
	FanoutAccount:     "Fan-out alone, the only account fan-out's protected families cross from, so no other identity writes them.",
	CatchupStoreAccount: "Catch-up's storage identity alone, the only account the visibility record crosses from, " +
		"since any requester beside it could aim an answer at that subject.",
	IntakeAccount: "The intake receiver alone, the only account its deliveries and bodies cross from: a forged delivery or body " +
		"would skip the receiver's webhook verification, so no other identity reaches its stores.",
	BrokerWakeAccount:     "The broker's wake publisher alone, so no other identity can publish its wake lane. It has no JetStream and imports only that lane.",
	TopologyAccount:       "The deploy job that makes the stores alone, the only account a store's create or update crosses into, so no serving program makes or changes one.",
	MailboxesAccount:      "The mailbox stream alone, so no consumer creator of another store can aim a delivery at a subject it captures.",
	RoleLeasesAccount:     "The role service's leases alone, which decide each role's holder and epoch, so no other store's consumer creator reaches them.",
	RoleSuccessionAccount: "The role service's succession records alone, apart from its leases, so a consumer creator of one reaches no subject of the other.",
	StoreAccount:          "Every other new store, where no ordinary principal creates a consumer.",
}

func readerWhy(storeAccount string) string {
	return fmt.Sprintf("The diagnostic readers of %s's streams, which import only that account's read requests, so a reader reaches no other account's streams.", storeAccount)
}

// Declared is step's declaration with in: StepNone's is the empty layout, whatever in holds. An
// unknown step, an edge machine id whose inbox prefix is no one subject token, a malformed input
// row and a layout its own check refuses (validate) are refused, naming what is wrong.
func Declared(step Step, in Inputs) (Layout, error) {
	switch step {
	case StepNone:
		return Layout{}, nil
	case StepSession:
	default:
		return Layout{}, fmt.Errorf("natslayout: %q is no layout step", step)
	}
	if err := checkInputs(in); err != nil {
		return Layout{}, err
	}
	l, err := declare(step, in)
	if err != nil {
		return Layout{}, err
	}
	if err := validate(l); err != nil {
		return Layout{}, err
	}
	return l, nil
}

func declare(step Step, in Inputs) (Layout, error) {
	table := stores()
	holders := map[string]string{}
	for _, st := range table {
		holders[st.stream] = st.account
	}
	holder := func(stream string) string { return holders[stream] }
	storeAccounts := storeAccountNames()

	var b builder
	for _, account := range storeAccounts {
		var streams []string
		for _, st := range table {
			if st.account == account {
				streams = append(streams, st.stream)
			}
		}
		b.add(Account{Name: account, Why: whys[account], JetStream: &JetStream{Streams: streams}})
	}
	for _, account := range []string{
		ClientsAccount, SessionAccount, ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, IntakeAccount, BrokerWakeAccount, TopologyAccount,
	} {
		b.add(Account{Name: account, Why: whys[account]})
	}
	for _, account := range storeAccounts {
		b.add(Account{Name: ReaderAccount(account), Why: readerWhy(account)})
	}

	info := jsAPI + "INFO"
	for _, account := range []string{ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, IntakeAccount} {
		b.service(GlobalAccount, account, info, readResponse)
	}

	fanoutStream := kvStream + native.FanoutBucket
	readiness := jsAPI + "DIRECT.GET." + fanoutStream + "." + kvKeys + native.FanoutBucket + "." + bus.FanoutReadinessKey
	contextStream := kvStream + native.ContextRecordsBucket
	deliveries, bodies, routes := intakeStores()

	for _, subject := range []string{info, jsAPI + "STREAM.NAMES", jsAPI + "STREAM.LIST"} {
		b.service(GlobalAccount, ClientsAccount, subject, readResponse)
	}
	for _, st := range table {
		if st.clients != noCalls {
			b.service(st.account, ClientsAccount, jsFlow+st.stream+".>", Response{})
		}
		for _, call := range clientsStreamCalls(st) {
			b.service(st.account, ClientsAccount, call.subject, call.response)
		}
	}
	b.service(holder(fanoutStream), ClientsAccount, readiness, singleResponse)
	for _, read := range natsgrant.DispatchControlReads() {
		b.service(holder(topology.ControlStream), ClientsAccount, read, Response{})
	}
	for _, family := range clientsFamilies() {
		b.service(holder(bus.Stream), ClientsAccount, family, Response{})
	}
	for _, ci := range []struct{ stream, subjects string }{
		{topology.CIEventsStream, topology.CIEventsSubjects},
		{topology.CICopiesStream, topology.CICopiesSubjects},
		{topology.CIReceiptsStream, topology.CIReceiptsSubjects},
	} {
		b.service(holder(ci.stream), ClientsAccount, ci.subjects, Response{})
	}
	for _, advisory := range natsgrant.CICopyAdvisories() {
		b.stream(holder(topology.CICopiesStream), ClientsAccount, advisory)
	}
	for _, bucket := range clientsKeyWrites() {
		b.service(holder(kvStream+bucket), ClientsAccount, kvKeys+bucket+".>", Response{})
	}

	roots := []string{strings.TrimSuffix(nats.InboxPrefix, "."), natsgrant.ReplyRoot}
	for _, machine := range in.EdgeMachines {
		roots = append(roots, natsgrant.EdgeInboxPrefix(machine))
	}
	for _, root := range roots {
		b.stream(GlobalAccount, ClientsAccount, root+"."+AccountWord(GlobalAccount)+".>")
	}
	for _, account := range storeAccounts {
		b.stream(account, ClientsAccount, natsgrant.ListenerAccountReplyPattern(AccountWord(account)))
	}
	b.stream(GlobalAccount, ClientsAccount, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+">")

	for _, crossing := range sessionCrossings() {
		b.stream(crossing.from, crossing.to, crossing.subject)
	}
	for _, subject := range SessionServices() {
		b.service(SessionAccount, ClientsAccount, subject, Response{})
	}

	for _, f := range writerFamilies() {
		b.service(holder(f.stream), f.account, f.subject, Response{})
	}

	for _, call := range natsgrant.IntakeReceiver().Publish {
		tokens := strings.Split(call, ".")
		switch {
		case call == bus.IntakeDeliverySubjects+".>":
			for _, route := range routes {
				b.service(holder(deliveries), IntakeAccount, route, Response{})
			}
		case strings.HasPrefix(call, objSubjects+strings.TrimPrefix(bodies, objStream)+"."), slices.Contains(tokens, bodies):
			b.service(holder(bodies), IntakeAccount, call, Response{})
		case slices.Contains(tokens, deliveries):
			b.service(holder(deliveries), IntakeAccount, call, Response{})
		default:
			b.fail(fmt.Errorf("natslayout: the intake receiver's grant allows %s, which names neither of its stores", call))
		}
	}

	for _, call := range natsgrant.Topology().Publish {
		if call == info {
			b.service(GlobalAccount, TopologyAccount, info, readResponse)
			continue
		}
		if call == natsgrant.PrivacyAnswerSubject {
			b.service(holder(kvStream+natsgrant.PrivacyAnswerBucket), TopologyAccount, kvKeys+natsgrant.PrivacyAnswerBucket+".*", Response{})
			continue
		}
		stream, _ := jsNames(call)
		if holder(stream) == "" {
			b.fail(fmt.Errorf("natslayout: the deploy job's grant allows %s, which names no declared store", call))
			continue
		}
		b.service(holder(stream), TopologyAccount, call, Response{})
	}

	for _, durable := range []struct{ stream, name string }{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, topology.ClickHouseCIDurable}} {
		consumer := durable.stream + "." + durable.name
		b.service(holder(durable.stream), ClickHouseAccount, jsAPI+"CONSUMER.INFO."+consumer, Response{})
		b.service(holder(durable.stream), ClickHouseAccount, jsAPI+"CONSUMER.MSG.NEXT."+consumer, streamedResponse)
		b.service(holder(durable.stream), ClickHouseAccount, jsAck+consumer+".>", Response{})
	}

	for _, stream := range fanoutReaderStreams() {
		b.service(holder(stream), FanoutAccount, jsAPI+"STREAM.INFO."+stream, Response{})
	}
	for _, reader := range in.FanoutReaders {
		consumer := reader.Stream + "." + reader.Durable
		b.service(holder(reader.Stream), FanoutAccount, jsAPI+"CONSUMER.RESET."+consumer, Response{})
		b.service(holder(reader.Stream), FanoutAccount, jsAPI+"CONSUMER.INFO."+consumer, Response{})
		b.service(holder(reader.Stream), FanoutAccount, jsAPI+"CONSUMER.MSG.NEXT."+consumer, streamedResponse)
	}
	liveness := kvStream + topology.FanoutLivenessBucket
	b.service(holder(liveness), FanoutAccount, jsAPI+"STREAM.MSG.GET."+liveness, Response{})
	b.service(holder(fanoutStream), FanoutAccount, jsAPI+"DIRECT.GET."+fanoutStream, streamedResponse)
	b.service(holder(native.MailboxStream), FanoutAccount, jsAPI+"STREAM.MSG.DELETE."+native.MailboxStream, Response{})
	b.service(holder(bus.Stream), FanoutAccount, contracts.LegionWakeSubject("*"), Response{})
	b.service(holder(bus.Stream), FanoutAccount, bus.PrivateLegionWakeSubjects(), Response{})

	b.service(holder(native.MailboxStream), RoleAccount, jsAPI+"STREAM.MSG.DELETE."+native.MailboxStream, Response{})
	b.service(holder(fanoutStream), RoleAccount, readiness, singleResponse)

	targets := catchupTargets()
	for _, c := range in.CatchupStorageCalls {
		b.service(holder(targets[c.Target].stream), CatchupStoreAccount, c.Call, catchupResponse(c))
	}

	for _, account := range storeAccounts {
		reads := natsgrant.JSRead().Publish
		if account == GlobalAccount {
			reads = append(reads, natsgrant.StepDown().Publish...)
		}
		for _, read := range reads {
			b.service(account, ReaderAccount(account), read, readResponse)
		}
	}
	for _, service := range in.ContextSourceServices {
		b.serviceAs(holder(contextStream), holder(bus.Stream), service.Subject, service.alias(), service.Response)
	}
	for _, source := range in.ContextSourceStreams {
		b.stream(holder(contextStream), holder(bus.Stream), source.Subject)
	}
	if b.err != nil {
		return Layout{}, b.err
	}
	return Layout{
		Step:                  step,
		CalloutAccount:        GlobalAccount,
		Accounts:              b.accounts,
		Placements:            placements(storeAccounts),
		Disjoint:              flowControlPair(in.ContextSourceServices),
		ContextSourceServices: slices.Clone(in.ContextSourceServices),
		ContextSourceStreams:  slices.Clone(in.ContextSourceStreams),
		FanoutReaders:         slices.Clone(in.FanoutReaders),
	}, nil
}

type crossing struct{ from, to, subject string }

func sessionCrossings() []crossing {
	var crossings []crossing
	for _, services := range []string{GlobalAccount, ClientsAccount} {
		crossings = append(crossings,
			crossing{SessionAccount, services, bus.SessionReplies("*")},
			crossing{SessionAccount, services, contracts.AgentStreamFramesSubject("*")},
			crossing{services, SessionAccount, bus.DeliverSubject("*")},
			crossing{services, SessionAccount, contracts.AgentStreamControlSubject("*")},
		)
	}
	for _, call := range SessionCallSubjects() {
		crossings = append(crossings, crossing{SessionAccount, ClientsAccount, call})
	}
	return append(crossings, crossing{MailboxesAccount, SessionAccount, LiveSubjects})
}

// SessionServices are the subjects on which a session hears CLIENTS on the native path: its live
// subjects, and the addresses of its answers from the read service and the role service. The
// sessions' account offers each as a service, whose subject is a pattern. An answer of the server
// that a client of CLIENTS aims at a session then stays in CLIENTS. A stream would carry it to a
// session on another server, since a server passes an answer on as a plain message.
func SessionServices() []string {
	return []string{
		LiveSubjects,
		native.SessionInboxPrefix + "*.*." + native.CatchupReplyToken + ".>",
		native.SessionInboxPrefix + "*.*." + native.RoleReplyToken + ".>",
	}
}

// LiveSubjects are the live subjects of every session on the native path: a mailbox's store
// republishes each stored message on its session's, and the role service sends a role's there.
const LiveSubjects = native.SessionLivePrefix + "*.*"

// SessionCallSubjects are the subjects on which a session asks the read service and the role
// service.
func SessionCallSubjects() []string {
	return []string{bus.CatchupSessionSubjects, native.RoleServicePrefix + "*.session.>"}
}

type call struct {
	subject  string
	response Response
}

func clientsStreamCalls(st store) []call {
	if st.clients != readCalls && st.clients != readerCalls {
		return nil
	}
	stream := st.stream
	calls := []call{
		{jsAPI + "STREAM.INFO." + stream, Response{}},
		{jsAPI + "STREAM.MSG.GET." + stream, Response{}},
		{jsAPI + "DIRECT.GET." + stream + ".>", Response{}},
	}
	if st.clients == readerCalls {
		calls = append(calls, call{jsAPI + "CONSUMER.CREATE." + stream + ".>", Response{}})
	}
	calls = append(calls,
		call{jsAPI + "CONSUMER.INFO." + stream + ".*", Response{}},
		call{jsAPI + "CONSUMER.DELETE." + stream + ".*", Response{}},
		call{jsAPI + "CONSUMER.MSG.NEXT." + stream + ".*", streamedResponse},
		call{jsAPI + "CONSUMER.LIST." + stream, Response{}},
		call{jsAPI + "CONSUMER.NAMES." + stream, Response{}},
		call{jsAck + stream + ".>", Response{}},
	)
	if stream == bus.Stream {
		calls = append(calls,
			call{jsAPI + "CONSUMER.PAUSE." + stream + ".*", Response{}},
			call{jsAPI + "CONSUMER.RESET." + stream + ".*", Response{}},
		)
	}
	if stream == kvStream+bus.InterestBucket || stream == kvStream+bus.KnownSessionBucket || stream == kvStream+bus.MergeStateBucket {
		calls = append(calls, call{jsAPI + "STREAM.PURGE." + stream, Response{}})
	}
	return calls
}

// SharedWakeCrossing is the pattern under which the shared wake (bus.LegionWakeTopic) crosses. An
// answer of the server that a client aims at a subject another account imports by its exact name is
// stored, and one aimed at a pattern is not. Every subject this pattern holds is the notification
// stream's alone, and no protected family has one.
const SharedWakeCrossing = contracts.LegionNoticeTopicPrefix + "*"

func clientsFamilies() []string {
	var families []string
	for _, subject := range bus.StreamCarriedSubjects() {
		switch subject {
		case bus.KeptTopicPrefix + ">":
			families = append(families, bus.KeptRoleSubjectPrefix+">", bus.KeptRoleForPrefix+">", bus.KeptCursorPrefix+">", bus.KeptExpiredSubjectPrefix+">")
		case contracts.LegionNoticeTopicPrefix + ">":
			families = append(families,
				SharedWakeCrossing,
				contracts.LegionWakeSubject("*"),
				contracts.LegionStateSubject("*"),
				listenerwire.LegionHandoffSubject("*", ">"),
				contracts.LegionNoticeTopicPrefix+"*"+contracts.ControllerNoticeSuffix,
				bus.LegionReportSubject("*"),
				contracts.LegionWorkerSubject("*"),
			)
		default:
			families = append(families, subject)
		}
	}
	return families
}

type writerFamily struct{ account, stream, subject string }

func writerFamilies() []writerFamily {
	return []writerFamily{
		{BrokerWakeAccount, bus.Stream, native.BrokerWakePrefix + "*"},
		{FanoutAccount, native.MailboxStream, native.SessionMailboxPrefix + ">"},
		{FanoutAccount, native.MailboxStream, native.MailboxFencePrefix + ">"},
		{FanoutAccount, bus.Stream, bus.FanoutTopicPrefix + ">"},
		{FanoutAccount, bus.Stream, bus.AuthorityTopicPrefix + ">"},
		{FanoutAccount, bus.Stream, native.RetirePrefix + ">"},
		{RoleAccount, native.MailboxStream, native.RoleMailboxPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptSessionPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptDaemonPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptExpiredSubjectPrefix + ">"},
		{RoleAccount, bus.Stream, bus.RoleDeadLetterSubjects},
	}
}

func clientsKeyWrites() []string {
	return append(bus.ListenerBuckets(), bus.ListenerStateBucket, bus.LastSeenBucket, bus.RefusalsBucket, bus.WebhookRedeliveryBucket, bus.PrivateProjectsBucket, natsgrant.PrivacyAnswerBucket, waitingItemsBucket, consumernames.SessionBucket, bus.ConsumerRepairsBucket)
}

func flowControlPair(services []ContextService) []DisjointPair {
	stream := kvStream + native.ContextRecordsBucket
	firstForm := jsFlow + stream + ".*.*"
	secondForm := jsFlow + "_.*." + stream + ".*.*"
	covering := func(form string) int {
		return slices.IndexFunc(services, func(s ContextService) bool { return bus.SubjectContains(s.Local, form) })
	}
	first, second := covering(firstForm), covering(secondForm)
	if first < 0 || second < 0 || first == second {
		return nil
	}
	return []DisjointPair{{
		Account:    GlobalAccount,
		First:      services[first].Local,
		Second:     services[second].Local,
		FirstForm:  firstForm,
		SecondForm: secondForm,
		ClientDeny: natsgrant.FlowControlDenyForms(),
	}}
}

func placements(storeAccounts []string) []Placement {
	place := func(kind, user, account string) Placement {
		return Placement{Occupant: Occupant{Kind: kind, User: user}, Account: account}
	}
	always := func(kind, user, account string) Placement {
		return Placement{Occupant: Occupant{Kind: kind, User: user}, Account: account, Always: true}
	}
	p := []Placement{
		always(KindStatic, "", GlobalAccount),
		always(natsgrant.KindOperator, natscred.HoldCensusUser, SystemAccount),
	}
	for _, account := range storeAccounts {
		p = append(p, always(natsgrant.KindOperator, OperatorUser(account), account))
	}
	for _, account := range storeAccounts {
		reader := place(natsgrant.KindJSRead, ReaderUser(account), ReaderAccount(account))
		reader.Always = account != GlobalAccount
		p = append(p, reader)
	}
	p = append(p,
		place(natsgrant.KindStepDown, natscred.StepDownUser, ReaderAccount(GlobalAccount)),
		place(KindSession, "", SessionAccount),
		place(natsgrant.KindClickHouse, natscred.ClickHouseUser, ClickHouseAccount),
		place(natsgrant.KindCatchupStore, natscred.ServiceUser, CatchupStoreAccount),
		place(natsgrant.KindFanout, natscred.ServiceUser, FanoutAccount),
		place(natsgrant.KindIntakeReceiver, natscred.ServiceUser, IntakeAccount),
		place(natsgrant.KindBrokerWake, natscred.ServiceUser, BrokerWakeAccount),
		place(natsgrant.KindTopology, natscred.ServiceUser, TopologyAccount),
		place(natsgrant.KindAuditDrill, natscred.AuditDrillUser, ClientsAccount),
		place(natsgrant.KindAuditDrillControl, natscred.AuditDrillControlUser, ClientsAccount),
		place(natsgrant.KindCaptureRead, natscred.CaptureReadUser, ClientsAccount),
	)
	for _, kind := range []string{
		natsgrant.KindOperator, natsgrant.KindDispatch, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener,
		natsgrant.KindDaemon, natsgrant.KindCatchupAnswer, natsgrant.KindMeasure, natsgrant.KindProofFrontier, natsgrant.KindOSSVFind,
		natsgrant.KindOSSVFindConsumers, natsgrant.KindProbe, natsgrant.KindConsumerAge, natsgrant.KindConsumerDrill, natsgrant.KindAuditRead,
	} {
		p = append(p, place(kind, natscred.ServiceUser, ClientsAccount))
	}
	return p
}

type builder struct {
	accounts []Account
	err      error
}

func (b *builder) add(a Account) { b.accounts = append(b.accounts, a) }

func (b *builder) at(name string) *Account {
	if i := slices.IndexFunc(b.accounts, func(a Account) bool { return a.Name == name }); i >= 0 {
		return &b.accounts[i]
	}
	return nil
}

func (b *builder) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

func (b *builder) service(from, to, subject string, response Response) {
	b.serviceAs(from, to, subject, "", response)
}

func (b *builder) serviceAs(from, to, subject, alias string, response Response) {
	exporter, importer := b.at(from), b.at(to)
	if exporter == nil || importer == nil {
		b.fail(fmt.Errorf("natslayout: the service %s crosses from %q to %q, and the step declares no such account", subject, from, to))
		return
	}
	if i := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == subject }); i >= 0 {
		export := &exporter.ServiceExports[i]
		if export.Response != response {
			b.fail(fmt.Errorf("natslayout: %s exports %s with two responses", from, subject))
			return
		}
		if !slices.Contains(export.To, to) {
			export.To = append(export.To, to)
		}
	} else {
		exporter.ServiceExports = append(exporter.ServiceExports, ServiceExport{Subject: subject, To: []string{to}, Response: response})
	}
	importer.ServiceImports = append(importer.ServiceImports, ServiceImport{Subject: subject, From: from, Alias: alias})
}

func (b *builder) stream(from, to, subject string) {
	exporter, importer := b.at(from), b.at(to)
	if exporter == nil || importer == nil {
		b.fail(fmt.Errorf("natslayout: the stream %s crosses from %q to %q, and the step declares no such account", subject, from, to))
		return
	}
	if i := slices.IndexFunc(exporter.StreamExports, func(e StreamExport) bool { return e.Subject == subject }); i >= 0 {
		if !slices.Contains(exporter.StreamExports[i].To, to) {
			exporter.StreamExports[i].To = append(exporter.StreamExports[i].To, to)
		}
	} else {
		exporter.StreamExports = append(exporter.StreamExports, StreamExport{Subject: subject, To: []string{to}})
	}
	importer.StreamImports = append(importer.StreamImports, StreamImport{Subject: subject, From: from, Local: SameName()})
}

// EdgeMachineError is CheckEdgeMachines' refusal of the edge machine id ID, the one at Index of the
// ids it checked, and Err why.
type EdgeMachineError struct {
	Index int
	ID    string
	Err   error
}

func (e *EdgeMachineError) Error() string {
	return fmt.Sprintf("natslayout: the edge machine id %q %v", e.ID, e.Err)
}

func (e *EdgeMachineError) Unwrap() error { return e.Err }

// CheckEdgeMachines refuses the first of ids that the edge refuses, since its inbox prefix would be
// no one subject token or could spell another machine's, or that is named twice, at its second
// mention. Its error is an *EdgeMachineError.
func CheckEdgeMachines(ids []string) error {
	for i, id := range ids {
		if !natsgrant.MachineIDToken(id) {
			return &EdgeMachineError{Index: i, ID: id, Err: errors.New("is empty or holds a wildcard, a space or a control character, so its inbox prefix is no one subject token")}
		}
		if err := bus.CheckListenerMachineID(id); err != nil {
			return &EdgeMachineError{Index: i, ID: id, Err: err}
		}
		if slices.Contains(ids[:i], id) {
			return &EdgeMachineError{Index: i, ID: id, Err: errors.New("is named twice")}
		}
	}
	return nil
}

func checkInputs(in Inputs) error {
	if err := CheckEdgeMachines(in.EdgeMachines); err != nil {
		return err
	}
	for _, service := range in.ContextSourceServices {
		if err := checkContextService(service); err != nil {
			return err
		}
	}
	for _, source := range in.ContextSourceStreams {
		if err := checkContextStream(source); err != nil {
			return err
		}
	}
	streams := fanoutReaderStreams()
	for _, reader := range in.FanoutReaders {
		if !slices.Contains(streams, reader.Stream) {
			return fmt.Errorf("natslayout: fan-out's reader %q reads %q, which is neither the presence nor the position bucket's stream", reader.Durable, reader.Stream)
		}
		if err := checkReader(reader); err != nil {
			return err
		}
	}
	return checkCatchupStorage(in)
}

func checkContextService(s ContextService) error {
	switch {
	case s.Subject == "":
		return errors.New("natslayout: a context-source service row names no subject")
	case s.Local == "":
		return fmt.Errorf("natslayout: the context-source service row %s names no local subject", s.Subject)
	case s.Response.Type != topology.ResponseSingleton && s.Response.Type != topology.ResponseStream:
		return fmt.Errorf("natslayout: the context-source service row %s names no response type", s.Subject)
	}
	if alias := s.alias(); alias != "" && slices.ContainsFunc(strings.Split(alias, "."), func(token string) bool { return !natsgrant.SessionToken(token) }) {
		return fmt.Errorf("natslayout: the context-source service row %s takes the alias %q, which holds a token that is no one subject token", s.Subject, alias)
	}
	return nil
}

func (s ContextService) alias() string {
	if s.Local == s.Subject {
		return ""
	}
	return s.Local
}

func checkContextStream(s ContextStream) error {
	if s.Subject == "" {
		return errors.New("natslayout: a context-source stream row names no subject")
	}
	return nil
}

func fanoutReaderStreams() []string {
	return []string{kvStream + native.PresenceBucket, kvStream + native.PositionsBucket}
}

func checkReader(r Reader) error {
	if !natsgrant.SessionToken(r.Durable) {
		return fmt.Errorf("natslayout: fan-out's reader of %s names the durable %q, which is no one subject token", r.Stream, r.Durable)
	}
	return nil
}

func validate(l Layout) error {
	accounts := map[string]Account{}
	held := map[string]string{}
	for _, a := range l.Accounts {
		switch {
		case a.Name == "":
			return fmt.Errorf("natslayout: %s declares an account with no name", l.Step)
		case a.Name == SystemAccount:
			return fmt.Errorf("natslayout: %s declares the account %s, which no accounts block declares", l.Step, a.Name)
		case strings.TrimSpace(a.Why) == "":
			return fmt.Errorf("natslayout: %s's account %s says nothing of why it stands apart", l.Step, a.Name)
		}
		if _, twice := accounts[a.Name]; twice {
			return fmt.Errorf("natslayout: %s declares the account %s twice", l.Step, a.Name)
		}
		accounts[a.Name] = a
		if a.JetStream != nil {
			for _, stream := range a.JetStream.Streams {
				if other, twice := held[stream]; twice {
					return fmt.Errorf("natslayout: %s holds %s in both %s and %s", l.Step, stream, other, a.Name)
				}
				held[stream] = a.Name
			}
		}
	}
	declared := func(name string) bool { _, ok := accounts[name]; return ok }
	if !declared(l.CalloutAccount) {
		return fmt.Errorf("natslayout: %s's callout account %q is no account it declares", l.Step, l.CalloutAccount)
	}
	placed := map[Occupant]bool{}
	for _, p := range l.Placements {
		if placed[p.Occupant] {
			return fmt.Errorf("natslayout: %s places %s/%s twice", l.Step, p.Kind, p.User)
		}
		placed[p.Occupant] = true
		if !declared(p.Account) && p.Account != SystemAccount {
			return fmt.Errorf("natslayout: %s places %s/%s in %s, an account it does not declare", l.Step, p.Kind, p.User, p.Account)
		}
	}
	destinations := func(account, kind, subject string, to []string) error {
		if len(to) == 0 {
			return fmt.Errorf("natslayout: %s's %s export %s names no account it reaches, which the server would read as every account", account, kind, subject)
		}
		for _, name := range to {
			if !declared(name) || name == account {
				return fmt.Errorf("natslayout: %s's %s export %s reaches %s, which is no other account %s declares", account, kind, subject, name, l.Step)
			}
		}
		return nil
	}
	for _, a := range l.Accounts {
		for _, e := range a.ServiceExports {
			if err := destinations(a.Name, "service", e.Subject, e.To); err != nil {
				return err
			}
			if e.Response.Threshold != 0 && e.Response.Type == 0 {
				return fmt.Errorf("natslayout: %s's service export %s has a response threshold and no response type", a.Name, e.Subject)
			}
		}
		for _, e := range a.StreamExports {
			if err := destinations(a.Name, "stream", e.Subject, e.To); err != nil {
				return err
			}
		}
	}
	for _, a := range l.Accounts {
		for _, i := range a.ServiceImports {
			if !slices.ContainsFunc(accounts[i.From].ServiceExports, func(e ServiceExport) bool { return e.Subject == i.Subject && slices.Contains(e.To, a.Name) }) {
				return fmt.Errorf("natslayout: %s imports the service %s from %q, which does not export it to %s", a.Name, i.Subject, i.From, a.Name)
			}
		}
		for _, i := range a.StreamImports {
			if !slices.ContainsFunc(accounts[i.From].StreamExports, func(e StreamExport) bool { return e.Subject == i.Subject && slices.Contains(e.To, a.Name) }) {
				return fmt.Errorf("natslayout: %s imports the stream %s from %q, which does not export it to %s", a.Name, i.Subject, i.From, a.Name)
			}
		}
	}
	for _, d := range l.Disjoint {
		if !declared(d.Account) {
			return fmt.Errorf("natslayout: %s lists a disjoint pair in %s, an account it does not declare", l.Step, d.Account)
		}
	}
	return nil
}

// TopologyInputs are the declaration's inputs from topology's own table and context-source rows,
// for the edge machines edgeMachines (topologyInputs): the one converter of those rows, which
// infra/core's Render takes.
func TopologyInputs(edgeMachines []string) (Inputs, error) {
	return topologyInputs(topology.Declared(), topology.ContextSourceCrossing(), edgeMachines)
}

func topologyInputs(stores []topology.Store, rows topology.ContextSourceRows, edgeMachines []string) (Inputs, error) {
	in := Inputs{EdgeMachines: slices.Clone(edgeMachines)}
	for _, row := range rows.Services {
		service := ContextService{Subject: row.Subject, Local: row.Local, Response: Response{Type: row.Response}}
		if err := checkContextService(service); err != nil {
			return Inputs{}, err
		}
		if slices.ContainsFunc(in.ContextSourceServices, func(s ContextService) bool { return s.Subject == service.Subject }) {
			return Inputs{}, fmt.Errorf("natslayout: two context-source service rows name %s", service.Subject)
		}
		in.ContextSourceServices = append(in.ContextSourceServices, service)
	}
	for _, row := range rows.Streams {
		source := ContextStream{Subject: row.Subject}
		if err := checkContextStream(source); err != nil {
			return Inputs{}, err
		}
		in.ContextSourceStreams = append(in.ContextSourceStreams, source)
	}
	streams := fanoutReaderStreams()
	for _, s := range stores {
		if !slices.Contains(streams, s.Name()) {
			continue
		}
		for _, consumer := range s.Consumers {
			reader := Reader{Stream: s.Name(), Durable: consumer.Config.Durable}
			if err := checkReader(reader); err != nil {
				return Inputs{}, err
			}
			in.FanoutReaders = append(in.FanoutReaders, reader)
		}
	}
	return in, nil
}
