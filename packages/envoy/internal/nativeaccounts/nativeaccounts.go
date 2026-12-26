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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
// the agent-input cut), the private wake lane, and the broker's wake lane and the notice lane. The
// two lanes are captures the row adds by its held streams update, which reads the stream's
// consumers first and refuses an overlap, never subjects the listener carries: a listener's start
// adds its carried subjects with no such read, so an older listener's literal-topic consumer could
// deliver another session's wake or notice.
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
	)
}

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

// Crossing is one import of a store account's subject into a serving account, under the same
// name in both.
type Crossing struct {
	// Into is the importing account; From is the store account that exports Subject.
	Into, From string
	Subject    string
	// To is the subject Into imports Subject under, where it is not Subject itself.
	To string
	// Answers is how the service export answers, for a service import.
	Answers Answers
	// Delivered marks a stream import: the store account's own messages on Subject, such as a
	// republish, are delivered into Into. A crossing without it is a service import, whose
	// requests Into's users publish and whose answers come back to them.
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
//     of ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES, and the keys of envoy_context_records,
//     envoy_presence, envoy_session_positions and envoy_transfers;
//   - into SessionAccount, each session's sends on its direct subjects, and the live subjects
//     ENVOY_MAILBOXES republishes each session copy on, delivered;
//   - and, where placement puts envoy_context_records outside ENVOY_NOTIFICATIONS' account, the
//     Case crossings of the bucket's source (contextSource).
//
// Every publish and request whose answer comes back crosses as a service import; no stream export
// carries a write into a store account.
func Crossings(fanoutAccount string, durables []string, partitions uint32, placement Placement) []Crossing {
	crossings := fanoutCrossings(fanoutAccount, durables, partitions, placement)
	crossings = append(crossings,
		Crossing{Into: fanoutAccount, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
		Crossing{Into: RoleAccount, From: placement.Of(native.MailboxStream), Subject: native.RoleMailboxPrefix + ">"},
		Crossing{Into: RoleAccount, From: placement.Of(bus.Stream), Subject: bus.KeptTopicPrefix + "session.>"},
		Crossing{Into: RoleAccount, From: NotificationsAccount, Subject: jetStreamInfo, Ungranted: true},
	)
	for _, subject := range NotificationsSubjects() {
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
	)
	return append(crossings, contextSource(placement)...)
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
//     PrivateWakeLane; and fan-out's part of ENVOY_CONTROL, topology.ControlFanoutPrefix, lane-wide
//     as the lane's row declares and granted to no user as it stands (FanoutGrant names partition
//     0's control fence and pass subject there), with the stream's information and the
//     stored-message reads its leader answers, and none of catch-up's subjects there; and
//   - the body-free readiness report on the shared wake lane, bus.LegionWakeTopic.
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
			bus.LegionWakeTopic,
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
	crossings = append(crossings, readerCrossings(into, partitions, placement)...)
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
// alone. Its publish on bus.LegionWakeTopic carries only the body-free fanout_ready report.
func FanoutGrant(durables []string, partitions uint32) (publish, subscribe []string) {
	publish = append(subjects(fanoutCrossings(FanoutAccount, durables, partitions, nil), FanoutAccount),
		topology.ControlFanoutPrefix+"fence.0", topology.ControlFanoutPrefix+"pass", fanoutRoutes, FanoutInboxPrefix+".>", serviceImportReplies)
	return publish, []string{FanoutInboxPrefix + ".>", fanoutRoutes, listenerwire.MoveBackSubject + " " + listenerwire.MoveBackQueue}
}

const serviceImportReplies = "_R_.>"

// RoleServiceGrant is the role-service stand-in's grant: it publishes role mailbox copies and
// sender notices, the role service's writes fan-out reads or must leave alone, and takes their
// acknowledgements on nats.go's own inbox.
func RoleServiceGrant() (publish, subscribe []string) {
	return subjects(Crossings(FanoutAccount, nil, 0, nil), RoleAccount), []string{jetStreamInboxes}
}

// WriterGrant is the writer's grant: it publishes into every store it stands in for (Crossings)
// and takes the acknowledgements on nats.go's own inbox.
func WriterGrant() (publish, subscribe []string) {
	return subjects(Crossings(FanoutAccount, nil, 0, nil), ServingAccount), []string{jetStreamInboxes}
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
	// Sessions are the session users, each publishing only its own direct subjects
	// (contracts.AgentSubject) and subscribing only to its own live subjects and its own reply
	// prefixes (native.SessionLivePrefix and native.SessionInboxPrefix, then <sid>.>).
	Sessions []Session
	// Placement is the case's starting state of the stores, nil for AccountOf's.
	Placement Placement
	// MoveBackImporters are the accounts the fan-out account exports fan-out's move-back endpoint
	// (listenerwire.MoveBackSubject) to, as a service, none for no export: each an account the caller
	// declares beside the rendered ones, with its own import of the endpoint.
	MoveBackImporters []string
	// ProgressReaders are test-only progress readers, absent from the default account layout.
	ProgressReaders []ProgressReader
}

// Session is a session user of SessionAccount: its session id and public nkey.
type Session struct {
	ID, NKey string
}

// ProgressReader is a test-only identity with a subset of the progress barrier's exact reads.
type ProgressReader struct {
	NKey        string
	InboxPrefix string
	Publish     []string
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
// importers alone, and each serving account imports it under its own name. The fan-out account
// exports the move-back endpoint to layout.MoveBackImporters alone. It refuses a layout whose
// fan-out account has JetStream (ErrFanoutWithJetStream) or holds another identity.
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
	for _, name := range []string{RoleAccount, ServingAccount, SessionAccount} {
		add(name, false)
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
	place := func(name, nkey string, publish, subscribe []string) {
		a := accounts[name]
		a.users = append(a.users, UserEntry(nkey, publish, subscribe))
		a.otherUsers = true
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
		place(SessionAccount, session.NKey, []string{contracts.AgentSubject("*", session.ID)},
			[]string{native.SessionLivePrefix + session.ID + ".>", native.SessionInboxPrefix + session.ID + ".>"})
	}
	if fanout.otherUsers {
		return "", fmt.Errorf("nativeaccounts: fan-out's account %s holds another identity; fan-out's users sit there alone", fanout.name)
	}

	allCrossings := Crossings(layout.FanoutAccount, layout.Durables, layout.Partitions, layout.Placement)
	if len(layout.ProgressReaders) > 0 {
		readers := add("PROGRESS_READERS", false)
		allowed := []string{
			jetStreamAPI + "DIRECT.GET.KV_" + topology.FanoutStateBucket + ".$KV." + topology.FanoutStateBucket + ".readiness",
			jetStreamAPI + "STREAM.INFO." + bus.Stream,
			jetStreamAPI + "DIRECT.GET.KV_" + topology.FanoutStateBucket + ".$KV." + topology.FanoutStateBucket + "." + listenerwire.CheckpointKey(listenerwire.RouterSlot),
		}
		for p := range layout.Partitions {
			allowed = append(allowed, jetStreamAPI+"DIRECT.GET.KV_"+topology.FanoutStateBucket+".$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(p))
		}
		crossings := []Crossing{{Into: readers.name, From: layout.Placement.Of(bus.Stream), Subject: jetStreamInfo, Ungranted: true}}
		for _, subject := range allowed {
			from := layout.Placement.Of("KV_" + topology.FanoutStateBucket)
			if subject == jetStreamAPI+"STREAM.INFO."+bus.Stream {
				from = layout.Placement.Of(bus.Stream)
			}
			crossings = append(crossings, Crossing{Into: readers.name, From: from, Subject: subject})
		}
		for _, reader := range layout.ProgressReaders {
			for _, subject := range reader.Publish {
				if !slices.Contains(allowed, subject) {
					return "", fmt.Errorf("nativeaccounts: progress reader names a read outside its grant: %s", subject)
				}
			}
			readers.users = append(readers.users, UserEntry(reader.NKey, reader.Publish, []string{reader.InboxPrefix + ".>"}))
		}
		allCrossings = append(allCrossings, crossings...)
	}
	if err := cross(accounts, allCrossings); err != nil {
		return "", err
	}
	if len(layout.MoveBackImporters) > 0 {
		fanout.exports = append(fanout.exports, fmt.Sprintf("{ service: %q, accounts: [%s] }", listenerwire.MoveBackSubject, quoted(layout.MoveBackImporters)))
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
	return block.String(), nil
}

// cross renders crossings into accounts: one export of each subject a store account answers, to
// every account that imports it, and the same-name import of it in each.
func cross(accounts map[string]*account, crossings []Crossing) error {
	type export struct {
		from, subject string
		answers       Answers
		delivered     bool
		into          []string
	}
	var exports []*export
	for _, c := range crossings {
		from, into := accounts[c.From], accounts[c.Into]
		if from == nil || !from.jetStream || into == nil || into.jetStream != c.Case {
			return fmt.Errorf("nativeaccounts: %s crosses from %s into %s, not from a store account into a serving account, nor a case's from one store account into another", c.Subject, c.From, c.Into)
		}
		at := slices.IndexFunc(exports, func(e *export) bool { return e.from == c.From && e.subject == c.Subject })
		if at < 0 {
			exports = append(exports, &export{from: c.From, subject: c.Subject, answers: c.Answers, delivered: c.Delivered})
			at = len(exports) - 1
		}
		e := exports[at]
		if e.answers != c.Answers || e.delivered != c.Delivered {
			return fmt.Errorf("nativeaccounts: %s of %s is imported both as a stream and as a service, or answered both once and streamed", c.Subject, c.From)
		}
		if !slices.Contains(e.into, c.Into) {
			e.into = append(e.into, c.Into)
		}
		if c.Delivered {
			into.imports = append(into.imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", c.From, c.Subject))
		} else {
			into.imports = append(into.imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", c.From, c.Subject, cmp.Or(c.To, c.Subject)))
		}
	}
	for _, e := range exports {
		kind, answers := "service", ""
		if e.delivered {
			kind = "stream"
		} else if e.answers == Streamed {
			answers = `, response_type: "stream"`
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
