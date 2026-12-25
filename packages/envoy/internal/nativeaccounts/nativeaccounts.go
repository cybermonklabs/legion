// Package nativeaccounts renders the account layout of INFRA-7053 v63 that fan-out's test rig and
// the load harness run on: each store in its store account, fan-out's users alone in a
// JetStream-disabled serving account, and every crossing between them a same-name import of the
// rig's copy of INFRA-7057's layout declaration (Crossings). It imports no testing, so a test
// helper and a program render the same configuration from one definition.
package nativeaccounts

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// CopiedLayout names the layout declaration whose crossings Crossings copies.
const CopiedLayout = "INFRA-7057 spec v24"

// The store accounts, each with JetStream, holding the stores AccountOf places in it and one
// operator user that may do anything there. No import carries one store account's operations into
// another.
const (
	MailboxesAccount     = topology.MailboxesAccount
	NotificationsAccount = topology.NotificationsAccount
	PresenceAccount      = topology.PresenceAccount
	StoreAccount         = topology.StoreAccount
)

// StoreAccounts are the store accounts, in the order Accounts renders them.
var StoreAccounts = []string{MailboxesAccount, NotificationsAccount, PresenceAccount, StoreAccount}

// The serving accounts, each with JetStream disabled, whose users reach the stores only through
// their account's imports.
const (
	// FanoutAccount holds fan-out's users and no other identity.
	FanoutAccount = topology.FanoutAccount
	// RoleAccount holds the role-service stand-in.
	RoleAccount = topology.RoleAccount
	// ServingAccount holds the writer, which stands in for the services that store notifications,
	// context records, presence and positions.
	ServingAccount = topology.ServingAccount
	// SessionAccount holds the session users.
	SessionAccount = topology.SessionAccount
)

// The accounts of the mark's other writers, each with JetStream disabled, whose users reach the
// stores only through their account's imports, as INFRA-7057 spec v99 places them.
const (
	// ClientsAccount is BROKER_NATS_SERVICES' account, whose users the auth callout admits
	// (Layout.Callout), the move tool's operator entry among them.
	ClientsAccount = topology.ClientsAccount
	// EndToolAccount holds the operator's end command.
	EndToolAccount = topology.EndToolAccount
	// OwnerAccount holds RigOwner's owner: one account for each owner.
	OwnerAccount = topology.OwnerAccountPrefix + "THEOREM_SESSION"
)

// RigOwner is the owner token of the rig's default owner, which OwnerAccount holds.
const RigOwner = "theorem-session"

// OwnerAccountOf is the account that holds owner's owner: OwnerAccount for RigOwner, and, for each
// other owner of a rig (Layout.Owners), an account of its own named after its token.
func OwnerAccountOf(owner string) string {
	if owner == RigOwner {
		return OwnerAccount
	}
	return topology.OwnerAccountPrefix + strings.ToUpper(strings.ReplaceAll(owner, "-", "_"))
}

// OwnerLaneDurable is the durable on ENVOY_NOTIFICATIONS through which owner reads its lane,
// native.OwnerWakePrefix and owner, which provisioning makes and the owner never creates.
func OwnerLaneDurable(owner string) string {
	return "owner-lane-" + owner
}

// CatchupAccount is the account the rig's auth callout admits a CONNECT as user, one of catch-up's
// kinds, into: natscred.CatchupAnswerUser into ServingAccount, the account of CopiedLayout's
// Serving rows for catch-up's RPC, and, for now, natscred.CatchupStoreUser into StoreAccount, with
// JetStream, as catch-up's own rig keeps it, since CopiedLayout states no storage subjects for
// catch-up's storage account; false for any other user.
func CatchupAccount(user string) (string, bool) {
	switch user {
	case natscred.CatchupAnswerUser:
		return ServingAccount, true
	case natscred.CatchupStoreUser:
		return StoreAccount, true
	}
	return "", false
}

// catchupSessionRequests are catch-up's session verbs, envoy.catchup.v1.<verb>.session.<sid>.…,
// which SessionAccount alone imports, each session user publishing its own (SessionGrant), and
// catchupLiveFrames the live subjects on which catch-up's answering identity sends a session its
// frames.
const (
	catchupSessionRequests = native.CatchupPrefix + "*.session.>"
	catchupLiveFrames      = native.SessionLivePrefix + ">"
)

// CatchupResponseThreshold is the response threshold R of SessionAccount's import of catch-up's
// session verbs: catch-up's default (listenerwire.CatchupResponseThresholdDefaultMs), the value of
// INFRA-8632's newest approved version that INFRA-7057 spec v43 names, which the rig's catch-up
// keeps by leaving its listenerwire.CatchupResponseThresholdSetting unset.
const CatchupResponseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond

// placement is the store account of each stream that sits outside StoreAccount.
var placement = map[string]string{
	native.MailboxStream:          MailboxesAccount,
	bus.Stream:                    NotificationsAccount,
	"KV_" + native.PresenceBucket: PresenceAccount,
	// envoy_context_records sits beside ENVOY_NOTIFICATIONS, whose source stores its heads, until a
	// case moves it to StoreAccount (Placement).
	"KV_" + native.ContextRecordsBucket: NotificationsAccount,
	// ENVOY_CONTROL sits beside ENVOY_NOTIFICATIONS until CopiedLayout names its account.
	topology.ControlStream: NotificationsAccount,
}

// AccountOf is the store account that holds stream: ENVOY_MAILBOXES in MailboxesAccount,
// ENVOY_NOTIFICATIONS, ENVOY_CONTROL and envoy_context_records in NotificationsAccount,
// envoy_presence in PresenceAccount, and every other store in StoreAccount.
func AccountOf(stream string) string {
	if account, ok := placement[stream]; ok {
		return account
	}
	return StoreAccount
}

// Placement is a case's starting state of the stores: the store account of each stream it places
// in another account than AccountOf names, by stream.
type Placement map[string]string

// Of is the store account that holds stream under p.
func (p Placement) Of(stream string) string {
	if account, ok := p[stream]; ok {
		return account
	}
	return AccountOf(stream)
}

// ContextSourceAPIPrefix is the external API prefix under which the account that holds
// ENVOY_NOTIFICATIONS reaches the JetStream API of the account that holds envoy_context_records,
// where a case places them in two accounts, and ContextSourceDeliveries the deliver subjects of the
// bucket's source consumers, each envoy.context.heads.<epoch>, which cross with it.
const (
	ContextSourceAPIPrefix  = "JS.store.API"
	ContextSourceDeliveries = "envoy.context.heads.>"
)

// PublicWakeLane is the public wake lane of every project, notifications.legion.<token>.wake, and
// PrivateWakeLane its private one, private.<project>.notifications.legion.<token>.wake
// (listenerwire.ProjectWakeSubject), which the provisioning table's row of ENVOY_NOTIFICATIONS
// captures; fan-out publishes a project's wake on the lane its visibility names, and on no other
// wake subject.
var (
	PublicWakeLane  = contracts.LegionWakeSubject("*")
	PrivateWakeLane = "private.*." + PublicWakeLane
)

// NotificationsSubjects are ENVOY_NOTIFICATIONS' subjects as the provisioning table's row declares
// them: internal/bus's (bus.StreamCarriedSubjects), with the native control families (the copy
// fences, the context heads, the retirement requests, the authority and dead-letter records and
// the agent-input cut), the private wake lane, the broker's wake lane and the notice lane, and the
// mark's two families (markSubjects and ownerLanes). The broker's and the notice lane are captures
// the row adds by its held streams update, which reads the stream's consumers first and refuses an
// overlap, never subjects the listener carries: a listener's start adds its carried subjects with
// no such read, so an older listener's literal-topic consumer could deliver another session's wake
// or notice.
func NotificationsSubjects() []string {
	return append(bus.StreamCarriedSubjects(),
		native.CopyFencePrefix+">",
		native.ContextPrefix+">",
		native.RetirePrefix+">",
		native.AuthorityRecordPrefix+">",
		native.AuthorityPassSubject,
		native.AuthorityIndexSubject,
		native.DeadLetterPrefix+">",
		native.AgentInputCutSubject,
		PrivateWakeLane,
		native.BrokerWakePrefix+">",
		native.NoticePrefix+">",
		markSubjects,
		ownerLanes,
	)
}

// markSubjects are the marks, notifications.envoy.mark.owner.<owner>.<sid>, and ownerLanes the
// owner lanes, notifications.envoy.ownerwake.<owner>: ENVOY_NOTIFICATIONS' two mark families,
// which the writer stands in for no writer of. Each owner's account and ClientsAccount publish
// marks, and only fan-out's and the role service's accounts store on a lane, so neither a
// responder's reply nor another account's direct-get answer reaches one.
const (
	markSubjects = native.MarkOwnerPrefix + ">"
	ownerLanes   = native.OwnerWakePrefix + ">"
)

// FanoutInboxPrefix is the inbox prefix of fan-out's storage connections (store.InboxPrefix):
// every answer to one, JetStream's and a route request's, comes under it, the one reply family
// its grant lets it take.
const FanoutInboxPrefix = store.InboxPrefix

// fanoutRoutes are the router arm's route requests (router.RouteFamily), which a router publishes
// and a partition owner subscribes to, as fan-out's user, inside FanoutAccount.
const fanoutRoutes = router.RouteFamily

// ReaderBuckets are the buckets each partition's owner reads through a reader durable of its own
// (scan.ReaderDurable), which provisioning makes and fan-out never creates.
var ReaderBuckets = []string{native.PresenceBucket, native.PositionsBucket}

// jetStreamAPI is the prefix of every subject of JetStream's API.
const jetStreamAPI = "$JS.API."

// jetStreamInboxes is nats.go's own inbox family, where a client that sets no inbox prefix of its
// own takes its answers.
const jetStreamInboxes = "_INBOX.>"

// Answers is how a service export answers a request that crossed its import.
type Answers int

const (
	// OneAnswer is nats-server's singleton response type: the import carries one answer back and
	// then forgets the request's reply.
	OneAnswer Answers = iota
	// Streamed is nats-server's stream response type: the import carries every answer back until
	// its response threshold, as a pull's batch of messages needs.
	Streamed
)

// Crossing is one import of a store account's subject into a serving account, or of what a serving
// account's own users give into another (Served), under the same name in both.
type Crossing struct {
	// Into is the importing account; From is the account that exports Subject.
	Into, From string
	Subject    string
	// To is the subject Into imports Subject under, where it is not Subject itself.
	To string
	// Answers is how the service export answers, for a service import.
	Answers Answers
	// ResponseThreshold is the service export's response threshold, how long nats-server keeps the
	// way back for the answer to a request that crossed it; 0 for nats-server's own.
	ResponseThreshold time.Duration
	// Delivered marks a stream import: From's own messages on Subject, a store account's republish
	// or what a Served crossing's users publish, are delivered into Into. A crossing without it is a
	// service import, whose requests Into's users publish and whose answers come back to them.
	Delivered bool
	// Addition marks a crossing CopiedLayout does not declare, which the next version of that
	// declaration commits to.
	Addition bool
	// Ungranted marks an import no user of Into may publish as its subject stands: jetStreamInfo,
	// and the lane-wide import of fan-out's part of ENVOY_CONTROL, whose subjects FanoutGrant names
	// one by one.
	Ungranted bool
	// Case marks a crossing between two store accounts that a case's Placement adds: the source of
	// envoy_context_records into ENVOY_NOTIFICATIONS across accounts (contextSource).
	Case bool
	// Served marks what From's own users give, From an account with JetStream disabled: a service
	// they answer, as fan-out's users answer the move back for ClientsAccount and catch-up's
	// answering identity its session verbs for SessionAccount, or, Delivered, a stream they publish,
	// as that identity publishes its live frames.
	Served bool
	// Shared marks an import that shares its requester's identity with the exporter: nats-server
	// adds a Nats-Request-Info header naming the requester's account, user and name tag to each
	// request that crosses it.
	Shared bool
}

// jetStreamInfo is JetStream's account information request, $JS.API.INFO, which each serving
// account whose users ask JetStream anything imports from NotificationsAccount, in the form of
// INFRA-7057 spec v26, and none of whose users may publish. nats-server v2.15.4 gives an account
// with JetStream disabled a service import of every subject of JetStream's API from the system
// account, $JS.API.>, unless one of the account's own imports covers $JS.API.INFO
// (enableJetStreamInfoServiceImportOnly and serviceImportShadowed, server/jetstream.go and
// server/accounts.go); that import answers each request of the API the account's narrower imports
// also carry, 503 "JetStream not enabled for account", ahead of the store account's answer.
const jetStreamInfo = jetStreamAPI + "INFO"

// Crossings is the rig's copy of the crossings of CopiedLayout's account-layout declaration
// ("Account graph" and "Candidate allocation and concrete crossing limits"), with each store in the
// account placement names, for fan-out reading through durables, each by its canonical name, of
// ENVOY_NOTIFICATIONS and through the reader durables of partitions partitions, and fanoutAccount
// holding fan-out's users:
//
//   - fan-out's (fanoutCrossings), from the account that holds each store, and jetStreamInfo;
//   - the role-service stand-in's role mailbox copies and sender notices, into RoleAccount, and
//     jetStreamInfo;
//   - the writer's publishes into every store it stands in for, into ServingAccount: each subject
//     of ENVOY_NOTIFICATIONS but the mark's two families, and of ENVOY_MAILBOXES, and the keys of
//     envoy_context_records, envoy_presence, envoy_session_positions and envoy_transfers;
//   - into SessionAccount, each session's sends on its direct subjects, and the live subjects
//     ENVOY_MAILBOXES republishes each session copy on, delivered; and, from ServingAccount, where
//     catch-up's answering identity sits (CatchupAccount), catch-up's session verbs, with its
//     response threshold, and the live frames that identity sends, delivered (CopiedLayout's
//     "Role/catch-up RPC" and "Native live delivery" rows);
//   - the mark's other writers' (markCrossings), RigOwner's and those of owners, the rig's owners
//     beyond it (Layout.Owners), each into its own account;
//   - and, where placement puts envoy_context_records outside ENVOY_NOTIFICATIONS' account, the
//     Case crossings of the bucket's source (contextSource).
//
// Every publish and request whose answer comes back crosses as a service import; no stream export
// carries a write into a store account.
func Crossings(fanoutAccount string, durables []string, partitions uint32, placement Placement, owners ...string) []Crossing {
	crossings := fanoutCrossings(fanoutAccount, durables, partitions, placement)
	crossings = append(crossings,
		Crossing{Into: fanoutAccount, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
		Crossing{Into: RoleAccount, From: placement.Of(native.MailboxStream), Subject: native.RoleMailboxPrefix + ">"},
		Crossing{Into: RoleAccount, From: placement.Of(bus.Stream), Subject: bus.KeptTopicPrefix + "session.>"},
		Crossing{Into: RoleAccount, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
	)
	for _, subject := range NotificationsSubjects() {
		if subject == markSubjects || subject == ownerLanes {
			continue
		}
		crossings = append(crossings, Crossing{Into: ServingAccount, From: placement.Of(bus.Stream), Subject: subject})
	}
	for _, subject := range topology.MailboxFixedSettings().Stream.Subjects {
		crossings = append(crossings, Crossing{Into: ServingAccount, From: placement.Of(native.MailboxStream), Subject: subject})
	}
	for _, bucket := range []string{native.ContextRecordsBucket, native.PresenceBucket, native.PositionsBucket, native.TransfersBucket} {
		crossings = append(crossings, Crossing{Into: ServingAccount, From: placement.Of("KV_" + bucket), Subject: "$KV." + bucket + ".>"})
	}
	crossings = append(crossings,
		Crossing{Into: SessionAccount, From: placement.Of(bus.Stream), Subject: contracts.AgentTopicPrefix + ">"},
		Crossing{Into: SessionAccount, From: placement.Of(native.MailboxStream), Subject: native.SessionLivePrefix + ">", Delivered: true},
		// INFRA-7057 spec v43's row (its line 441), which adds catch-up's response threshold R to v24's.
		Crossing{Into: SessionAccount, From: ServingAccount, Subject: catchupSessionRequests, Served: true, ResponseThreshold: CatchupResponseThreshold},
		Crossing{Into: SessionAccount, From: ServingAccount, Subject: catchupLiveFrames, Delivered: true, Served: true},
	)
	crossings = append(crossings, markCrossings(fanoutAccount, placement, owners)...)
	return append(crossings, contextSource(placement)...)
}

// The streams of the mark's two buckets, and the subjects of the end keys of every owner, each
// end.<owner>.<sid>, and of the operator's, each with native.EndOperatorSuffix.
const (
	marksStream     = "KV_" + native.MarksBucket
	endsStream      = "KV_" + native.EndsBucket
	ownerEndKeys    = "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + "*.*"
	operatorEndKeys = ownerEndKeys + native.EndOperatorSuffix
)

// markCrossings are the crossings of the mark's writers other than fan-out, each an Addition, as
// INFRA-7057 spec v99 has them:
//
//   - into RoleAccount, its stores on every owner lane and its reads of envoy_session_marks at the
//     stream's leader;
//   - into each owner's account (OwnerAccountOf), RigOwner's and each of owners', that owner's marks
//     and end keys, each by its owner's subjects alone, the information and the pulls of its lane
//     durable (OwnerLaneDurable), whose batches stream back, with their acknowledgements in both of
//     nats-server's forms, and jetStreamInfo;
//   - into EndToolAccount, the operator's end keys, its one import;
//   - into ClientsAccount, the move back from fanoutAccount, Served and Shared so fan-out reads who
//     sent each request, and every owner's marks and end keys and the operator's, so a forged mark
//     or end of a CLIENTS client is stored and only fan-out's reader rules judge it, unlike the
//     spec's Decision 3.
func markCrossings(fanoutAccount string, placement Placement, owners []string) []Crossing {
	notifications, ends := placement.Of(bus.Stream), placement.Of(endsStream)
	crossings := []Crossing{
		{Into: RoleAccount, From: notifications, Subject: ownerLanes},
		{Into: RoleAccount, From: placement.Of(marksStream), Subject: jetStreamAPI + "STREAM.MSG.GET." + marksStream},
	}
	for _, owner := range append([]string{RigOwner}, owners...) {
		into, durable := OwnerAccountOf(owner), bus.Stream+"."+OwnerLaneDurable(owner)
		crossings = append(crossings,
			Crossing{Into: into, From: notifications, Subject: native.MarkOwnerPrefix + owner + ".*"},
			Crossing{Into: into, From: ends, Subject: "$KV." + native.EndsBucket + "." + native.EndKeyPrefix + owner + ".*"},
			Crossing{Into: into, From: notifications, Subject: jetStreamAPI + "CONSUMER.INFO." + durable},
			Crossing{Into: into, From: notifications, Subject: jetStreamAPI + "CONSUMER.MSG.NEXT." + durable, Answers: Streamed},
			Crossing{Into: into, From: notifications, Subject: "$JS.ACK." + durable + ".>"},
			Crossing{Into: into, From: notifications, Subject: "$JS.ACK.*.*." + durable + ".>"},
			Crossing{Into: into, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
		)
	}
	crossings = append(crossings,
		Crossing{Into: EndToolAccount, From: ends, Subject: operatorEndKeys},
		Crossing{Into: ClientsAccount, From: fanoutAccount, Subject: listenerwire.MoveBackSubject, Served: true, Shared: true},
		Crossing{Into: ClientsAccount, From: notifications, Subject: markSubjects},
		Crossing{Into: ClientsAccount, From: ends, Subject: ownerEndKeys},
		Crossing{Into: ClientsAccount, From: ends, Subject: operatorEndKeys},
	)
	for i := range crossings {
		crossings[i].Addition = true
	}
	return crossings
}

// ClientsHeldStream is a case's own stream in StoreAccount whose direct gets a case's layout gives
// ClientsAccount (Layout.ClientsDirectGet): a CLIENTS client fetches a message stored there with
// the answer aimed at a subject CLIENTS imports, a mark subject, an end key or the move back, which
// only fan-out's reader rules then judge, a layout unlike the spec's Decision 3.
const ClientsHeldStream = "CLIENTS_HELD"

// clientsDirectGets are ClientsAccount's crossings of ClientsHeldStream's direct gets from
// StoreAccount, by subject and by a request's body, which only a case's layout adds, and
// jetStreamInfo, without which nats-server's own import of JetStream's API into an account with
// JetStream disabled answers each direct get first; and its imports by name of literal, each a
// mark subject or an end key, from the account placement puts its store in, beside its wildcard
// imports of their families, since nats-server carries a direct get's answer on through a
// wildcard import under the subject the answer crossed back on, _R_.…, which no stream holds, and
// through a literal import under that import's own subject.
func clientsDirectGets(placement Placement, literal []string) []Crossing {
	get := jetStreamAPI + "DIRECT.GET." + ClientsHeldStream
	crossings := []Crossing{
		{Into: ClientsAccount, From: StoreAccount, Subject: get},
		{Into: ClientsAccount, From: StoreAccount, Subject: get + ".>"},
		{Into: ClientsAccount, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
	}
	for _, subject := range literal {
		from := placement.Of(bus.Stream)
		if strings.HasPrefix(subject, "$KV."+native.EndsBucket+".") {
			from = placement.Of(endsStream)
		}
		crossings = append(crossings, Crossing{Into: ClientsAccount, From: from, Subject: subject})
	}
	return crossings
}

// contextSource are the Case crossings of ENVOY_NOTIFICATIONS' source of envoy_context_records
// where placement puts the two in different accounts, none otherwise: the bucket's account's
// JetStream API, which the source's consumer and its flow control are reached through, under
// ContextSourceAPIPrefix, and the deliveries of the source's consumers, ContextSourceDeliveries.
func contextSource(placement Placement) []Crossing {
	notifications, records := placement.Of(bus.Stream), placement.Of("KV_"+native.ContextRecordsBucket)
	if notifications == records {
		return nil
	}
	return []Crossing{
		{Into: notifications, From: records, Subject: jetStreamAPI + ">", To: ContextSourceAPIPrefix + ".>", Case: true},
		{Into: notifications, From: records, Subject: ContextSourceDeliveries, Delivered: true, Case: true},
	}
}

// fanoutCrossings are fan-out's crossings into fanoutAccount, each the least its writes and reads
// need:
//
//   - session copies and markers, and mailbox fences, into ENVOY_MAILBOXES, and copy fences,
//     retirement requests, authority changes and pass records into ENVOY_NOTIFICATIONS;
//   - the information and the stored-message reads a stream's leader answers, of both streams;
//   - the information and next-message requests of each of its durables, whose batches stream
//     back, and their acknowledgements, in both of nats-server's acknowledgement subject forms;
//   - the stored-message reads of envoy_context_records' stream at its leader, by which the
//     head-record adapter reads a context's authority parts and topic texts, the stream's
//     information, the conditional writes of its head keys, h.<sid>.<ctx>, which fan-out makes for
//     a registration's confirmation alone, and the put of the sync key, h.sync, by which a
//     partition's owner waits for the bucket's source to land, and no other key of the bucket;
//   - its reads of envoy_presence and envoy_session_positions (readerCrossings);
//   - envoy_fanout's writes (compare-and-set puts and atomic batches), direct gets, information and
//     the stored-message reads its leader answers; the liveness bucket's writes, direct gets,
//     information and leader-answered stored-message reads; and the direct gets and information of
//     envoy_private_projects;
//   - and, each an Addition: deletes of single messages of ENVOY_MAILBOXES, by sequence, for the
//     mailbox-fence versions it replaces, and none of ENVOY_NOTIFICATIONS, whose copy-fence versions
//     leave by age; a project's wake on its public lane, PublicWakeLane, and on its private one,
//     PrivateWakeLane; fan-out's part of ENVOY_CONTROL, topology.ControlFanoutPrefix, lane-wide
//     as the lane's row declares and granted to no user as it stands (FanoutGrant names partition
//     0's control fence and pass subject there), with the stream's information and the
//     stored-message reads its leader answers, and none of catch-up's subjects there; and the
//     mark's: its answers and wakes on every owner lane, envoy_session_marks' writes, direct gets,
//     information, leader-answered stored-message reads and deletes of single messages by
//     sequence, envoy_session_ends' information, leader-answered stored-message reads and deletes,
//     and its reads through each partition's end durable (endReaderCrossings); it reads the marks
//     through its durables of ENVOY_NOTIFICATIONS and publishes none. No crossing carries its
//     publish to the shared wake lane, bus.LegionWakeTopic.
func fanoutCrossings(into string, durables []string, partitions uint32, placement Placement) []Crossing {
	notifications, mailboxes, control := bus.Stream, native.MailboxStream, topology.ControlStream
	contextRecords := "KV_" + native.ContextRecordsBucket
	state := "KV_" + topology.FanoutStateBucket
	liveness := "KV_" + topology.FanoutLivenessBucket
	privateProjects := "KV_" + bus.PrivateProjectsBucket
	from := func(stream string, answers Answers, subjects ...string) []Crossing {
		out := make([]Crossing, len(subjects))
		for i, subject := range subjects {
			out[i] = Crossing{Into: into, From: placement.Of(stream), Subject: subject, Answers: answers}
		}
		return out
	}
	added := func(crossings []Crossing) []Crossing {
		for i := range crossings {
			crossings[i].Addition = true
		}
		return crossings
	}
	crossings := slices.Concat(
		from(mailboxes, OneAnswer,
			native.SessionMailboxPrefix+">",
			native.MailboxFencePrefix+">",
			jetStreamAPI+"STREAM.INFO."+mailboxes,
			jetStreamAPI+"STREAM.MSG.GET."+mailboxes,
		),
		from(notifications, OneAnswer,
			native.CopyFencePrefix+">",
			native.RetirePrefix+">",
			native.AuthorityRecordPrefix+">",
			native.AuthorityPassSubject,
			native.AuthorityIndexSubject,
			jetStreamAPI+"STREAM.INFO."+notifications,
			jetStreamAPI+"STREAM.MSG.GET."+notifications,
		),
		added(from(mailboxes, OneAnswer, jetStreamAPI+"STREAM.MSG.DELETE."+mailboxes)),
		added(from(notifications, OneAnswer,
			PublicWakeLane,
			PrivateWakeLane,
		)),
		added([]Crossing{{Into: into, From: placement.Of(control), Subject: topology.ControlFanoutPrefix + ">", Answers: OneAnswer, Ungranted: true}}),
		added(from(control, OneAnswer,
			jetStreamAPI+"STREAM.INFO."+control,
			jetStreamAPI+"STREAM.MSG.GET."+control,
		)),
		from(contextRecords, OneAnswer,
			jetStreamAPI+"STREAM.MSG.GET."+contextRecords,
			jetStreamAPI+"STREAM.INFO."+contextRecords,
			"$KV."+native.ContextRecordsBucket+"."+native.ContextHeadKeyToken+".*.*",
			native.ContextSyncKeySubject,
		),
	)
	for _, durable := range durables {
		crossings = slices.Concat(crossings,
			from(notifications, OneAnswer, jetStreamAPI+"CONSUMER.INFO."+notifications+"."+durable),
			from(notifications, Streamed, jetStreamAPI+"CONSUMER.MSG.NEXT."+notifications+"."+durable),
			// nats-server's acknowledgement subject, $JS.ACK.<stream>.<consumer>.…, and the form its
			// ack format v2 feature flag turns on, which puts the domain and the account's hash first.
			from(notifications, OneAnswer,
				"$JS.ACK."+notifications+"."+durable+".>",
				"$JS.ACK.*.*."+notifications+"."+durable+".>",
			),
		)
	}
	crossings = slices.Concat(crossings,
		readerCrossings(into, partitions, placement),
		added(from(notifications, OneAnswer, ownerLanes)),
		added(from(marksStream, OneAnswer,
			"$KV."+native.MarksBucket+".>",
			jetStreamAPI+"DIRECT.GET."+marksStream+".>",
			jetStreamAPI+"STREAM.INFO."+marksStream,
			jetStreamAPI+"STREAM.MSG.GET."+marksStream,
			jetStreamAPI+"STREAM.MSG.DELETE."+marksStream,
		)),
		added(from(marksStream, Streamed, jetStreamAPI+"DIRECT.GET."+marksStream)),
		added(from(endsStream, OneAnswer,
			jetStreamAPI+"STREAM.INFO."+endsStream,
			jetStreamAPI+"STREAM.MSG.GET."+endsStream,
			jetStreamAPI+"STREAM.MSG.DELETE."+endsStream,
		)),
		endReaderCrossings(into, partitions, placement),
	)
	return slices.Concat(crossings,
		from(state, OneAnswer,
			"$KV."+topology.FanoutStateBucket+".>",
			jetStreamAPI+"DIRECT.GET."+state+".>",
			jetStreamAPI+"STREAM.INFO."+state,
			jetStreamAPI+"STREAM.MSG.GET."+state,
		),
		from(state, Streamed, jetStreamAPI+"DIRECT.GET."+state),
		from(liveness, OneAnswer,
			"$KV."+topology.FanoutLivenessBucket+".>",
			jetStreamAPI+"DIRECT.GET."+liveness,
			jetStreamAPI+"DIRECT.GET."+liveness+".>",
			jetStreamAPI+"STREAM.INFO."+liveness,
		),
		added(from(liveness, OneAnswer, jetStreamAPI+"STREAM.MSG.GET."+liveness)),
		from(privateProjects, OneAnswer,
			jetStreamAPI+"DIRECT.GET."+privateProjects,
			jetStreamAPI+"DIRECT.GET."+privateProjects+".>",
			jetStreamAPI+"STREAM.INFO."+privateProjects,
		),
	)
}

// readerCrossings are fan-out's reads of envoy_presence and envoy_session_positions through the
// reader durable of each partition below partitions (scan.ReaderDurable), from the account that
// holds each bucket: the bucket stream's information, each durable's pulls, whose batches stream
// back, and, each an Addition, its information and its resets. Its durables take no
// acknowledgement, so no acknowledgement subject crosses, and fan-out creates none of them, so no
// consumer create does.
func readerCrossings(into string, partitions uint32, placement Placement) []Crossing {
	var out []Crossing
	for _, bucket := range ReaderBuckets {
		stream := "KV_" + bucket
		from := placement.Of(stream)
		out = append(out, Crossing{Into: into, From: from, Subject: jetStreamAPI + "STREAM.INFO." + stream})
		for p := range partitions {
			durable := stream + "." + scan.ReaderDurable(bucket, p)
			out = append(out,
				Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.INFO." + durable, Addition: true},
				Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.MSG.NEXT." + durable, Answers: Streamed},
				Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.RESET." + durable, Addition: true},
			)
		}
	}
	return out
}

// endReaderCrossings are fan-out's reads of envoy_session_ends through the end durable of each
// partition below partitions (scan.EndReaderConsumerConfig), each an Addition: its information,
// its pulls, whose batches stream back, and its resets, as readerCrossings has them for the reader
// durables.
func endReaderCrossings(into string, partitions uint32, placement Placement) []Crossing {
	var out []Crossing
	from := placement.Of(endsStream)
	for p := range partitions {
		durable := endsStream + "." + scan.EndReaderConsumerConfig(p).Durable
		out = append(out,
			Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.INFO." + durable, Addition: true},
			Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.MSG.NEXT." + durable, Answers: Streamed, Addition: true},
			Crossing{Into: into, From: from, Subject: jetStreamAPI + "CONSUMER.RESET." + durable, Addition: true},
		)
	}
	return out
}

// subjects are the subjects of crossings into account that its users may publish.
func subjects(crossings []Crossing, account string) []string {
	var out []string
	for _, c := range crossings {
		if c.Into == account && !c.Ungranted {
			out = append(out, c.Subject)
		}
	}
	return out
}

// FanoutGrant is the grant of each of fan-out's users, reading through durables of
// ENVOY_NOTIFICATIONS and the reader durables of partitions partitions: it publishes each subject of
// its crossings (fanoutCrossings), partition 0's control fence and pass subject in ENVOY_CONTROL,
// each by its literal subject under the lane-wide import of fan-out's part of that stream, the
// router arm's route requests, each partition's retire route among them (scan.RetireSubject), and
// their answers, under FanoutInboxPrefix, which stay inside its account, and the answers of its
// move-back endpoint under _R_., where nats-server sends the reply of a request that crossed an
// account's import; and it subscribes to its own inbox prefix, to the route requests and to the
// move-back endpoint, listenerwire.MoveBackSubject, in its queue group, listenerwire.MoveBackQueue,
// alone.
func FanoutGrant(durables []string, partitions uint32) (publish, subscribe []string) {
	publish = append(subjects(fanoutCrossings(FanoutAccount, durables, partitions, nil), FanoutAccount),
		topology.ControlFanoutPrefix+"fence.0", topology.ControlFanoutPrefix+"pass", fanoutRoutes, FanoutInboxPrefix+".>", serviceImportReplies)
	return publish, []string{FanoutInboxPrefix + ".>", fanoutRoutes, listenerwire.MoveBackSubject + " " + listenerwire.MoveBackQueue}
}

// serviceImportReplies are the replies nats-server gives the requests that cross a service import,
// which the exporter's users answer on.
const serviceImportReplies = "_R_.>"

// OwnerGrant is the grant of owner's stand-in, RigOwner or one of a layout's Owners: it publishes
// each subject of its crossings (markCrossings), owner's marks and end keys and its lane durable's
// pulls and acknowledgements, and takes their answers on nats.go's own inbox.
func OwnerGrant(owner string) (publish, subscribe []string) {
	var others []string
	if owner != RigOwner {
		others = []string{owner}
	}
	return subjects(Crossings(FanoutAccount, nil, 0, nil, others...), OwnerAccountOf(owner)), []string{jetStreamInboxes}
}

// EndToolGrant is the operator stand-in's grant: it puts operators' end keys, and takes their
// acknowledgements on nats.go's own inbox.
func EndToolGrant() (publish, subscribe []string) {
	return subjects(Crossings(FanoutAccount, nil, 0, nil), EndToolAccount), []string{jetStreamInboxes}
}

// ClientsGrant is the grant the rig's auth callout gives each CLIENTS client it admits: it
// publishes each subject of its crossings (markCrossings), the move back and every mark and end
// key, and, with directGet, a case's direct gets of ClientsHeldStream (Layout.ClientsDirectGet),
// and takes their answers on nats.go's own inbox.
func ClientsGrant(directGet bool) (publish, subscribe []string) {
	crossings := Crossings(FanoutAccount, nil, 0, nil)
	if directGet {
		crossings = append(crossings, clientsDirectGets(nil, nil)...)
	}
	return subjects(crossings, ClientsAccount), []string{jetStreamInboxes}
}

// RoleServiceGrant is the role-service stand-in's grant: it publishes role mailbox copies and
// sender notices, the role service's writes fan-out reads or must leave alone, its stores on the
// owner lanes and its reads of envoy_session_marks at the stream's leader, and takes their answers
// on nats.go's own inbox.
func RoleServiceGrant() (publish, subscribe []string) {
	return subjects(Crossings(FanoutAccount, nil, 0, nil), RoleAccount), []string{jetStreamInboxes}
}

// WriterGrant is the writer's grant: it publishes into every store it stands in for (Crossings)
// and takes the acknowledgements on nats.go's own inbox.
func WriterGrant() (publish, subscribe []string) {
	return subjects(Crossings(FanoutAccount, nil, 0, nil), ServingAccount), []string{jetStreamInboxes}
}

// SessionGrant is the grant of session sid's user: it publishes its own direct subjects
// (contracts.AgentSubject) and its own catch-up session verbs, envoy.catchup.v1.*.session.<sid>.>,
// which it sends through SessionAccount's import, and subscribes only to its own live subjects and
// its own reply prefixes (native.SessionLivePrefix and native.SessionInboxPrefix, then <sid>.>).
func SessionGrant(sid string) (publish, subscribe []string) {
	return []string{contracts.AgentSubject("*", sid), strings.TrimSuffix(catchupSessionRequests, ">") + sid + ".>"},
		[]string{native.SessionLivePrefix + sid + ".>", native.SessionInboxPrefix + sid + ".>"}
}

// Layout is the users of the accounts, each by its public nkey.
type Layout struct {
	// FanoutAccount is the account fan-out's users sit in: FanoutAccount, which Accounts declares
	// with JetStream disabled and no other user. Accounts refuses a layout that names a store
	// account or another serving account.
	FanoutAccount string
	// Durables are the names of fan-out's durables on ENVOY_NOTIFICATIONS, by their canonical
	// names: a scan arm's one for each partition, or the router's one.
	Durables []string
	// Partitions is the partition count whose reader durables of envoy_presence and
	// envoy_session_positions fan-out reads through (readerCrossings).
	Partitions uint32
	// Fanout are fan-out's users, each held to FanoutGrant.
	Fanout []string
	// RoleService is the role-service stand-in, held to RoleServiceGrant, or "" for none.
	RoleService string
	// Writer is the writer, held to WriterGrant.
	Writer string
	// Operators are the operator users, one for each of StoreAccounts, by account: each may
	// publish and subscribe to anything in its own account.
	Operators map[string]string
	// Ready may only ask JetStream for StoreAccount's information: the user a check that every
	// server's JetStream answers connects as.
	Ready string
	// Sessions are the session users, each held to SessionGrant.
	Sessions []Session
	// Owner is the owner stand-in of RigOwner, in OwnerAccount, held to OwnerGrant, or "" for none.
	Owner string
	// Owners are the stand-ins of the rig's owners beyond RigOwner, each in its own account
	// (OwnerAccountOf), held to OwnerGrant of its token.
	Owners []Owner
	// EndTool is the operator stand-in, in EndToolAccount, held to EndToolGrant, or "" for none.
	EndTool string
	// Callout is the auth callout, nil for none, which admits each of its users: into ClientsAccount,
	// or, a CONNECT as one of catch-up's kinds, into its CatchupAccount.
	Callout *Callout
	// Placement is the case's starting state of the stores, nil for AccountOf's.
	Placement Placement
	// ClientsDirectGet, which only a case of a forged direct-get answer sets, adds ClientsAccount's
	// direct gets of ClientsHeldStream to the crossings, with its imports by name of each of
	// ClientsLiteral, a mark subject or an end key a forged answer is aimed at (clientsDirectGets).
	ClientsDirectGet bool
	ClientsLiteral   []string
	// Listeners are the listener entries of BROKER_NATS_SERVICES the layout's callout admits into
	// ClientsAccount, whose imports of what their grants use of the stores it renders
	// (ListenerCrossings).
	Listeners []ListenerEntry
}

// Callout is the auth callout: Issuer, the account key that signs its answers, XKey, the curve key
// each server seals its requests to, and Service, the user its service connects as, in
// ClientsAccount, which publishes its answers and takes the servers' requests alone.
type Callout struct {
	Issuer, XKey, Service string
}

// Session is a session user of SessionAccount: its session id and public nkey.
type Session struct {
	ID, NKey string
}

// Owner is an owner stand-in of a layout beyond RigOwner's: its owner token and public nkey.
type Owner struct {
	Token, NKey string
}

// account is one account of a rendered layout.
type account struct {
	name             string
	jetStream        bool
	users            []string
	exports, imports []string
	// otherUsers is set once the account holds a user that is none of fan-out's.
	otherUsers bool
}

// ErrFanoutWithJetStream is wrapped by Accounts' refusal of a layout that puts fan-out's users in
// an account with JetStream, where a client may have JetStream store an answer on a captured
// subject.
var ErrFanoutWithJetStream = errors.New("nativeaccounts: fan-out's users sit in an account with JetStream")

// Accounts is the accounts block of layout: each of StoreAccounts with JetStream, holding its
// operator, StoreAccount also the ready user, and each serving account with JetStream disabled
// holding its users, fan-out's in layout.FanoutAccount alone. The accounts cross only through
// Crossings: each store account exports each subject a serving account imports from it, to those
// importers alone, and each serving account imports it under its own name, ClientsAccount also
// what the grants of layout.Listeners use of the stores (ListenerCrossings). With layout.Callout,
// an authorization block follows, whose auth callout admits every client that is none of the
// layout's users, which it lists as its auth users: into ClientsAccount, or, as one of catch-up's
// kinds, into its CatchupAccount. It refuses a layout whose fan-out account has JetStream
// (ErrFanoutWithJetStream) or holds another identity, one with a listener entry whose machine id
// Cipher refuses in BROKER_NATS_SERVICES (natsgrant.ServiceMachineID), and one with a crossing
// cross refuses.
func Accounts(layout Layout) (string, error) {
	if len(layout.Fanout) == 0 {
		return "", errors.New("nativeaccounts: a layout names no fan-out user")
	}
	if layout.Writer == "" || layout.Ready == "" {
		return "", errors.New("nativeaccounts: a layout's writer and ready users each need an nkey")
	}
	accounts := map[string]*account{}
	var order []string
	add := func(name string, jetStream bool) *account {
		a := &account{name: name, jetStream: jetStream}
		accounts[name] = a
		order = append(order, name)
		return a
	}
	for _, name := range StoreAccounts {
		a := add(name, true)
		operator := layout.Operators[name]
		if operator == "" {
			return "", fmt.Errorf("nativeaccounts: a layout names no operator of %s", name)
		}
		a.users = append(a.users, fmt.Sprintf("{ nkey: %q }", operator))
		a.otherUsers = true
	}
	accounts[StoreAccount].users = append(accounts[StoreAccount].users,
		UserEntry(layout.Ready, []string{jetStreamAPI + "INFO"}, []string{jetStreamInboxes}))
	static := []string{layout.Ready}
	for _, account := range StoreAccounts {
		static = append(static, layout.Operators[account])
	}
	for _, name := range []string{RoleAccount, ServingAccount, SessionAccount, OwnerAccount, EndToolAccount, ClientsAccount} {
		add(name, false)
	}
	var owners []string
	for _, o := range layout.Owners {
		if _, err := native.MarkSubject(o.Token, "ses_owner"); err != nil || accounts[OwnerAccountOf(o.Token)] != nil {
			return "", fmt.Errorf("nativeaccounts: %q is no owner token of a further owner of the layout", o.Token)
		}
		add(OwnerAccountOf(o.Token), false)
		owners = append(owners, o.Token)
	}
	fanout, ok := accounts[layout.FanoutAccount]
	switch {
	case !ok:
		fanout = add(layout.FanoutAccount, false)
	case fanout.jetStream:
		return "", fmt.Errorf("%w: %s has JetStream; fan-out sits alone in a serving account with JetStream disabled", ErrFanoutWithJetStream, layout.FanoutAccount)
	}
	publish, subscribe := FanoutGrant(layout.Durables, layout.Partitions)
	for _, nkey := range layout.Fanout {
		fanout.users = append(fanout.users, UserEntry(nkey, publish, subscribe))
	}
	static = append(static, layout.Fanout...)
	place := func(name, nkey string, publish, subscribe []string) {
		a := accounts[name]
		a.users = append(a.users, UserEntry(nkey, publish, subscribe))
		a.otherUsers = true
		static = append(static, nkey)
	}
	if layout.RoleService != "" {
		publish, subscribe := RoleServiceGrant()
		place(RoleAccount, layout.RoleService, publish, subscribe)
	}
	writerPublish, writerSubscribe := WriterGrant()
	place(ServingAccount, layout.Writer, writerPublish, writerSubscribe)
	for _, session := range layout.Sessions {
		if !native.ValidNativeSessionID(session.ID) {
			return "", fmt.Errorf("nativeaccounts: %q is not a session id of the native path", session.ID)
		}
		publish, subscribe := SessionGrant(session.ID)
		place(SessionAccount, session.NKey, publish, subscribe)
	}
	if layout.Owner != "" {
		publish, subscribe := OwnerGrant(RigOwner)
		place(OwnerAccount, layout.Owner, publish, subscribe)
	}
	for _, o := range layout.Owners {
		publish, subscribe := OwnerGrant(o.Token)
		place(OwnerAccountOf(o.Token), o.NKey, publish, subscribe)
	}
	if layout.EndTool != "" {
		publish, subscribe := EndToolGrant()
		place(EndToolAccount, layout.EndTool, publish, subscribe)
	}
	if layout.Callout != nil {
		place(ClientsAccount, layout.Callout.Service, []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"})
	}
	if fanout.otherUsers {
		return "", fmt.Errorf("nativeaccounts: fan-out's account %s holds another identity; fan-out's users sit there alone", fanout.name)
	}

	for _, entry := range layout.Listeners {
		if !natsgrant.ServiceMachineID(entry.MachineID) {
			return "", fmt.Errorf("nativeaccounts: %q is no machine id of a listener entry of BROKER_NATS_SERVICES", entry.MachineID)
		}
	}
	crossings := Crossings(layout.FanoutAccount, layout.Durables, layout.Partitions, layout.Placement, owners...)
	crossings = append(crossings, ListenerCrossings(layout.Placement, layout.Listeners...)...)
	if layout.ClientsDirectGet {
		for _, c := range clientsDirectGets(layout.Placement, layout.ClientsLiteral) {
			// The listener's rows import JetStream's account information into ClientsAccount already,
			// and nats-server forwards a request once for each import it matches.
			if !slices.ContainsFunc(crossings, func(other Crossing) bool { return other.Into == c.Into && other.Subject == c.Subject }) {
				crossings = append(crossings, c)
			}
		}
	}
	if err := cross(accounts, crossings); err != nil {
		return "", err
	}
	var block strings.Builder
	block.WriteString("accounts {\n")
	for _, name := range order {
		a := accounts[name]
		jetStream := "disabled"
		if a.jetStream {
			jetStream = "enabled"
		}
		fmt.Fprintf(&block, "  %q {\n    jetstream: %s\n    users = [\n      %s\n    ]\n", a.name, jetStream, strings.Join(a.users, "\n      "))
		for _, section := range []struct {
			name  string
			items []string
		}{{"exports", a.exports}, {"imports", a.imports}} {
			if len(section.items) > 0 {
				fmt.Fprintf(&block, "    %s: [\n      %s\n    ]\n", section.name, strings.Join(section.items, "\n      "))
			}
		}
		block.WriteString("  }\n")
	}
	block.WriteString("}\n")
	if layout.Callout != nil {
		fmt.Fprintf(&block, "authorization {\n  auth_callout {\n    issuer: %q\n    account: %q\n    auth_users: [%s]\n    xkey: %q\n  }\n}\n",
			layout.Callout.Issuer, ClientsAccount, quoted(static), layout.Callout.XKey)
	}
	return block.String(), nil
}

// cross renders crossings into accounts: one export of each subject a store account, or a Served
// crossing's serving account, answers or publishes, to every account that imports it, with its
// response threshold where the crossing names one, and the same-name import of it in each, shared
// where the crossing is Shared. It refuses every crossing that is none of a store account's into a
// serving account, a case's from one store account into another, or a Served one from one serving
// account into another, naming each it refuses.
func cross(accounts map[string]*account, crossings []Crossing) error {
	type export struct {
		from, subject string
		answers       Answers
		threshold     time.Duration
		delivered     bool
		into          []string
	}
	var exports []*export
	var refused []error
	for _, c := range crossings {
		from, into := accounts[c.From], accounts[c.Into]
		stored := from != nil && from.jetStream && into != nil && into.jetStream == c.Case && !c.Served
		served := from != nil && !from.jetStream && into != nil && !into.jetStream && c.Served
		if !stored && !served {
			refused = append(refused, fmt.Errorf("nativeaccounts: %s crosses from %s into %s, not from a store account into a serving account, nor a case's from one store account into another, nor what one serving account's users give another", c.Subject, c.From, c.Into))
			continue
		}
		at := slices.IndexFunc(exports, func(e *export) bool { return e.from == c.From && e.subject == c.Subject })
		if at < 0 {
			exports = append(exports, &export{from: c.From, subject: c.Subject, answers: c.Answers, threshold: c.ResponseThreshold, delivered: c.Delivered})
			at = len(exports) - 1
		}
		e := exports[at]
		if e.answers != c.Answers || e.delivered != c.Delivered || e.threshold != c.ResponseThreshold {
			return fmt.Errorf("nativeaccounts: %s of %s is imported both as a stream and as a service, answered both once and streamed, or under two response thresholds", c.Subject, c.From)
		}
		if !slices.Contains(e.into, c.Into) {
			e.into = append(e.into, c.Into)
		}
		share := ""
		if c.Shared {
			share = ", share: true"
		}
		if c.Delivered {
			into.imports = append(into.imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", c.From, c.Subject))
		} else {
			into.imports = append(into.imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q%s }", c.From, c.Subject, cmp.Or(c.To, c.Subject), share))
		}
	}
	if len(refused) > 0 {
		return errors.Join(refused...)
	}
	for _, e := range exports {
		kind, answers := "service", ""
		if e.delivered {
			kind = "stream"
		} else if e.answers == Streamed {
			answers = `, response_type: "stream"`
		}
		if e.threshold > 0 && !e.delivered {
			answers += fmt.Sprintf(", response_threshold: %q", e.threshold.String())
		}
		accounts[e.from].exports = append(accounts[e.from].exports,
			fmt.Sprintf("{ %s: %q, accounts: [%s]%s }", kind, e.subject, quoted(e.into), answers))
	}
	return nil
}

// UserEntry is one nkey user of a configuration, with its grant.
func UserEntry(nkey string, publish, subscribe []string) string {
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }",
		nkey, quoted(publish), quoted(subscribe))
}

func quoted(subjects []string) string {
	out := make([]string, len(subjects))
	for index, subject := range subjects {
		out[index] = fmt.Sprintf("%q", subject)
	}
	return strings.Join(out, ", ")
}
