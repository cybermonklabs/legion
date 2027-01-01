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
	jsSubjects  = "$JS."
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
	prefix:   natsgrant.EdgeInboxPrefix(""),
	importer: ClientsAccount,
	crossings: []perStackCrossing{
		{StepFirstHold, JetStreamAccount, ".>"},
		{StepContainment, JetStreamAccount, ".notifications.>"},
		{StepContainment, LegacyAccount, ".legacy.>"},
		{StepContainment, RoleClaimsAccount, ".roleclaims.>"},
		{StepContainment, CIStateAccount, ".cistate.>"},
	},
}}

type clientCalls int

const (
	noCalls clientCalls = iota
	flowReplies
	todaysCalls
)

type store struct {
	stream      string
	containment string
	clients     clientCalls
}

func stores() []store {
	rows := []store{
		{bus.Stream, JetStreamAccount, todaysCalls},
		{natsgrant.HoldBarrierStream, JetStreamAccount, flowReplies},
		{native.MailboxStream, MailboxesAccount, flowReplies},
		{native.RoleMailboxStream, MailboxesAccount, noCalls},
	}
	bucket := func(name, account string, clients clientCalls) {
		rows = append(rows, store{kvStream + name, account, clients})
	}
	bucket(bus.InterestBucket, LegacyAccount, todaysCalls)
	bucket(bus.SessionBucket, LegacyAccount, todaysCalls)
	bucket(bus.KnownSessionBucket, LegacyAccount, todaysCalls)
	bucket(bus.LegionAgentBucket, LegacyAccount, todaysCalls)
	bucket(bus.DPoPProofBucket, LegacyAccount, todaysCalls)
	bucket(bus.RoleClaimBucket, RoleClaimsAccount, todaysCalls)
	bucket(bus.CIStateBucket, CIStateAccount, todaysCalls)
	bucket(bus.MergeStateBucket, CIStateAccount, todaysCalls)
	bucket(bus.PrivateProjectsBucket, CIStateAccount, todaysCalls)
	bucket(bus.RoleLeasesBucket, RoleLeasesAccount, flowReplies)
	bucket(bus.RoleSuccessionBucket, RoleSuccessionAccount, flowReplies)
	bucket(bus.RoleGroupsBucket, StoreAccount, noCalls)
	bucket(bus.RoleOutcomesBucket, StoreAccount, noCalls)
	bucket(native.PresenceBucket, PresenceAccount, flowReplies)
	bucket(bus.WebhookRedeliveryBucket, RedeliveryAccount, todaysCalls)
	bucket(bus.LastSeenBucket, StoreAccount, todaysCalls)
	bucket(bus.RefusalsBucket, StoreAccount, todaysCalls)
	bucket(consumernames.SessionBucket, StoreAccount, todaysCalls)
	bucket(bus.ConsumerRepairsBucket, StoreAccount, todaysCalls)
	bucket(topology.WebhookHandledBucket, StoreAccount, noCalls)
	rows = append(rows, store{topology.ControlStream, StoreAccount, noCalls})
	bucket(native.TransfersBucket, StoreAccount, noCalls)
	bucket(native.FanoutBucket, StoreAccount, flowReplies)
	bucket(topology.FanoutLivenessBucket, StoreAccount, flowReplies)
	bucket(native.ContextRecordsBucket, StoreAccount, noCalls)
	rows = append(rows, store{topology.MarkedExpiryStream, StoreAccount, noCalls})
	rows = append(rows, store{topology.ControllerFeedReceiptsStream, StoreAccount, noCalls})
	deliveries, bodies, _ := intakeStores()
	rows = append(rows, store{deliveries, StoreAccount, noCalls}, store{bodies, StoreAccount, noCalls})
	for _, stream := range catchupStores() {
		rows = append(rows, store{stream, StoreAccount, noCalls})
	}
	for _, declared := range topology.Declared() {
		name := declared.Name()
		if !slices.ContainsFunc(rows, func(st store) bool { return st.stream == name }) {
			rows = append(rows, store{name, StoreAccount, todaysCalls})
		}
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

func (st store) holderAt(step Step) string {
	if step == StepFirstHold {
		return JetStreamAccount
	}
	return st.containment
}

func storeAccountsOf(step Step) []string {
	if step != StepFirstHold && step != StepContainment {
		return nil
	}
	var accounts []string
	for _, st := range stores() {
		if account := st.holderAt(step); !slices.Contains(accounts, account) {
			accounts = append(accounts, account)
		}
	}
	return accounts
}

var whys = map[string]string{
	ClientsAccount:    "The callout account: every static user and every admitted kind the step places nowhere else. It holds no JetStream, so each of its requests reaches a store only through a crossing it imports.",
	ClickHouseAccount: "ClickHouse's reader alone: it subscribes every reply inbox, which in a shared account would receive every other client's replies, and it imports only its two durables' reads.",
	RoleAccount:       "The role service's storage identity alone, the only account the role service's protected families cross from, so no other identity writes them.",
	FanoutAccount:     "Fan-out alone, the only account fan-out's protected families cross from, so no other identity writes them.",
	CatchupStoreAccount: "Catch-up's storage identity alone, the only account the session records' keys, the session lists and catch-up's dead letters cross from, " +
		"since any requester beside it could aim an answer at one of those subjects.",
	ServingAccount: "Catch-up's answering and census identities, which write no protected family: they stand apart from catch-up's storage " +
		"and from CLIENTS, and serve catch-up's session calls from CLIENTS.",
	IntakeAccount: "The intake receiver alone, the only account its deliveries and bodies cross from: a forged delivery or body " +
		"would skip the receiver's webhook verification, so no other identity reaches its stores.",
	MoveToolAccount: "The tool that moves a session between message paths alone, the only account the records of moves cross from: " +
		"a record says which path serves its session, so no other identity writes one.",
	BrokerWakeAccount:     "The broker's wake publisher alone, so no other identity can publish its wake lane. It has no JetStream and imports only that lane.",
	MailboxesAccount:      "The session and role mailbox streams alone, so no consumer creator of another store can aim a delivery at a subject they capture.",
	LegacyAccount:         "The interest, session, known-session, Legion agent and spent-proof buckets, whose consumer creators, the listeners, write every family they capture.",
	RoleClaimsAccount:     "The role claims alone, which decide each role's holder, so no consumer creator of another store reaches a subject they capture.",
	CIStateAccount:        "The CI state, merge-state and private-projects buckets, apart from the listeners' session stores, so a consumer created on a session store reaches no subject of them.",
	RoleLeasesAccount:     "The role service's leases alone, which decide each role's holder and epoch, so no other store's consumer creator reaches them.",
	RoleSuccessionAccount: "The role service's succession records alone, apart from its leases, so a consumer creator of one reaches no subject of the other.",
	PresenceAccount:       "The sessions' presence alone, which the listeners write, which fan-out reads through its provisioned readers, and which no other store's consumer creator reaches.",
	RedeliveryAccount:     "The webhook redelivery records alone, which Dispatch writes, apart from the listeners' stores.",
	StoreAccount:          "Every other store, where no ordinary principal creates a consumer.",
}

func why(step Step, account string) string {
	switch {
	case account == JetStreamAccount && step == StepFirstHold:
		return "Every stream and bucket, out of the global account, and no client: a client here could have JetStream store an answer " +
			"on a subject a stream captures, so only the held operator's user sits here."
	case account == JetStreamAccount:
		return "Notifications: the notification stream, whose consumer creators write every family it captures, and the hold's barrier stream, " +
			"and no client, so only the held operator's user sits here."
	case strings.HasPrefix(account, readerAccountPrefix):
		return fmt.Sprintf("The diagnostic readers of %s's streams, which import only that store account's read requests, so a reader reaches no other account's streams.",
			strings.TrimPrefix(account, readerAccountPrefix))
	}
	return whys[account]
}

// Declared is step's declaration with in: StepNone's is the empty layout, whatever in holds. An
// unknown step, an edge machine id whose inbox prefix is no one subject token, a malformed input
// row and a layout its own check refuses (validate) are refused, naming what is wrong.
func Declared(step Step, in Inputs) (Layout, error) {
	switch step {
	case StepNone:
		return Layout{}, nil
	case StepFirstHold, StepContainment:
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
		holders[st.stream] = st.holderAt(step)
	}
	holder := func(stream string) string { return holders[stream] }
	storeAccounts := storeAccountsOf(step)

	var b builder
	for _, account := range storeAccounts {
		var streams []string
		for _, st := range table {
			if st.holderAt(step) == account {
				streams = append(streams, st.stream)
			}
		}
		b.add(Account{Name: account, Why: why(step, account), JetStream: &JetStream{Streams: streams}})
	}
	for _, account := range []string{ClientsAccount, ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, ServingAccount, IntakeAccount, BrokerWakeAccount, MoveToolAccount} {
		b.add(Account{Name: account, Why: why(step, account)})
	}
	if step == StepContainment {
		for _, account := range storeAccounts {
			b.add(Account{Name: ReaderAccount(account), Why: why(step, ReaderAccount(account))})
		}
	}

	info := jsAPI + "INFO"
	for _, account := range []string{ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, ServingAccount, IntakeAccount, MoveToolAccount} {
		b.service(JetStreamAccount, account, info, readResponse)
	}

	fanoutStream := kvStream + native.FanoutBucket
	readiness := jsAPI + "DIRECT.GET." + fanoutStream + "." + kvKeys + native.FanoutBucket + "." + bus.FanoutReadinessKey
	contextStream := kvStream + native.ContextRecordsBucket
	deliveries, bodies, routes := intakeStores()

	if step == StepFirstHold {
		b.service(JetStreamAccount, ClientsAccount, jsAPI+">", streamedResponse)
		b.service(JetStreamAccount, ClientsAccount, jsAck+">", Response{})
		b.service(JetStreamAccount, ClientsAccount, jsFlow+">", Response{})
	} else {
		for _, subject := range []string{info, jsAPI + "STREAM.NAMES", jsAPI + "STREAM.LIST"} {
			b.service(JetStreamAccount, ClientsAccount, subject, readResponse)
		}
		for _, st := range table {
			if st.clients != noCalls {
				b.service(holder(st.stream), ClientsAccount, jsFlow+st.stream+".>", Response{})
			}
			if st.clients == todaysCalls {
				for _, call := range clientsStreamCalls(st) {
					b.service(holder(st.stream), ClientsAccount, call.subject, call.response)
				}
			}
		}
		b.service(holder(fanoutStream), ClientsAccount, readiness, singleResponse)
		for _, read := range natsgrant.DispatchControlReads() {
			b.service(holder(topology.ControlStream), ClientsAccount, read, Response{})
		}
		for _, read := range natsgrant.KVRead(native.PresenceBucket) {
			b.service(holder(kvStream+native.PresenceBucket), ClientsAccount, read, Response{})
		}
		b.service(holder(kvStream+native.PresenceBucket), ClientsAccount, jsAPI+"DIRECT.GET."+kvStream+native.PresenceBucket, streamedResponse)
		for _, read := range natsgrant.TransferReads() {
			b.service(holder(kvStream+native.TransfersBucket), ClientsAccount, read, Response{})
		}
		marked := topology.MarkedExpiryStream + "." + topology.MarkedExpiryDurable
		b.service(holder(topology.MarkedExpiryStream), ClientsAccount, jsAPI+"CONSUMER.INFO."+marked, Response{})
		b.service(holder(topology.MarkedExpiryStream), ClientsAccount, jsAPI+"CONSUMER.MSG.NEXT."+marked, streamedResponse)
		b.service(holder(topology.MarkedExpiryStream), ClientsAccount, jsAck+marked+".>", Response{})
		b.service(holder(topology.ControllerFeedReceiptsStream), ClientsAccount, jsAPI+"STREAM.MSG.GET."+topology.ControllerFeedReceiptsStream, Response{})
	}
	b.service(holder(topology.MarkedExpiryStream), ClientsAccount, topology.MarkedExpirySubject, Response{})
	b.service(holder(topology.ControllerFeedReceiptsStream), ClientsAccount, topology.ControllerFeedReceiptSubjects, singleResponse)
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
	for _, subject := range natsgrant.WebhookHandledCalls() {
		if step == StepFirstHold && strings.HasPrefix(subject, jsAPI) {
			continue
		}
		b.service(holder(kvStream+topology.WebhookHandledBucket), ClientsAccount, subject, Response{})
	}
	for _, bucket := range clientsKeyWrites() {
		b.service(holder(kvStream+bucket), ClientsAccount, kvKeys+bucket+".>", Response{})
	}
	b.service(ServingAccount, ClientsAccount, bus.CatchupSessionSubjects, Response{Type: topology.ResponseSingleton, Threshold: CatchupSessionResponseThreshold})
	b.stream(holder(native.MailboxStream), ClientsAccount, native.SessionLivePrefix+">")

	roots := []string{strings.TrimSuffix(nats.InboxPrefix, "."), natsgrant.ReplyRoot}
	for _, machine := range in.EdgeMachines {
		roots = append(roots, natsgrant.EdgeInboxPrefix(machine))
	}
	for _, root := range roots {
		if step == StepFirstHold {
			b.stream(JetStreamAccount, ClientsAccount, root+".>")
		} else {
			b.stream(JetStreamAccount, ClientsAccount, root+"."+AccountWord(JetStreamAccount)+".>")
		}
	}
	if step == StepContainment {
		for _, account := range storeAccounts {
			b.stream(account, ClientsAccount, natsgrant.ListenerAccountReplyPattern(AccountWord(account)))
		}
	}
	if step == StepContainment {
		edgeStreams := []string{bus.Stream}
		for _, bucket := range bus.ListenerBuckets() {
			edgeStreams = append(edgeStreams, kvStream+bucket)
		}
		for _, account := range storeAccounts {
			if account == JetStreamAccount || !slices.ContainsFunc(edgeStreams, func(s string) bool { return holder(s) == account }) {
				continue
			}
			for _, machine := range in.EdgeMachines {
				b.stream(account, ClientsAccount, natsgrant.EdgeInboxPrefix(machine)+"."+AccountWord(account)+".>")
			}
		}
	}
	if step == StepContainment {
		var watched []string
		for _, bucket := range []string{bus.CIStateBucket, bus.MergeStateBucket, bus.PrivateProjectsBucket, bus.WebhookRedeliveryBucket} {
			watched = append(watched, kvStream+bucket)
		}
		for _, account := range storeAccounts {
			if account != JetStreamAccount && slices.ContainsFunc(watched, func(s string) bool { return holder(s) == account }) {
				b.stream(account, ClientsAccount, strings.TrimSuffix(nats.InboxPrefix, ".")+"."+AccountWord(account)+".>")
			}
		}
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

	for _, call := range natsgrant.SessionMove().Publish {
		stream, _ := jsNames(call)
		if keys, ok := strings.CutPrefix(call, kvKeys); ok {
			stream = kvStream + strings.TrimSuffix(keys, ".>")
		}
		b.service(holder(stream), MoveToolAccount, call, Response{})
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

	for _, entry := range natsgrant.RoleStorage().Publish {
		if stream := calledStream(entry); stream != "" {
			b.service(holder(stream), RoleAccount, entry, Response{})
		}
	}
	for _, subject := range []string{bus.RoleNoticeSubjects, bus.LegionWakeTopic, contracts.LegionWakeSubject("*"), bus.PrivateLegionWakeSubjects()} {
		b.service(holder(bus.Stream), RoleAccount, subject, Response{})
	}
	b.stream(holder(kvStream+bus.RoleLeasesBucket), RoleAccount, natsgrant.RoleStorageInbox+".>")

	targets := catchupTargets()
	for _, c := range in.CatchupStorageCalls {
		b.service(holder(targets[c.Target]), CatchupStoreAccount, c.Call, catchupResponse(c))
	}

	var disjoint []DisjointPair
	if step == StepContainment {
		for _, account := range storeAccounts {
			reads := natsgrant.JSRead().Publish
			if account == JetStreamAccount {
				reads = append(reads, natsgrant.StepDown().Publish...)
			}
			for _, read := range reads {
				b.service(account, ReaderAccount(account), read, readResponse)
			}
		}
		for _, service := range in.ContextSourceServices {
			b.serviceAs(holder(contextStream), JetStreamAccount, service.Subject, service.alias(), service.Response)
		}
		for _, source := range in.ContextSourceStreams {
			b.stream(holder(contextStream), JetStreamAccount, source.Subject)
		}
		disjoint = flowControlPair(in.ContextSourceServices)
	}
	if b.err != nil {
		return Layout{}, b.err
	}

	var moves []Move
	for _, st := range table {
		switch {
		case step == StepFirstHold:
			moves = append(moves, Move{Store: st.stream, From: SourceGlobal, To: JetStreamAccount})
		case st.containment != JetStreamAccount:
			moves = append(moves, Move{Store: st.stream, From: JetStreamAccount, To: st.containment})
		}
	}
	return Layout{
		Step:                  step,
		CalloutAccount:        ClientsAccount,
		Accounts:              b.accounts,
		Placements:            placements(step, storeAccounts),
		Moves:                 moves,
		Disjoint:              disjoint,
		ContextSourceServices: slices.Clone(in.ContextSourceServices),
		ContextSourceStreams:  slices.Clone(in.ContextSourceStreams),
		FanoutReaders:         slices.Clone(in.FanoutReaders),
	}, nil
}

type call struct {
	subject  string
	response Response
}

func clientsStreamCalls(st store) []call {
	stream := st.stream
	calls := []call{
		{jsAPI + "STREAM.INFO." + stream, Response{}},
		{jsAPI + "STREAM.MSG.GET." + stream, Response{}},
		{jsAPI + "DIRECT.GET." + stream + ".>", Response{}},
	}
	if st.containment != StoreAccount {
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
	if stream == kvStream+bus.WaitingItemsBucket {
		calls = append(calls, call{jsAPI + "STREAM.MSG.DELETE." + stream, Response{}})
	}
	return calls
}

func calledStream(entry string) string {
	if flow, ok := strings.CutPrefix(entry, jsFlow); ok {
		stream, _, _ := strings.Cut(flow, ".")
		return stream
	}
	if key, ok := strings.CutPrefix(entry, kvKeys); ok {
		bucket, _, _ := strings.Cut(key, ".")
		return kvStream + bucket
	}
	stream, _ := jsNames(entry)
	return stream
}

func clientsFamilies() []string {
	var families []string
	for _, subject := range bus.StreamCarriedSubjects() {
		switch subject {
		case bus.PrivateLegionWakeSubjects():
		case bus.KeptTopicPrefix + ">":
			families = append(families, bus.KeptRoleSubjectPrefix+">", bus.KeptRoleForPrefix+">", bus.KeptCursorPrefix+">", bus.KeptExpiredSubjectPrefix+">",
				bus.ControllerDeliveryPermits+">", bus.ControllerDeliveryDuplicates+">", bus.UnseenSessionSubject)
		case contracts.LegionNoticeTopicPrefix + ">":
			families = append(families,
				bus.LegionWakeTopic,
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
	return append(families, native.NoticePrefix+">")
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
		{RoleAccount, native.RoleMailboxStream, native.RoleMailboxPrefix + "*.*.*"},
		{RoleAccount, bus.Stream, bus.KeptDaemonPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptExpiredSubjectPrefix + ">"},
	}
}

func clientsKeyWrites() []string {
	return append(bus.ListenerBuckets(), bus.ListenerStateBucket, bus.LastSeenBucket, bus.RefusalsBucket, bus.WebhookRedeliveryBucket, bus.PrivateProjectsBucket, bus.PrivacyAnswerBucket, bus.WaitingItemsBucket, consumernames.SessionBucket, bus.ConsumerRepairsBucket, native.PresenceBucket)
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
		Account:    JetStreamAccount,
		First:      services[first].Local,
		Second:     services[second].Local,
		FirstForm:  firstForm,
		SecondForm: secondForm,
		ClientDeny: natsgrant.FlowControlDenyForms(),
	}}
}

func placements(step Step, storeAccounts []string) []Placement {
	place := func(kind, user, account string) Placement {
		return Placement{Occupant: Occupant{Kind: kind, User: user}, Account: account}
	}
	readers := ClientsAccount
	if step == StepContainment {
		readers = ReaderAccount(JetStreamAccount)
	}
	p := []Placement{
		place(natsgrant.KindClickHouse, natscred.ClickHouseUser, ClickHouseAccount),
		place(natsgrant.KindOperator, natscred.ServiceUser, ClientsAccount),
	}
	for _, account := range storeAccounts {
		p = append(p, place(natsgrant.KindOperator, OperatorUser(account), account))
	}
	p = append(p,
		place(natsgrant.KindOperator, natscred.HoldCensusUser, SystemAccount),
		place(natsgrant.KindCatchupStore, natscred.CatchupStoreUser, CatchupStoreAccount),
		place(natsgrant.KindCatchupCensus, natscred.ServiceUser, ServingAccount),
		place(natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, ServingAccount),
		place(natsgrant.KindFanout, natscred.ServiceUser, FanoutAccount),
		place(natsgrant.KindIntakeReceiver, natscred.ServiceUser, IntakeAccount),
		place(natsgrant.KindRoleStorage, natscred.RoleStorageUser, RoleAccount),
		place(natsgrant.KindSessionMove, natscred.ServiceUser, MoveToolAccount),
		place(natsgrant.KindBrokerWake, natscred.ServiceUser, BrokerWakeAccount),
		place(natsgrant.KindJSRead, natscred.ServiceUser, readers),
		place(natsgrant.KindStepDown, natscred.StepDownUser, readers),
	)
	p = append(p,
		place(natsgrant.KindAuditRead, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindAuditDrill, natscred.AuditDrillUser, ClientsAccount),
		place(natsgrant.KindAuditDrillControl, natscred.AuditDrillControlUser, ClientsAccount),
		place(natsgrant.KindConnectionCut, natscred.ConnectionCutUser, SystemAccount),
	)
	for _, kind := range []string{
		natsgrant.KindDispatch, natsgrant.KindDispatchListener, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDaemon,
		natsgrant.KindMeasure, natsgrant.KindProofFrontier, natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers,
		natsgrant.KindTopology, natsgrant.KindEdgeListener, natsgrant.KindProbe, natsgrant.KindConsumerAge,
		natsgrant.KindConsumerDrill,
	} {
		p = append(p, place(kind, natscred.ServiceUser, ClientsAccount))
	}
	return append(p, place(natsgrant.KindCaptureRead, natscred.CaptureReadUser, ClientsAccount),
		place(natsgrant.KindRoleService, natscred.RoleServiceUser, ClientsAccount),
		place(KindSession, "", ClientsAccount), place(KindStatic, "", ClientsAccount))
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
			return fmt.Errorf("natslayout: fan-out's reader %q reads %q, which is not the presence bucket's stream", reader.Durable, reader.Stream)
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
	return []string{kvStream + native.PresenceBucket}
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
		case a.Name == SourceGlobal || a.Name == SystemAccount:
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
	for _, m := range l.Moves {
		holder, ok := held[m.Store]
		switch {
		case !ok:
			return fmt.Errorf("natslayout: %s moves %s, a store it does not declare", l.Step, m.Store)
		case m.To == SourceGlobal:
			return fmt.Errorf("natslayout: %s moves %s into %s, which is only ever a move's source", l.Step, m.Store, m.To)
		case !declared(m.To):
			return fmt.Errorf("natslayout: %s moves %s into %s, an account it does not declare", l.Step, m.Store, m.To)
		case m.From == m.To:
			return fmt.Errorf("natslayout: %s moves %s from %s into %s itself", l.Step, m.Store, m.From, m.To)
		case m.To != holder:
			return fmt.Errorf("natslayout: %s moves %s into %s, but %s holds it", l.Step, m.Store, m.To, holder)
		case m.From != SourceGlobal && !declared(m.From):
			return fmt.Errorf("natslayout: %s moves %s from %s, an account it does not declare", l.Step, m.Store, m.From)
		}
	}
	for _, d := range l.Disjoint {
		if !declared(d.Account) {
			return fmt.Errorf("natslayout: %s lists a disjoint pair in %s, an account it does not declare", l.Step, d.Account)
		}
	}
	return nil
}

// TopologyInputs derives the declaration's inputs from topology's stores and context-source rows,
// catch-up's storage grant, and the edge machines whose inbox prefixes the delivery exports name.
// Each entry of the grant takes its response type from its call and its target from the stream the
// call names or, for a publish, from the stream whose capture holds it; a notification subject
// that no capture holds is added to the notification stream's. A JetStream call whose response
// type is not known, a publish that a capture holds only in part and a publish that finds no store
// of catch-up's are refused.
func TopologyInputs(edgeMachines []string) (Inputs, error) {
	return topologyInputs(topology.Declared(), topology.ContextSourceCrossing(), edgeMachines)
}

func topologyInputs(stores []topology.Store, rows topology.ContextSourceRows, edgeMachines []string) (Inputs, error) {
	in, err := catchupStorageInputs(natsgrant.CatchupStore().Publish)
	if err != nil {
		return Inputs{}, err
	}
	in.EdgeMachines = slices.Clone(edgeMachines)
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
