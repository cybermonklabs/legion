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
	jsAPI       = "$JS.API." // the JetStream API
	jsAck       = "$JS.ACK." // a consumer's acknowledgements
	jsFlow      = "$JS.FC."  // a consumer's flow-control replies
	kvKeys      = "$KV."     // a bucket's keys, $KV.<bucket>.<key>
	kvStream    = "KV_"      // a bucket's stream, KV_<bucket>
	objStream   = "OBJ_"     // an object store's stream, OBJ_<bucket>
	objSubjects = "$O."      // an object store's chunks and metadata, $O.<bucket>.C.> and $O.<bucket>.M.>
)

// The responses the declaration's exports carry. A pull's messages, heartbeats and status all
// answer its one reply, and so does each answer of a batched direct get, so those requests take a
// stream of responses: a singleton's response route is dropped after the first answer. A
// diagnostic read answers once, kept two minutes, nats-server's default; every crossing of a
// subject a reader account imports takes that response, since an export has one response for
// every account it reaches.
var (
	streamedResponse = Response{Type: topology.ResponseStream}
	singleResponse   = Response{Type: topology.ResponseSingleton}
	readResponse     = Response{Type: topology.ResponseSingleton, Threshold: 2 * time.Minute}
)

// store is one stream of the declaration, a bucket by its stream: the account the containment cut
// places it in, and whether today's clients reach it, which only the stores of this module's
// programs do, so the containment cut crosses its calls into CLIENTS.
type store struct {
	stream      string
	containment string
	today       bool
}

// stores are every stream and bucket that bus, topology's table and names, consumernames,
// natsgrant's hold barrier and listenerwire/native name, in the order the store accounts list
// them. The intake receiver's two stores are no ordinary principal's: only INTAKE's crossings reach
// them; nor are catch-up's three, which only CATCHUP_STORE's reach; nor is the control store, which
// today's clients do not reach and from which CLIENTS takes Dispatch's two reads alone. The control
// store's row comes before topology's table, so that a table row of the same stream adds no row
// that today's clients reach; the table's intake rows are left to the intake stores' own rows.
func stores() []store {
	rows := []store{
		{bus.Stream, JetStreamAccount, true},
		{natsgrant.HoldBarrierStream, JetStreamAccount, false},
		{native.MailboxStream, MailboxesAccount, false},
	}
	bucket := func(name, account string, today bool) {
		rows = append(rows, store{kvStream + name, account, today})
	}
	bucket(bus.InterestBucket, LegacyAccount, true)
	bucket(bus.SessionBucket, LegacyAccount, true)
	bucket(bus.KnownSessionBucket, LegacyAccount, true)
	bucket(bus.LegionAgentBucket, LegacyAccount, true)
	bucket(bus.DPoPProofBucket, LegacyAccount, true)
	bucket(bus.RoleClaimBucket, RoleClaimsAccount, true)
	bucket(bus.CIStateBucket, CIStateAccount, true)
	bucket(bus.MergeStateBucket, CIStateAccount, true)
	bucket(bus.PrivateProjectsBucket, CIStateAccount, true)
	bucket(bus.RoleLeasesBucket, RoleLeasesAccount, false)
	bucket(bus.RoleSuccessionBucket, RoleSuccessionAccount, false)
	bucket(native.PresenceBucket, PresenceAccount, false)
	bucket(bus.WebhookRedeliveryBucket, RedeliveryAccount, true)
	bucket(bus.LastSeenBucket, StoreAccount, true)
	bucket(bus.RefusalsBucket, StoreAccount, true)
	bucket(consumernames.SessionBucket, StoreAccount, true)
	bucket(bus.ConsumerRepairsBucket, StoreAccount, true)
	rows = append(rows, store{topology.ControlStream, StoreAccount, false})
	deliveries, bodies, _ := intakeStores()
	bucket(native.MarksBucket, StoreAccount, false)
	bucket(topology.FanoutStateBucket, StoreAccount, false)
	bucket(topology.FanoutLivenessBucket, StoreAccount, false)
	bucket(native.PositionsBucket, StoreAccount, false)
	bucket(native.ContextRecordsBucket, StoreAccount, false)
	rows = append(rows, store{deliveries, StoreAccount, false}, store{bodies, StoreAccount, false})
	for _, stream := range catchupStores() {
		rows = append(rows, store{stream, StoreAccount, false})
	}
	for _, declared := range topology.Declared() {
		name := declared.Name()
		if name != deliveries && name != bodies && !slices.ContainsFunc(rows, func(st store) bool { return st.stream == name }) {
			rows = append(rows, store{name, StoreAccount, true})
		}
	}
	return rows
}

// intakeStores are the intake receiver's delivery stream and its body store's stream, as
// internal/intake/stores declares them, and the subjects its deliveries take: every subject the
// delivery stream captures but the fence, which no writer publishes.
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

// holderAt is the account that holds st at step.
func (st store) holderAt(step Step) string {
	if step == StepFirstHold {
		return JetStreamAccount
	}
	return st.containment
}

// storeAccountsOf are the accounts that hold JetStream at step, in the order of the stores they hold.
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

// whys are why each account but the store and reader accounts cannot join its neighbours.
var whys = map[string]string{
	ClientsAccount:    "The callout account: every static user and every admitted kind the step places nowhere else. It holds no JetStream, so each of its requests reaches a store only through a crossing it imports.",
	ClickHouseAccount: "ClickHouse's reader alone: it subscribes every reply inbox, which in a shared account would receive every other client's replies, and it imports only its two durables' reads.",
	RoleAccount:       "The role service's storage identity alone, the only account the role service's protected families cross from, so no other identity writes them.",
	FanoutAccount:     "Fan-out alone, the only account fan-out's protected families cross from, so no other identity writes them.",
	CatchupStoreAccount: "Catch-up's storage identity alone, the only account the visibility record crosses from, " +
		"since any requester beside it could aim an answer at that subject.",
	ServingAccount: "The role service's RPC identity and catch-up's answering and census identities write no protected family: " +
		"they stand apart from storage identities and CLIENTS so a reply cannot become a protected stored write.",
	IntakeAccount: "The intake receiver alone, the only account its deliveries and bodies cross from: a forged delivery or body " +
		"would skip the receiver's webhook verification, so no other identity reaches its stores.",
	MailboxesAccount:      "The mailbox stream alone, so no consumer creator of another store can aim a delivery at a subject it captures.",
	LegacyAccount:         "The interest, session, known-session, Legion agent and spent-proof buckets, whose consumer creators, the listeners, write every family they capture.",
	RoleClaimsAccount:     "The role claims alone, which decide each role's holder, so no consumer creator of another store reaches a subject they capture.",
	CIStateAccount:        "The CI state, merge-state and private-projects buckets, apart from the listeners' session stores, so a consumer created on a session store reaches no subject of them.",
	RoleLeasesAccount:     "The role service's leases alone, which decide each role's holder and epoch, so no other store's consumer creator reaches them.",
	RoleSuccessionAccount: "The role service's succession records alone, apart from its leases, so a consumer creator of one reaches no subject of the other.",
	PresenceAccount:       "The sessions' presence alone, which fan-out reads through its provisioned readers and no other store's consumer creator reaches.",
	RedeliveryAccount:     "The webhook redelivery records alone, which Dispatch writes, apart from the listeners' stores.",
	StoreAccount:          "Every other store, where no ordinary principal creates a consumer.",
}

// why is why account cannot join its neighbours at step.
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

// declare builds step's layout from in. Every crossing takes its subjects from the packages that
// own the names, never from the reviewed data the layout is judged by.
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
	for _, account := range []string{ClientsAccount, ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, ServingAccount, IntakeAccount} {
		b.add(Account{Name: account, Why: why(step, account)})
	}
	if step == StepContainment {
		for _, account := range storeAccounts {
			b.add(Account{Name: ReaderAccount(account), Why: why(step, ReaderAccount(account))})
		}
	}

	info := jsAPI + "INFO"
	for _, account := range []string{ClickHouseAccount, RoleAccount, FanoutAccount, CatchupStoreAccount, ServingAccount, IntakeAccount} {
		b.service(JetStreamAccount, account, info, readResponse)
	}

	fanoutStream := kvStream + topology.FanoutStateBucket
	readiness := jsAPI + "DIRECT.GET." + fanoutStream + "." + kvKeys + topology.FanoutStateBucket + "." + bus.FanoutReadinessKey
	contextStream := kvStream + native.ContextRecordsBucket
	marks := kvStream + native.MarksBucket
	deliveries, bodies, routes := intakeStores()

	// CLIENTS: at the first hold every JetStream call through JETSTREAM's whole API; at the
	// containment cut each store's calls from the account that holds it, the readiness get, which
	// the first hold's API import already carries, and Dispatch's two reads of the control store.
	if step == StepFirstHold {
		b.service(JetStreamAccount, ClientsAccount, jsAPI+">", streamedResponse)
		b.service(JetStreamAccount, ClientsAccount, jsAck+">", Response{})
		b.service(JetStreamAccount, ClientsAccount, jsFlow+">", Response{})
	} else {
		for _, subject := range []string{info, jsAPI + "STREAM.NAMES", jsAPI + "STREAM.LIST"} {
			b.service(JetStreamAccount, ClientsAccount, subject, readResponse)
		}
		for _, st := range table {
			if st.stream != contextStream && st.stream != marks && st.stream != deliveries && st.stream != bodies && st.stream != topology.ControlStream && !slices.Contains(catchupStores(), st.stream) {
				b.service(holder(st.stream), ClientsAccount, jsFlow+st.stream+".>", Response{})
			}
			if st.today {
				for _, call := range clientsStreamCalls(st) {
					b.service(holder(st.stream), ClientsAccount, call.subject, call.response)
				}
			}
		}
		b.service(holder(fanoutStream), ClientsAccount, readiness, singleResponse)
		for _, read := range natsgrant.DispatchControlReads() {
			b.service(holder(topology.ControlStream), ClientsAccount, read, Response{})
		}
		for _, read := range natsgrant.KVRead(topology.RoleLeaseBucket) {
			b.service(holder(kvStream+topology.RoleLeaseBucket), ClientsAccount, read, Response{})
		}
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
	b.service(ServingAccount, ClientsAccount, bus.CatchupSessionSubjects, Response{Type: topology.ResponseSingleton, Threshold: CatchupSessionResponseThreshold})
	for _, kind := range []string{native.RoleCallerSession, native.RoleCallerListener, native.RoleCallerDispatch, native.RoleCallerDaemon, native.RoleCallerOperator} {
		suffix := kind + ".*"
		if kind == native.RoleCallerSession || kind == native.RoleCallerListener {
			suffix += ".*"
		}
		for _, verb := range []string{native.RoleReadVerb, native.RoleSendVerb} {
			b.service(ServingAccount, ClientsAccount, native.RoleServicePrefix+verb+"."+suffix, singleResponse)
		}
	}
	for _, verb := range []string{native.RoleCompleteVerb, native.RoleClaimVerb, native.RoleReleaseVerb} {
		b.service(ServingAccount, ClientsAccount, native.RoleServicePrefix+verb+"."+native.RoleCallerListener+".*.*", singleResponse)
	}
	b.stream(RoleAccount, ClientsAccount, native.RoleExecuteSubject)
	b.stream(ClientsAccount, RoleAccount, natsgrant.RoleStorageInbox+".>")
	for _, live := range in.CatchupLiveSubjects {
		b.stream(ServingAccount, ClientsAccount, live)
	}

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
	// An edge listener's push consumers deliver under its own inbox prefix, which JETSTREAM exports
	// above. From the containment cut each other store account that holds a stream the edge listener
	// creates consumers on (natsgrant.Edge) exports it too, under that account's word: the
	// notification stream, for its durable and the sessions' consumers, and each listener bucket's
	// stream, for a watcher of each.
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
	// A push consumer delivers under its connection's inbox prefix, and from the containment cut its
	// deliveries reach CLIENTS only under the per-account prefix its store account exports. So each
	// store account other than JETSTREAM that holds a bucket a client on nats.go's default inbox
	// watches or scans exports _INBOX.<account word>.> to CLIENTS: envoy-dispatch's watches of the
	// CI state and merge-state buckets and its scans of the webhook redelivery records, and the
	// listings of the private-projects bucket (KeyValue.HeldEntries) that Dispatch's writer and every
	// listener but an edge listener make, each through an ordered push consumer. LEGACY's and
	// ROLECLAIMS' buckets are watched only by the listener family and edge listeners, which at the
	// cut watch under their own prefixes, so a default-root export from those accounts would carry no
	// client's deliveries.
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

	// FANOUT and ROLE: each protected family their identity writes, a stored publish from the
	// account that holds the family's stream, so its acknowledgement answers it.
	for _, f := range writerFamilies() {
		b.service(holder(f.stream), f.account, f.subject, Response{})
	}

	// INTAKE: each call of the intake receiver's grant (natsgrant.IntakeReceiver), from the account
	// that holds the store it names: its stored publishes, each route's deliveries in place of the
	// grant's whole deliveries prefix, so the deliveries' fence crosses from nowhere, and its object
	// store's chunks and metadata, and its JetStream API calls, at both steps, since INTAKE imports
	// no whole API.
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

	// CLICKHOUSE: its two durables' info, pull and acknowledgements alone.
	for _, durable := range []struct{ stream, name string }{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, topology.ClickHouseCIDurable}} {
		consumer := durable.stream + "." + durable.name
		b.service(holder(durable.stream), ClickHouseAccount, jsAPI+"CONSUMER.INFO."+consumer, Response{})
		b.service(holder(durable.stream), ClickHouseAccount, jsAPI+"CONSUMER.MSG.NEXT."+consumer, streamedResponse)
		b.service(holder(durable.stream), ClickHouseAccount, jsAck+consumer+".>", Response{})
	}

	// FANOUT: its readers' streams' info and each provisioned reader's reset, info and pull, with no
	// create; its liveness get; its streamed takeover read of its state; the mailbox stream's
	// stored-message delete; and its wakes.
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
	b.service(holder(bus.Stream), RoleAccount, bus.LegionWakeTopic, Response{})
	b.service(holder(fanoutStream), RoleAccount, readiness, singleResponse)
	for _, bucket := range []string{topology.RoleLeaseBucket, topology.RoleSuccessionBucket} {
		stream := kvStream + bucket
		b.service(holder(stream), RoleAccount, kvKeys+bucket+".>", Response{})
		for _, verb := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.PURGE."} {
			b.service(holder(stream), RoleAccount, jsAPI+verb+stream, Response{})
		}
		for _, verb := range []string{"CONSUMER.CREATE.", "CONSUMER.INFO.", "CONSUMER.DELETE."} {
			b.service(holder(stream), RoleAccount, jsAPI+verb+stream+".*", Response{})
		}
		b.service(holder(stream), RoleAccount, jsAPI+"CONSUMER.MSG.NEXT."+stream+".*", streamedResponse)
	}
	b.service(holder(kvStream+topology.RoleLeaseBucket), RoleAccount, jsAPI+"DIRECT.GET."+kvStream+topology.RoleLeaseBucket, streamedResponse)
	for _, stream := range []string{native.MailboxStream, bus.Stream} {
		b.service(holder(stream), RoleAccount, jsAPI+"STREAM.INFO."+stream, Response{})
		b.service(holder(stream), RoleAccount, jsAPI+"STREAM.MSG.GET."+stream, Response{})
	}
	for _, bucket := range []string{bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.InterestBucket, bus.PrivateProjectsBucket, native.PresenceBucket, topology.SenderBudgetBucket, native.MarksBucket} {
		for _, read := range natsgrant.KVRead(bucket) {
			b.service(holder(kvStream+bucket), RoleAccount, read, Response{})
		}
	}
	b.service(holder(kvStream+topology.SenderBudgetBucket), RoleAccount, kvKeys+topology.SenderBudgetBucket+".*", Response{})
	b.service(holder(fanoutStream), RoleAccount, jsAPI+"DIRECT.GET."+fanoutStream+"."+kvKeys+topology.FanoutStateBucket+"."+native.MarksReconciledKey, singleResponse)
	b.service(holder(marks), RoleAccount, natsgrant.RoleMarksFence, Response{})
	b.service(holder(marks), RoleAccount, jsAPI+"DIRECT.GET."+marks, streamedResponse)
	b.service(holder(marks), RoleAccount, jsAPI+"CONSUMER.INFO."+marks+"."+natsgrant.RoleMarksReader, Response{})
	b.service(holder(marks), RoleAccount, jsAPI+"CONSUMER.MSG.NEXT."+marks+"."+natsgrant.RoleMarksReader, streamedResponse)

	// CATCHUP_STORE: each of catch-up's storage calls, same-name from the account that holds the
	// store it targets, a durable's stream for a durable.
	targets := catchupTargets()
	for _, c := range in.CatchupStorageCalls {
		b.service(holder(targets[c.Target].stream), CatchupStoreAccount, c.Call, catchupResponse(c))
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
		CatchupLiveSubjects:   slices.Clone(in.CatchupLiveSubjects),
	}, nil
}

// call is one subject a crossing carries, with its export's response.
type call struct {
	subject  string
	response Response
}

// clientsStreamCalls are the calls today's clients make on st's stream, each a crossing into
// CLIENTS at the containment cut: its info, stored-message and direct gets, a named consumer's
// create, info, delete and pull, its consumer list and names, its acknowledgements, on the
// notification stream a session consumer's pause and reset, which a relay's hand-over of the
// consumer sends, the purge of the two buckets whose delete markers the listeners collect, and the
// purge of the merge-state bucket, which retires a record's earlier generations. No stream create
// or update crosses: the stream-configuration cut, before the containment cut, takes them from
// every client.
// No consumer create crosses from STORE, where no ordinary principal creates a consumer: a push
// consumer there could deliver onto any subject STORE's other streams capture, the context records'
// keys among them.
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
	return calls
}

// clientsFamilies are the notification stream's captured families that CLIENTS' writers publish
// today, each crossing from the account that holds the stream: every subject the stream carries,
// with its kept lane's families one by one in place of the whole lane, whose session and daemon
// families are the role service's, and the Legion lanes one by one in place of every Legion
// subject, which leaves each project's agent input to its daemon.
func clientsFamilies() []string {
	var families []string
	for _, subject := range bus.StreamCarriedSubjects() {
		switch subject {
		case bus.KeptTopicPrefix + ">":
			families = append(families, bus.KeptRoleSubjectPrefix+">", bus.KeptRoleForPrefix+">", bus.KeptCursorPrefix+">", bus.KeptExpiredSubjectPrefix+">", bus.KeptTopicPrefix+"fence.>", bus.KeptTopicPrefix+"binding.>")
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
	return families
}

// writerFamily is a protected family whose writer sits in FANOUT or ROLE: the writer's account,
// the stream that captures the family, and its subject.
type writerFamily struct{ account, stream, subject string }

// writerFamilies are the protected families that fan-out and the role service's storage identity
// write, each crossing into its writer's account: fan-out's session mailboxes and their fences, its
// own lane, its authority records and its retirement records; the role service's role mailboxes,
// its kept lanes of sessions and daemons, the kept lane's role fences and expiry notices, which
// CLIENTS' listeners write too, its dead letters and its wakes of the owners of marked sessions.
func writerFamilies() []writerFamily {
	return []writerFamily{
		{FanoutAccount, native.MailboxStream, native.SessionMailboxPrefix + ">"},
		{FanoutAccount, native.MailboxStream, native.MailboxFencePrefix + ">"},
		{FanoutAccount, bus.Stream, bus.FanoutTopicPrefix + ">"},
		{FanoutAccount, bus.Stream, bus.AuthorityTopicPrefix + ">"},
		{FanoutAccount, bus.Stream, native.RetirePrefix + ">"},
		{RoleAccount, native.MailboxStream, native.RoleMailboxPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptSessionSubjectPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptDaemonSubjectPrefix + ">"},
		{RoleAccount, bus.Stream, bus.KeptTopicPrefix + "fence.>"},
		{RoleAccount, bus.Stream, bus.KeptExpiredSubjectPrefix + ">"},
		{RoleAccount, bus.Stream, bus.RoleDeadLetterSubjects},
		{RoleAccount, bus.Stream, native.OwnerWakePrefix + "*"},
	}
}

// clientsKeyWrites are the buckets whose keys CLIENTS' grants write: the listener's buckets, the
// listener state, last-seen and refusal-history buckets, Dispatch's redelivery and private-projects
// buckets, the session consumers' records and the claims of a session consumer's repair. A key
// write crosses as a service, so its stored acknowledgement answers it.
func clientsKeyWrites() []string {
	return append(bus.ListenerBuckets(), bus.ListenerStateBucket, bus.LastSeenBucket, bus.RefusalsBucket, bus.WebhookRedeliveryBucket, bus.PrivateProjectsBucket, consumernames.SessionBucket, bus.ConsumerRepairsBucket)
}

// flowControlPair is the listed disjoint pair of the context source's two flow-control forms in
// Notifications, built from the service rows whose subjects cover them: the row covering the form
// nats-server v2.15.4 writes with no domain, $JS.FC.<stream>.<consumer>.<id>, and the row covering
// the form it writes with the domain token _, $JS.FC._.<account hash>.<stream>.<consumer>.<id>.
// With no such two rows there is no pair.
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

// placements are the occupants' exact kind and CONNECT-user placements at step.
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
		place(natsgrant.KindCatchupStore, natscred.ServiceUser, CatchupStoreAccount),
		place(natsgrant.KindCatchupCensus, natscred.ServiceUser, ServingAccount),
		place(natsgrant.KindCatchupAnswer, natscred.ServiceUser, ServingAccount),
		place(natsgrant.KindRoleRPC, natscred.RoleRPCUser, ServingAccount),
		place(natsgrant.KindRoleStorage, natscred.RoleStorageUser, RoleAccount),
		place(natsgrant.KindFanout, natscred.ServiceUser, FanoutAccount),
		place(natsgrant.KindIntakeReceiver, natscred.ServiceUser, IntakeAccount),
		place(natsgrant.KindJSRead, natscred.ServiceUser, readers),
		place(natsgrant.KindStepDown, natscred.StepDownUser, readers),
	)
	for _, kind := range []string{
		natsgrant.KindDispatch, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDaemon,
		natsgrant.KindMeasure, natsgrant.KindProofFrontier, natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers,
		natsgrant.KindTopology, natsgrant.KindEdgeListener, natsgrant.KindProbe, natsgrant.KindConsumerAge,
		natsgrant.KindConsumerDrill,
	} {
		p = append(p, place(kind, natscred.ServiceUser, ClientsAccount))
	}
	return append(p, place(natsgrant.KindCaptureRead, natscred.CaptureReadUser, ClientsAccount),
		place(KindSession, "", ClientsAccount), place(KindStatic, "", ClientsAccount))
}

// builder gathers a layout's accounts and crossings: each crossing adds the importing account's
// import and the exporting account's export, one export for every account it reaches.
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

// service crosses subject from from to to as a same-name service.
func (b *builder) service(from, to, subject string, response Response) {
	b.serviceAs(from, to, subject, "", response)
}

// serviceAs crosses subject from from to to as a service, under alias in to unless alias is "".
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

// stream crosses subject from from to to as a same-name stream.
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

// checkInputs refuses an input a declaration cannot take, naming it: an edge machine id
// CheckEdgeMachines refuses; a malformed context-source row; a reader that is no provisioned
// reader of the presence or position bucket named by one durable token; an empty live subject; and
// catch-up's storage calls and stream subjects checkCatchupStorage refuses. Since Declared also
// takes inputs a caller builds itself, it checks again the rows topologyInputs checks, but one: it
// leaves a service row whose subject an earlier row names to the builder, which refuses it as an
// export with two responses, and at one response to the verifier, which refuses it as a double
// delivery. It alone checks a reader's stream, since topologyInputs takes readers from those two
// buckets alone.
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
	for _, live := range in.CatchupLiveSubjects {
		if live == "" {
			return errors.New("natslayout: a catch-up live subject is empty")
		}
	}
	return checkCatchupStorage(in)
}

// checkContextService refuses a context-source service row with no subject, no local subject or no
// response type, or whose alias holds a token natsgrant.SessionToken refuses, one that is empty or
// holds a wildcard, whitespace or a control character, naming its subject.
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

// alias is the subject s crosses under in Notifications, "" when it crosses under its own name.
func (s ContextService) alias() string {
	if s.Local == s.Subject {
		return ""
	}
	return s.Local
}

// checkContextStream refuses a context-source stream row with no subject.
func checkContextStream(s ContextStream) error {
	if s.Subject == "" {
		return errors.New("natslayout: a context-source stream row names no subject")
	}
	return nil
}

// fanoutReaderStreams are the streams fan-out's provisioned readers read: the presence and the
// position bucket's.
func fanoutReaderStreams() []string {
	return []string{kvStream + native.PresenceBucket, kvStream + native.PositionsBucket}
}

// checkReader refuses a fan-out reader whose durable is no one subject token, naming it.
func checkReader(r Reader) error {
	if !natsgrant.SessionToken(r.Durable) {
		return fmt.Errorf("natslayout: fan-out's reader of %s names the durable %q, which is no one subject token", r.Stream, r.Durable)
	}
	return nil
}

// validate refuses a layout that cannot be rendered as it says, naming what is wrong: an account
// that is unnamed, the global or the system account, says nothing of why it stands apart, or is
// declared twice; a stream two accounts hold; an occupant placed twice or in an undeclared
// account; an export that names no account it reaches, which the server would read as every
// account, or an undeclared one; a response threshold with no response type; an import its
// exporter does not export to the importer; a move of an undeclared store, into the global
// account, an undeclared account or another account than the one that holds the store, or from
// its destination itself; and a disjoint pair of an undeclared account.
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

// TopologyInputs are the declaration's inputs from topology's own table and context-source rows,
// for the edge machines edgeMachines (topologyInputs): the one converter of those rows, which
// infra/core's Render takes.
func TopologyInputs(edgeMachines []string) (Inputs, error) {
	return topologyInputs(topology.Declared(), topology.ContextSourceCrossing(), edgeMachines)
}

// topologyInputs converts the topology table stores and the context-source rows rows into the
// declaration's inputs for the edge machines edgeMachines: each service row into a ContextService
// with its local subject and response, each stream row into a ContextStream, and each consumer the
// table declares on the presence or position bucket into one of fan-out's readers, by its stream
// and durable. It refuses a row the declaration cannot take, naming it, so a caller tells a fault
// of the rows from one Declared finds in the inputs it is handed: each row checkInputs refuses,
// through checkContextService, checkContextStream and checkReader, and a service row whose subject
// an earlier row names, which the declaration would export with two responses or import twice.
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
