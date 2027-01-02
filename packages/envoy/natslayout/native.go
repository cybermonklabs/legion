package natslayout

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	jsInfo         = jsAPI + "INFO"
	purgeByPattern = jsAPI + "*.PURGE."
)

type nativeStore struct {
	stream, account string
	keeps           []string
}

var endedStores = []string{
	topology.LeftoverStream,
	topology.IntakeDeliveriesStream,
	objStream + topology.IntakeBodiesBucket,
	topology.MeasureStream,
	natsgrant.HoldBarrierStream,
	"ENVOY_KEPT_NOTICES",
	"ENVOY_CONTROLLER_FEED_RECEIPTS",
	kvStream + bus.SessionBucket,
	kvStream + bus.KnownSessionBucket,
	kvStream + bus.InterestBucket,
	kvStream + bus.RoleClaimBucket,
	kvStream + bus.LastSeenBucket,
	kvStream + bus.RefusalsBucket,
	kvStream + consumernames.SessionBucket,
	kvStream + bus.ConsumerRepairsBucket,
	kvStream + legiontasks.Bucket,
	kvStream + "envoy_privacy_answer",
}

func ended(stream string) bool { return slices.Contains(endedStores, stream) }

func declaredStreams() []string {
	streams := natsgrant.RoleServiceStores()
	for _, store := range topology.Declared() {
		streams = append(streams, store.Name())
	}
	for _, store := range stores() {
		streams = append(streams, store.stream)
	}
	return streams
}

func nativeStores(streams []string) ([]nativeStore, error) {
	placed := []nativeStore{
		{bus.Stream, JetStreamAccount, append(bus.StreamCapturableSubjects(), native.SessionListPrefix+"*", native.DeadLetterPrefix+"*.*")},
		{native.MailboxStream, MailboxesAccount, []string{native.SessionMailboxPrefix + ">", native.MailboxFencePrefix + ">"}},
	}
	for n := range topology.RoleMailStreams {
		placed = append(placed, nativeStore{n.Name(), MailboxesAccount, []string{n.Prefix() + "*.*.*", n.Prefix() + contracts.RoleMailboxCutoffs}})
	}
	for _, in := range []struct {
		account string
		buckets []string
	}{
		{RoleLeasesAccount, []string{bus.RoleLeasesBucket}},
		{RoleSuccessionAccount, []string{bus.RoleSuccessionBucket}},
		{CIStateAccount, watchedBuckets},
		{StoreAccount, []string{
			native.FanoutBucket, topology.FanoutLivenessBucket, topology.SessionRecordsBucket, bus.RoleOutcomesBucket, native.PresenceBucket,
			native.TransfersBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket, bus.ListenerStateBucket, topology.WebhookHandledBucket,
		}},
	} {
		for _, bucket := range in.buckets {
			placed = append(placed, nativeStore{kvStream + bucket, in.account, []string{kvKeys + bucket + ".>"}})
		}
	}
	placed = append(placed,
		nativeStore{topology.CICopiesStream, StoreAccount, []string{topology.CICopiesSubjects}},
		nativeStore{topology.CIReceiptsStream, StoreAccount, []string{topology.CIReceiptsSubjects}},
		nativeStore{topology.CIEventsStream, StoreAccount, []string{topology.CIEventsSubjects}},
	)
	for _, stream := range streams {
		if !ended(stream) && !slices.ContainsFunc(placed, func(st nativeStore) bool { return st.stream == stream }) {
			return nil, fmt.Errorf("natslayout: %s gives the store %s no account, and does not say that it ends", StepNative, stream)
		}
	}
	return placed, nil
}

var watchedBuckets = []string{
	bus.CIStateBucket, bus.MergeStateBucket, bus.PrivateProjectsBucket, bus.WebhookRedeliveryBucket, bus.LegionAgentBucket, bus.DPoPProofBucket,
}

var nativeStoreAccounts = []string{JetStreamAccount, MailboxesAccount, RoleLeasesAccount, RoleSuccessionAccount, CIStateAccount, StoreAccount}

var nativeProgramAccounts = []string{
	SessionAccount, ProgramsAccount, ClientsAccount, CatchupStoreAccount, RoleAccount, RoleMoveAccount, FanoutAccount, TopologyAccount, StepDownAccount, MoveToolAccount,
	DaemonAccount, ClickHouseAccount, WakesAccount, AuditDrillAccount,
}

var nativeWhys = map[string]string{
	JetStreamAccount: "The log alone: a reader that somebody makes on another store can have no copy delivered onto a subject that the log keeps.",
	MailboxesAccount: "The mail of sessions and of roles. Whoever may make a reader on one of these streams could have its copies " +
		"delivered onto another's subjects, so only the repair's user sits here.",
	RoleLeasesAccount:     "The leases alone, which decide who holds a role: no reader made on another store can write one.",
	RoleSuccessionAccount: "The succession of each role alone, apart from the leases, so a reader made on one reaches no key of the other.",
	CIStateAccount: "The buckets whose keys Dispatch and the listeners watch. Those programs write all of them, and nothing else, so a " +
		"reader that one of them makes reaches no store that it could not write.",
	StoreAccount: "The stores on which no program but the job that makes them may make a reader.",
	SessionAccount: "Every session. No store sits here, and a session may send no call that the server itself answers, so no answer " +
		"of the server can be aimed at another session.",
	ProgramsAccount: "Every program that follows topics under its own name, with the read service's half of what crosses for a session. " +
		"It is apart from the sessions, so a right to send that a program gets later brings no crossing to a session.",
	ClientsAccount: "The services that answer sessions and programs, fan-out's login that answers Dispatch, Dispatch, the listeners, the " +
		"administrator's reads, the audit reader and the small readers of the log. What the read service and the role service send goes through the services that the accounts of the sessions, " +
		"of the programs and of the move tool offer, which carry no answer of " +
		"the server. What Dispatch sends for the live view crosses as streams, which can carry one.",
	CatchupStoreAccount: "The read service's login for its stores alone, since a login that also answered sessions could aim a store's " +
		"answer at one.",
	RoleAccount: "The role service's login for its stores alone: of all programs it alone writes a succession, and only the tool that moves role groups writes a lease, an outcome or a role's mail beside it.",
	RoleMoveAccount: "The tool that moves role groups, apart from the role service's login: in one account it could have an answer of the server delivered " +
		"to the call with which that login empties the leases or the successions.",
	FanoutAccount:   "Fan-out's storing login alone, the only account from which a session's mail is stored.",
	TopologyAccount: "The job that makes the stores, the only identity that may create or change one.",
	StepDownAccount: "The login that moves a store's leader, apart from the programs, so none of them can move one.",
	MoveToolAccount: "The tool that takes a session from one path to the other. It reads fan-out's places, the read service's " +
		"records and the log, asks the read service to end a session's list, and alone writes the records of moves.",
	DaemonAccount:     "Every Legion daemon. The services answer a daemon under its own prefix, which no login of theirs may hear.",
	ClickHouseAccount: "ClickHouse's reader alone: it hears every plain reply address, which beside other programs would be theirs.",
	WakesAccount: "The reader of what becomes of each wake. It hears the acknowledgements of other programs' readers, and its copies come on " +
		"an address that would overlap a session's answers to a viewer. An acknowledgement comes from the account of the program that sends it, " +
		"since a server hands on to no other account what a service has just brought into the log's.",
	AuditDrillAccount: "The two logins that prove the audit reports by the delete of a store that cannot exist. The delete crosses by its " +
		"exact name, so nobody else may sit here.",
}

var nativeAbsent = []string{
	natsgrant.KindEdgeListener, natsgrant.KindIntakeReceiver, natsgrant.KindBrokerWake, natsgrant.KindCatchupCensus,
	natsgrant.KindMeasure, natsgrant.KindProofFrontier, natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers, natsgrant.KindProbe,
}

func declareNative() (Layout, error) {
	stores, err := nativeStores(declaredStreams())
	if err != nil {
		return Layout{}, err
	}
	n := nativeBuilder{stores: stores}
	for _, account := range nativeStoreAccounts {
		var streams []string
		for _, st := range stores {
			if st.account == account {
				streams = append(streams, st.stream)
			}
		}
		n.add(Account{Name: account, Why: nativeWhys[account], JetStream: &JetStream{Streams: streams}})
	}
	for _, account := range nativeProgramAccounts {
		n.add(Account{Name: account, Why: nativeWhys[account]})
	}
	for _, account := range nativeStoreAccounts {
		n.add(Account{Name: ReaderAccount(account), Why: why(StepNative, ReaderAccount(account))})
	}

	n.clients()
	n.right(ClientsAccount, OperatorAtNative().Publish)
	n.right(CatchupStoreAccount, natsgrant.CatchupStore().Publish)
	storage := natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage)
	n.right(RoleAccount, storage.Publish, storage.PublishDeny...)
	n.right(RoleMoveAccount, natsgrant.RoleMove().Publish)
	n.right(TopologyAccount, natsgrant.Topology().Publish)
	n.right(StepDownAccount, AtNative(natsgrant.KindStepDown, natsgrant.StepDown()).Publish)
	n.right(FanoutAccount, natsgrant.Fanout().Publish)
	n.right(MoveToolAccount, natsgrant.SessionMove().Publish)
	n.right(DaemonAccount, natsgrant.Daemon().Publish)
	n.service(JetStreamAccount, DaemonAccount, jsAPI+"CONSUMER.DELETE."+bus.Stream+".*", Response{})
	n.right(ClickHouseAccount, natsgrant.ClickHouse().Publish)
	n.right(AuditDrillAccount, natsgrant.AuditDrill().Publish[:1])
	n.wakes()
	for _, account := range nativeStoreAccounts {
		for _, read := range natsgrant.JSRead().Publish {
			n.service(account, ReaderAccount(account), read, readResponse)
		}
	}
	for _, st := range stores {
		if get := jsAPI + "STREAM.MSG.GET." + st.stream; slices.Contains(natsgrant.Backup().Publish, get) {
			n.service(st.account, ReaderAccount(st.account), get, Response{})
		}
	}

	for _, subject := range SessionServices() {
		n.service(SessionAccount, ClientsAccount, subject, Response{})
	}
	n.stream(MailboxesAccount, SessionAccount, LiveSubjects)
	n.service(ProgramsAccount, ClientsAccount, ReadServiceAnswers, Response{})
	n.stream(ProgramsAccount, ClientsAccount, bus.CatchupSessionSubjects)
	n.stream(MailboxesAccount, ProgramsAccount, LiveSubjects)
	for _, call := range SessionCallSubjects() {
		n.stream(SessionAccount, ClientsAccount, call)
	}
	for _, shown := range []string{bus.SessionReplies("*"), contracts.AgentStreamFramesSubject("*"), acprelay.Subject("*", "up.*")} {
		n.stream(SessionAccount, ClientsAccount, shown)
	}
	for _, asked := range []string{contracts.AgentStreamControlSubject("*"), acprelay.Subject("*", "open"), acprelay.Subject("*", "down.*")} {
		n.stream(ClientsAccount, SessionAccount, asked)
	}
	n.stream(MoveToolAccount, ClientsAccount, natsgrant.CatchupMoveEnds)
	n.service(MoveToolAccount, ClientsAccount, natsgrant.CatchupSessionMoveInbox+".>", Response{})
	n.stream(RoleLeasesAccount, RoleAccount, natsgrant.RoleStorageInbox+".>")
	n.stream(JetStreamAccount, ClientsAccount, bus.LogInboxes)
	n.stream(CIStateAccount, ClientsAccount, nats.InboxPrefix+"*")
	for _, advisory := range natsgrant.CICopyAdvisories() {
		n.stream(StoreAccount, ClientsAccount, advisory)
	}
	for _, verb := range []string{native.RoleSendVerb, native.RoleCallVerbRead} {
		n.stream(DaemonAccount, ClientsAccount, native.RoleServicePrefix+verb+"."+native.RoleCallerDaemon+".*")
	}
	n.service(DaemonAccount, ClientsAccount, native.DaemonInboxPrefix+"*."+native.RoleReplyToken+".>", Response{})
	n.stream(ClientsAccount, DaemonAccount, listenerwire.GitHubRepositoryCacheSubject)
	for _, account := range nativeStoreAccounts {
		n.streamAs(account, ClientsAccount, natsgrant.AuditSubject, natsgrant.AuditAccountSubject(AccountWord(account)))
	}
	for a := range n.accounts {
		for i := range n.accounts[a].ServiceImports {
			imported := &n.accounts[a].ServiceImports[i]
			imported.Share = strings.HasPrefix(imported.Subject, jsAPI)
		}
	}
	if n.err != nil {
		return Layout{}, n.err
	}
	l := Layout{
		Step:           StepNative,
		CalloutAccount: GlobalAccount,
		Accounts:       n.accounts,
		Placements:     nativePlacements(),
		Absent:         slices.Clone(nativeAbsent),
	}
	if err := validate(l); err != nil {
		return Layout{}, err
	}
	return l, nil
}

func nativePlacements() []Placement {
	place := func(kind, user, account string) Placement {
		return Placement{Occupant: Occupant{Kind: kind, User: user}, Account: account}
	}
	var p []Placement
	for _, account := range nativeStoreAccounts {
		p = append(p,
			place(natsgrant.KindOperator, OperatorUser(account), account),
			place(natsgrant.KindBackup, natscred.BackupUserPrefix+AccountWord(account), ReaderAccount(account)),
			place(natsgrant.KindJSRead, readerUser(account), ReaderAccount(account)),
		)
	}
	return append(p,
		place(KindSession, "", SessionAccount),
		place(KindProgram, "", ProgramsAccount),
		place(natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, ClientsAccount),
		place(natsgrant.KindRoleService, natscred.RoleServiceUser, ClientsAccount),
		place(natsgrant.KindFanoutAnswer, natscred.FanoutAnswerUser, ClientsAccount),
		place(natsgrant.KindDispatch, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindDispatchListener, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindOperator, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindAuditRead, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindCatchupStore, natscred.CatchupStoreUser, CatchupStoreAccount),
		place(natsgrant.KindRoleStorage, natscred.RoleStorageUser, RoleAccount),
		place(natsgrant.KindRoleMove, natscred.RoleMoveUser, RoleMoveAccount),
		place(natsgrant.KindFanout, natscred.FanoutUser, FanoutAccount),
		place(natsgrant.KindTopology, natscred.ServiceUser, TopologyAccount),
		place(natsgrant.KindStepDown, natscred.StepDownUser, StepDownAccount),
		place(natsgrant.KindSessionMove, natscred.ServiceUser, MoveToolAccount),
		place(natsgrant.KindListener, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindWebhookListener, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindSessionWatch, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindCaptureRead, natscred.CaptureReadUser, ClientsAccount),
		place(natsgrant.KindConsumerAge, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindConsumerDrill, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindDaemon, natscred.ServiceUser, DaemonAccount),
		place(natsgrant.KindClickHouse, natscred.ClickHouseUser, ClickHouseAccount),
		place(natsgrant.KindWakeAdvisories, natscred.ServiceUser, WakesAccount),
		place(natsgrant.KindAuditDrill, natscred.AuditDrillUser, AuditDrillAccount),
		place(natsgrant.KindAuditDrillControl, natscred.AuditDrillControlUser, AuditDrillAccount),
		place(natsgrant.KindConnectionCut, natscred.ConnectionCutUser, SystemAccount),
		place(KindStatic, "", GlobalAccount),
	)
}

type nativeBuilder struct {
	builder
	stores []nativeStore
}

func (n *nativeBuilder) clients() {
	const (
		info, get, keys      = jsAPI + "STREAM.INFO.%s", jsAPI + "STREAM.MSG.GET.%s", jsAPI + "DIRECT.GET.%s.>"
		create, state, next  = jsAPI + "CONSUMER.CREATE.%s.>", jsAPI + "CONSUMER.INFO.%s.*", jsAPI + "CONSUMER.MSG.NEXT.%s.*"
		acknowledge, control = jsAck + "%s.>", jsFlow + "%s.>"
	)
	type reach struct {
		stream string
		calls  []string
	}
	reaches := []reach{
		{bus.Stream, []string{info, get, create, state, next, acknowledge, jsAPI + "CONSUMER.DELETE.%s.*"}},
		{topology.CICopiesStream, []string{info, get, state, next, acknowledge}},
		{topology.CIReceiptsStream, []string{info, state, next, acknowledge}},
		{topology.CIEventsStream, []string{info, get, state}},
		{kvStream + native.PresenceBucket, []string{info, get, jsAPI + "DIRECT.GET.%s"}},
		{kvStream + native.TransfersBucket, []string{info, get}},
		{kvStream + bus.ListenerStateBucket, []string{info, keys}},
		{kvStream + topology.WebhookHandledBucket, []string{info, get}},
		{kvStream + bus.MergeStateBucket, []string{purgeByPattern + "%s"}},
	}
	for _, bucket := range watchedBuckets {
		calls := []string{info, get, create, control, jsAPI + "CONSUMER.DELETE.%s.>"}
		if bucket != bus.PrivateProjectsBucket {
			calls = append(calls, keys)
		}
		reaches = append(reaches, reach{kvStream + bucket, calls})
	}
	for _, r := range reaches {
		for _, call := range r.calls {
			subject := fmt.Sprintf(call, r.stream)
			response, err := nativeResponse(subject)
			if err != nil {
				n.fail(err)
			}
			n.service(n.account(r.stream), ClientsAccount, subject, response)
		}
	}
	n.service(JetStreamAccount, ClientsAccount, jsAPI+"STREAM.NAMES", readResponse)
	for _, family := range clientsFamilies() {
		if !slices.ContainsFunc(lanesWithoutAClient, func(lane string) bool { return bus.SubjectContains(lane, family) }) {
			n.service(JetStreamAccount, ClientsAccount, family, Response{})
		}
	}
	for _, subject := range []string{topology.CICopiesSubjects, topology.CIReceiptsSubjects, topology.CIEventsSubjects} {
		n.service(StoreAccount, ClientsAccount, subject, Response{})
	}
	for _, bucket := range append(slices.Clone(watchedBuckets), bus.ListenerStateBucket, topology.WebhookHandledBucket) {
		n.service(n.account(kvStream+bucket), ClientsAccount, kvKeys+bucket+".>", Response{})
	}
}

func (n *nativeBuilder) wakes() {
	n.service(StoreAccount, WakesAccount, jsInfo, readResponse)
	n.service(JetStreamAccount, WakesAccount, jsAPI+"CONSUMER.CREATE."+bus.Stream+".>", Response{})
	n.service(JetStreamAccount, WakesAccount, jsFlow+bus.Stream+".>", Response{})
	for _, heard := range append(natsgrant.WakeReaderAdvisories(), WakeAdvisoriesInbox()+".>") {
		n.stream(JetStreamAccount, WakesAccount, heard)
	}
	n.stream(DaemonAccount, WakesAccount, jsAck+bus.Stream+".*.>")
	n.stream(ClientsAccount, WakesAccount, jsAck+bus.Stream+"."+natsgrant.SessionWatchDurable+".>")
}

// OperatorAtNative is the right of the operator's login `service` on the servers of StepNative: what it has
// outside a stop, without moving a lead, and its calls to the read service, which stands in the same account. A
// lead moves there by the login of StepDownAccount alone: in ClientsAccount another program could have a server's
// answer delivered to a call that crosses by its exact name. A store of the role service is deleted there by the
// operator's user of the account that holds it.
func OperatorAtNative() natsgrant.Permissions {
	grant := natsgrant.Operator(natsgrant.OperatorPhaseReleased)
	moves := natsgrant.StepDown().Publish
	grant.Publish = slices.DeleteFunc(grant.Publish, func(call string) bool {
		return slices.Contains(moves, call) || strings.HasPrefix(call, "$JS.API.STREAM.DELETE.")
	})
	return grant
}

func (n *nativeBuilder) right(to string, publish []string, refused ...string) {
	takesInfo := false
	for _, entry := range publish {
		stream := calledStream(entry)
		switch {
		case entry == jsInfo:
			takesInfo = true
		case ended(stream):
		case !strings.HasPrefix(entry, jsSubjects):
			n.publish(to, entry, refused)
		case stream == topology.LeftoverStream:
			// It stands only on today's servers, and no table of theirs names it.
		case n.account(stream) != "":
			response, err := nativeResponse(entry)
			if err != nil {
				n.fail(err)
			}
			n.crossing(n.account(stream), to, entry, response)
			takesInfo = takesInfo || strings.HasPrefix(entry, jsAPI)
		case stream == natsgrant.AuditDrillStream:
			n.service(StoreAccount, to, entry, Response{})
			takesInfo = true
		default:
			n.fail(fmt.Errorf("natslayout: %s is to call %s, and no server keeps the store %q", to, entry, stream))
		}
	}
	if takesInfo {
		n.service(StoreAccount, to, jsInfo, readResponse)
	}
}

func (n *nativeBuilder) crossing(from, to, subject string, response Response) {
	importer := n.at(to)
	if importer != nil && slices.ContainsFunc(importer.ServiceImports, func(i ServiceImport) bool { return bus.SubjectContains(i.Subject, subject) }) {
		return
	}
	n.service(from, to, subject, response)
}

func (n *nativeBuilder) account(stream string) string {
	if i := slices.IndexFunc(n.stores, func(st nativeStore) bool { return st.stream == stream }); i >= 0 {
		return n.stores[i].account
	}
	return ""
}

func (n *nativeBuilder) publish(to, entry string, refused []string) {
	if slices.Contains(subjectsWithoutAStore, entry) {
		return
	}
	kept := slices.ContainsFunc(endedSubjects, func(subject string) bool { return natsgrant.SubjectsOverlap(subject, entry) })
	for _, st := range n.stores {
		for _, subject := range st.keeps {
			meet, ok := natsgrant.SubjectsMeet(entry, subject)
			kept = kept || ok
			if ok && !slices.ContainsFunc(refused, func(deny string) bool { return bus.SubjectContains(deny, meet) }) {
				n.crossing(st.account, to, meet, Response{})
			}
		}
	}
	if !kept {
		n.fail(fmt.Errorf("natslayout: %s is to publish %s, and no store of any server keeps it", to, entry))
	}
}

func (n *nativeBuilder) streamAs(from, to, subject, local string) {
	n.stream(from, to, subject)
	if importer := n.at(to); n.err == nil {
		importer.StreamImports[len(importer.StreamImports)-1].Local = MapTo(local)
	}
}

var subjectsWithoutAStore = append(natsgrant.CatchupOperatorCalls(), natsgrant.LoginSubject, natsgrant.CatchupMoveEnds)

var endedSubjects = func() []string {
	var subjects []string
	captures := declaredCaptures(Inputs{})
	for _, stream := range endedStores {
		subjects = append(subjects, captures[stream]...)
	}
	return subjects
}()

func nativeResponse(call string) (Response, error) {
	operation := strings.TrimPrefix(call, jsAPI)
	switch {
	case strings.HasPrefix(call, jsFlow), strings.HasPrefix(call, jsAck), strings.HasPrefix(call, purgeByPattern):
		return Response{}, nil
	case strings.HasPrefix(operation, "CONSUMER.MSG.NEXT."), strings.HasPrefix(operation, "DIRECT.GET.") && strings.Count(operation, ".") == 2:
		return streamedResponse, nil
	}
	if slices.ContainsFunc([]string{
		"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.MSG.DELETE.", "STREAM.PURGE.", "STREAM.CREATE.", "STREAM.UPDATE.", "STREAM.LEADER.STEPDOWN.",
		"CONSUMER.INFO.", "CONSUMER.NAMES.", "CONSUMER.LIST.", "CONSUMER.CREATE.", "CONSUMER.DELETE.", "CONSUMER.RESET.", "CONSUMER.LEADER.STEPDOWN.", "DIRECT.GET.",
	}, func(once string) bool { return strings.HasPrefix(operation, once) }) {
		return Response{}, nil
	}
	return Response{}, fmt.Errorf("natslayout: the layout does not know whether %s answers once or more", call)
}
