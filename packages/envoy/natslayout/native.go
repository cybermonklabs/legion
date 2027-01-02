package natslayout

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const jsInfo = jsAPI + "INFO"

type nativeStore struct {
	stream, account string
	keeps           []string
}

func streamsOfNewServers() []string {
	streams := append(natsgrant.RoleServiceStores(), native.MailboxStream, kvStream+native.FanoutBucket, kvStream+topology.FanoutLivenessBucket)
	for _, store := range topology.Declared() {
		streams = append(streams, store.Name())
	}
	return slices.DeleteFunc(streams, func(stream string) bool {
		servers, err := topology.ServersOf(stream)
		return err != nil || servers != topology.NativeServers
	})
}

func nativeStores(streams []string) ([]nativeStore, error) {
	placed := []nativeStore{
		{native.MailboxStream, todaysAccount(native.MailboxStream), []string{native.SessionMailboxPrefix + ">", native.MailboxFencePrefix + ">"}},
	}
	for n := range topology.RoleMailStreams {
		placed = append(placed, nativeStore{n.Name(), MailboxesAccount, []string{n.Prefix() + "*.*.*", n.Prefix() + contracts.RoleMailboxCutoffs}})
	}
	for _, bucket := range []string{
		bus.RoleLeasesBucket,
		bus.RoleSuccessionBucket,
		native.FanoutBucket,
		topology.FanoutLivenessBucket,
		topology.SessionRecordsBucket,
		bus.RoleOutcomesBucket,
	} {
		placed = append(placed, nativeStore{kvStream + bucket, todaysAccount(kvStream + bucket), []string{kvKeys + bucket + ".>"}})
	}
	for _, stream := range streams {
		if !slices.ContainsFunc(placed, func(st nativeStore) bool { return st.stream == stream && st.account != "" }) {
			return nil, fmt.Errorf("natslayout: %s stands on the new servers, and %s gives it no account", stream, StepNative)
		}
	}
	return slices.DeleteFunc(placed, func(st nativeStore) bool { return !slices.Contains(streams, st.stream) }), nil
}

func todaysAccount(stream string) string {
	table := stores()
	if i := slices.IndexFunc(table, func(st store) bool { return st.stream == stream }); i >= 0 {
		return table[i].containment
	}
	return ""
}

func standsOnTodaysServers(stream string) bool {
	servers, err := topology.ServersOf(stream)
	return servers == topology.LogServers || (err != nil && todaysAccount(stream) != "")
}

var nativeStoreAccounts = []string{MailboxesAccount, RoleLeasesAccount, RoleSuccessionAccount, StoreAccount}

var nativeProgramAccounts = []string{
	SessionAccount, ProgramsAccount, ClientsAccount, CatchupStoreAccount, RoleAccount, RoleMoveAccount, FanoutAccount, TopologyAccount, StepDownAccount, MoveToolAccount, BackupAccount,
}

var nativeWhys = map[string]string{
	MailboxesAccount: "The mail of sessions and of roles. Whoever may make a reader on one of these streams could have its copies " +
		"delivered onto another's subjects, so only the repair's user sits here.",
	RoleLeasesAccount:     "The leases alone, which decide who holds a role: no reader made on another store can write one.",
	RoleSuccessionAccount: "The succession of each role alone, apart from the leases, so a reader made on one reaches no key of the other.",
	StoreAccount:          "The four buckets on which no program but the job that makes them may make a reader.",
	SessionAccount: "Every session. No store sits here, and a session may send no call that the server itself answers, so no answer " +
		"of the server can be aimed at another session.",
	ProgramsAccount: "Every program that follows topics under its own name, with the read service's half of what crosses for a session. " +
		"It is apart from the sessions, so a right to send that a program gets later brings no crossing to a session.",
	ClientsAccount: "The services that answer sessions and programs, fan-out's login that answers Dispatch, Dispatch, the administrator's reads and " +
		"the audit reader. What the read service and the role service send goes through the services that the accounts of the sessions, " +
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
	MoveToolAccount: "The tool that takes a session from one path to the other. Here it reads fan-out's places and the read service's " +
		"records, and asks the read service to end a session's list; what it writes stands on the log's servers.",
	BackupAccount: "The job that copies the stores, with nobody beside it. Of each store that it copies it has the reads alone.",
}

var nativeAbsent = []string{
	natsgrant.KindDispatchListener, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener,
	natsgrant.KindDaemon, natsgrant.KindClickHouse, natsgrant.KindIntakeReceiver, natsgrant.KindBrokerWake, natsgrant.KindCatchupCensus,
	natsgrant.KindMeasure, natsgrant.KindProofFrontier, natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers,
	natsgrant.KindAuditDrill, natsgrant.KindAuditDrillControl, natsgrant.KindProbe, natsgrant.KindConsumerAge, natsgrant.KindConsumerDrill,
	natsgrant.KindCaptureRead, natsgrant.KindSessionWatch, natsgrant.KindWakeAdvisories,
}

func declareNative() (Layout, error) {
	stores, err := nativeStores(streamsOfNewServers())
	if err != nil {
		return Layout{}, err
	}
	n := nativeBuilder{stores: stores, todays: todaysSubjects(stores)}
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

	n.right(ClientsAccount, OperatorAtNative().Publish)
	n.right(CatchupStoreAccount, natsgrant.CatchupStore().Publish)
	storage := natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage)
	n.right(RoleAccount, storage.Publish, storage.PublishDeny...)
	n.right(RoleMoveAccount, natsgrant.RoleMove().Publish)
	n.right(TopologyAccount, natsgrant.Topology().Publish)
	n.right(StepDownAccount, natsgrant.StepDown().Publish)
	n.right(FanoutAccount, natsgrant.Fanout().Publish)
	n.right(MoveToolAccount, natsgrant.SessionMove().Publish)
	n.right(BackupAccount, slices.DeleteFunc(natsgrant.Backup().Publish, func(call string) bool { return n.account(calledStream(call)) == "" }))
	for _, account := range nativeStoreAccounts {
		for _, read := range natsgrant.JSRead().Publish {
			n.service(account, ReaderAccount(account), read, readResponse)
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
		place(natsgrant.KindOperator, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindAuditRead, natscred.ServiceUser, ClientsAccount),
		place(natsgrant.KindCatchupStore, natscred.CatchupStoreUser, CatchupStoreAccount),
		place(natsgrant.KindRoleStorage, natscred.RoleStorageUser, RoleAccount),
		place(natsgrant.KindRoleMove, natscred.RoleMoveUser, RoleMoveAccount),
		place(natsgrant.KindFanout, natscred.FanoutUser, FanoutAccount),
		place(natsgrant.KindTopology, natscred.ServiceUser, TopologyAccount),
		place(natsgrant.KindStepDown, natscred.StepDownUser, StepDownAccount),
		place(natsgrant.KindSessionMove, natscred.ServiceUser, MoveToolAccount),
		place(natsgrant.KindBackup, natscred.BackupUser, BackupAccount),
		place(natsgrant.KindConnectionCut, natscred.ConnectionCutUser, SystemAccount),
		place(KindStatic, "", GlobalAccount),
	)
}

type nativeBuilder struct {
	builder
	stores []nativeStore
	todays []string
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
		case !strings.HasPrefix(entry, jsSubjects):
			n.publish(to, entry, refused)
		case stream == topology.LeftoverStream:
			// It stands only on today's servers, and no table of theirs names it.
		case n.account(stream) != "":
			response, err := nativeResponse(entry)
			if err != nil {
				n.fail(err)
			}
			n.service(n.account(stream), to, entry, response)
			takesInfo = takesInfo || strings.HasPrefix(entry, jsAPI)
		case entry != infoOfTheRemovedPrivacyAnswer && !standsOnTodaysServers(stream):
			n.fail(fmt.Errorf("natslayout: %s is to call %s, and no server keeps the store %q", to, entry, stream))
		}
	}
	if takesInfo {
		n.service(StoreAccount, to, jsInfo, readResponse)
	}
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
	kept := slices.ContainsFunc(n.todays, func(subject string) bool { return natsgrant.SubjectsOverlap(subject, entry) })
	for _, st := range n.stores {
		for _, subject := range st.keeps {
			meet, ok := natsgrant.SubjectsMeet(entry, subject)
			kept = kept || ok
			if ok && !slices.ContainsFunc(refused, func(deny string) bool { return bus.SubjectContains(deny, meet) }) {
				n.service(st.account, to, meet, Response{})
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

const infoOfTheRemovedPrivacyAnswer = jsAPI + "STREAM.INFO.KV_envoy_privacy_answer"

var subjectsWithoutAStore = append(natsgrant.CatchupOperatorCalls(), natsgrant.LoginSubject, natsgrant.CatchupMoveEnds)

func todaysSubjects(stores []nativeStore) []string {
	subjects := []string{native.SessionListPrefix + ">", native.DeadLetterPrefix + ">", bus.PrivateLegionWakeSubjects()}
	captures := declaredCaptures(Inputs{})
	for _, stream := range slices.Sorted(maps.Keys(captures)) {
		if !slices.ContainsFunc(stores, func(st nativeStore) bool { return st.stream == stream }) {
			subjects = append(subjects, captures[stream]...)
		}
	}
	return subjects
}

func nativeResponse(call string) (Response, error) {
	operation := strings.TrimPrefix(call, jsAPI)
	switch {
	case strings.HasPrefix(call, jsFlow):
		return Response{}, nil
	case strings.HasPrefix(operation, "CONSUMER.MSG.NEXT."), strings.HasPrefix(operation, "DIRECT.GET.") && strings.Count(operation, ".") == 2:
		return streamedResponse, nil
	}
	if slices.ContainsFunc([]string{
		"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.MSG.DELETE.", "STREAM.PURGE.", "STREAM.CREATE.", "STREAM.UPDATE.", "STREAM.LEADER.STEPDOWN.",
		"CONSUMER.INFO.", "CONSUMER.LIST.", "CONSUMER.CREATE.", "CONSUMER.DELETE.", "CONSUMER.RESET.", "CONSUMER.LEADER.STEPDOWN.", "DIRECT.GET.",
	}, func(once string) bool { return strings.HasPrefix(operation, once) }) {
		return Response{}, nil
	}
	return Response{}, fmt.Errorf("natslayout: the layout does not know whether %s answers once or more", call)
}
