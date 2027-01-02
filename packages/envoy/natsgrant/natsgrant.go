package natsgrant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

type Permissions struct {
	Publish, Subscribe         []string
	PublishDeny, SubscribeDeny []string
}

const (
	jsAPI      = "$JS.API."
	jsAck      = "$JS.ACK."
	jsFlow     = "$JS.FC."
	kvStream   = "KV_"
	kvSubjects = "$KV."
)

const inboxes = nats.InboxPrefix + ">"

const resumeLane = bus.SessionResumeSubjectPrefix + ">"

func listenerGrant(machineID string) Permissions {
	durable := bus.ListenerDurable(machineID)
	publish := []string{
		bus.NotificationTopicPrefix + ">",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.CREATE." + bus.Stream,
		jsAPI + "STREAM.UPDATE." + bus.Stream,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		jsAPI + "CONSUMER.INFO." + bus.Stream + "." + durable,
		jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + durable,
		jsAck + bus.Stream + "." + durable + ".>",
		jsAPI + "INFO",
		jsAPI + "STREAM.NAMES",
	}
	for _, bucket := range bus.ListenerBuckets() {
		publish = append(publish, KVWrite(bucket)...)
	}
	publish = append(publish, ListenerState(machineID)...)
	publish = append(publish, Refusals(machineID)...)
	publish = append(publish, LastSeen()...)
	publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bus.InterestBucket, jsAPI+"STREAM.PURGE."+kvStream+bus.KnownSessionBucket)
	return Permissions{
		Publish: publish,
		Subscribe: []string{
			inboxes,
			contracts.RoleTopicPrefix + "> " + bus.ListenerQueue(machineID),
			contracts.RoleTopicPrefix + "> " + bus.RoleLaneQueue,
		},
		PublishDeny:   []string{dispatchLane, githubLane, ciLane, bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier},
		SubscribeDeny: []string{ciLane},
	}
}

func sessionConsumerCalls() []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*.>",
		jsAPI + "CONSUMER.INFO." + bus.Stream + ".*",
		jsAPI + "CONSUMER.DELETE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".*",
		jsAPI + "CONSUMER.PAUSE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.RESET." + bus.Stream + ".*",
		jsAPI + "CONSUMER.LIST." + bus.Stream,
		jsAck + bus.Stream + ".*.>",
	}
}

func ConsumerRepairs() []string {
	stream := kvStream + bus.ConsumerRepairsBucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + bus.ConsumerRepairsBucket + ".>",
	}
}

func Presence() []string {
	return append(KVRead(native.PresenceBucket), jsAPI+"DIRECT.GET."+kvStream+native.PresenceBucket, kvSubjects+native.PresenceBucket+".*.*", kvSubjects+native.PresenceBucket+"."+native.ListenersKey)
}

// Listener is the grant envoy-listener needs as machine machineID: the listener grant
// (listenerGrant), then the merge-state bucket's purge, which retires a record's earlier
// generations without leaving a tombstone in that unexpiring bucket (internal/mergestate), and which
// no Host, Dispatch or session set holds, then the session consumers' calls (sessionConsumerCalls)
// and the read of the stream's consumer names (migrationNames), with which a start that owns the
// stream lists its consumers before it moves the role lanes off a stream an older listener made
// with them. Only a listener's start owns the stream, and the listener beside envoy-dispatch
// connects as Dispatch's user, so Dispatch holds that read too.
// Then come the session consumers' selection bucket's leader read and key writes (KVRecordStore of
// consumernames.SessionBucket), which the fresh consumer naming mode keeps and the operator alone
// creates, then the repair claims' calls (ConsumerRepairs), then those of the sessions' presence
// records and of the one record that says that the listeners run (Presence), of which Host holds none
// and Dispatch the three reads alone: the role service judges a role's holder by its record, so a user a
// host's sessions share may write none, and a listener under either set registers no session. The direct
// Send
// receipts' two subjects follow, then the two leader reads of the records of moves (TransferReads),
// then the listener's one call to the role service, the read of the successors of a role's holder
// (native.RoleChainSubject) under its own machine id in the listener's spelling, the read of several
// roles' holders in one request (RolesTogether), and last the controller grants: the deferred notice of
// a kept copy's expiry (topology.MarkedExpirySubject), the controller feed receipts and their stream's
// message read (topology.ControllerFeedReceiptSubjects), the calls to the controller delivery service
// with the answers to an edge's claim and to a feed's intake, and the answers to Dispatch's question
// about a mailbox's floor. The reads of the records of moves and the subscription to their own reply
// addresses (bus.TransferReplyPrefix) are here and not in listenerGrant, since Host is built on that
// and a host's sessions share Host's user, and who sees an address can answer on it. Edge reads the
// records on its own machine's inbox.
// ListenerHost, WebhookListener and WebhookListenerHost hold these calls too, and Host, Dispatch and
// Edge hold no call of the successors. Edge narrows the selection writes to the sessions' records, holds no
// repair-bucket create, and takes out the read of the names.
// A hub that renders this set for its own listener gives that listener consumer delivery.
// A listener connecting as a host or Dispatch user has none, and has no session of its own registered
// at all: every registration it cannot give a consumer is refused by name and writes nothing.
// It keeps the listener grant's deny of Dispatch's lane, GitHub's lane and the CI lane.
// The listener that receives GitHub's webhook takes WebhookListener instead.
//
// It subscribes the listener's own reply prefix of each store account (ListenerAccountReplyPrefix),
// whose words are storeWords: natslayout.StoreAccountWords, which this package cannot call, since
// natslayout imports it. It names each word and never the prefix above them, because the role
// service's replies to a listener lie below that prefix too (native.RoleServiceReplyPrefix), and a
// listener whose own projects differ from its entry has to be refused those replies.
//
// No listener reads the Legion task bucket, and this grant holds no subject of it.
//
// Listener holds the exact $JS.API.STREAM.INFO.ENVOY_CI_COPIES beside the copy GET, and supplies it to ListenerHost and
// Edge, not to the base shared by Host and Dispatch.
func Listener(machineID string, storeWords []string) Permissions {
	grant := listenerGrant(machineID)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.MSG.GET."+topology.CICopiesStream, jsAPI+"STREAM.INFO."+topology.CICopiesStream)
	grant.Publish = append(grant.Publish, sessionConsumerCalls()...)
	grant.Publish = append(grant.Publish, migrationNames)
	grant.Publish = append(grant.Publish, KVRecordStore(consumernames.SessionBucket)...)
	grant.Publish = append(grant.Publish, ConsumerRepairs()...)
	grant.Publish = append(grant.Publish, Presence()...)
	grant.Publish = append(grant.Publish, bus.DirectSendOriginSubject, bus.DirectSendHandledSubject)
	grant.Publish = append(grant.Publish, TransferReads()...)
	grant.Publish = append(grant.Publish, successorsRead(machineID)...)
	grant.Publish = append(grant.Publish, RolesTogether)
	grant.Publish = append(grant.Publish, topology.MarkedExpirySubject)
	grant.Publish = append(grant.Publish, topology.ControllerFeedReceiptSubjects, jsAPI+"STREAM.MSG.GET."+topology.ControllerFeedReceiptsStream)
	grant.Publish = append(grant.Publish, bus.ControllerDeliveryServicePrefix+"*", bus.EdgeControllerClaimReplyPrefix+">", bus.ControllerFeedIntakeAnswerPrefix+">")
	grant.Publish = append(grant.Publish, bus.HistoricalMailFloorReplyPrefix+"*")
	grant.Subscribe = append(grant.Subscribe, bus.TransferReplyPrefix+">")
	grant.Subscribe = append(grant.Subscribe, accountReplies(machineID, storeWords)...)
	grant.Subscribe = append(grant.Subscribe, bus.ControllerDeliveryReplyPrefix+"*", bus.EdgeControllerClaimPrefix+"*.* "+bus.EdgeControllerClaimQueue,
		bus.ControllerFeedIntakePrefix+"*.* "+bus.ControllerFeedIntakeQueue)
	grant.Subscribe = append(grant.Subscribe, bus.HistoricalMailFloorSubject+" "+bus.HistoricalMailFloorQueue)
	return built(grant)
}

const migrationNames = bus.StreamConsumerNamesSubject

// RolesTogether reads the newest records of several keys of the holders' bucket in one request. Edge lacks it, as it
// lacks every direct get of a bucket, and an edge listener reads one key at a time.
const RolesTogether = jsAPI + "DIRECT.GET." + kvStream + bus.RoleClaimBucket

func successorsRead(machineID string) []string {
	return roleCall(native.RoleChainSubject(native.RoleChainCallerListener, bus.ListenerSpelling(machineID)))
}

// ListenerHost is Listener's grant for a listener that runs as a host's listener. It hears every
// notification. It takes no question about a mailbox's floor and no feed intake, and publishes no
// answer to either: a host listener serves neither (cmd/listener, serveHistoricalMailFloor and
// serveControllerFeedIntake).
func ListenerHost(machineID string, storeWords []string) Permissions {
	grant := Listener(machineID, storeWords)
	grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool {
		return entry == bus.HistoricalMailFloorReplyPrefix+"*" || entry == bus.ControllerFeedIntakeAnswerPrefix+">"
	})
	grant.Subscribe = slices.DeleteFunc(grant.Subscribe, func(entry string) bool {
		return entry == bus.HistoricalMailFloorSubject+" "+bus.HistoricalMailFloorQueue ||
			entry == bus.ControllerFeedIntakePrefix+"*.* "+bus.ControllerFeedIntakeQueue
	})
	grant.Subscribe = append(grant.Subscribe, bus.NotificationTopicPrefix+">")
	return built(grant)
}

const edgeInboxPrefix = "_INBOX_envoy_edge_"

func EdgeInboxPrefix(machineID string) string {
	return edgeInboxPrefix + bus.ListenerSpelling(machineID)
}

// DispatchReplyPrefix is the reply prefix of the Dispatch whose user holds Dispatch(machineID):
// ReplyRoot.dispatch.<machine id>, the machine id in the listener's spelling (bus.ListenerSpelling),
// so a dotted id, such as a fully qualified host name, is one subject token. Dispatch's grant
// subscribes every subject under it, and no other grant's allow entry reaches its outbox token
// (<prefix>.outbox).
func DispatchReplyPrefix(machineID string) string {
	return ReplyRoot + ".dispatch." + bus.ListenerSpelling(machineID)
}

// DispatchEndpointsReplyPrefix is where the listener's endpoints for Dispatch answer that Dispatch's
// requests. It lies beside the outbox's inbox, which takes any message under it as the stream's
// answer.
func DispatchEndpointsReplyPrefix(machineID string) string {
	return DispatchReplyPrefix(machineID) + ".endpoints"
}

// DispatchPublisherReplyPrefix is where the stream acknowledges what Dispatch's own publisher stores
// (envoybus.ConnectPublisher).
func DispatchPublisherReplyPrefix(machineID string) string {
	return DispatchReplyPrefix(machineID) + ".publisher"
}

func EdgeRelayReplyPrefix(machineID string) string {
	return bus.RelayReplyPrefix + bus.ListenerSpelling(machineID)
}

// Edge is the grant of an edge listener's own NATS user as machine machineID, serving projects:
// the listener that serves an outside person's sessions, which no session and no other listener
// shares. It is Listener's set with these changes and no other. machineID must be an id
// MachineIDToken and bus.CheckListenerMachineID take, as a BROKER_NATS_SERVICES entry's machine id
// is read: a dotted id among them, which the grant's names spell as one token
// (bus.ListenerSpelling). projects must be a non-empty list oauthwire.ValidProjects takes, as
// ENVOY_EDGE_PROJECTS and an edge-listener entry of BROKER_NATS_SERVICES are read: project keys,
// sorted, each once. Anything else is refused naming why before any subject is built. A key that
// is no one subject token would widen the subjects it names to other projects'. A machine id
// holding '%' could spell another machine's inbox prefix or receipt family (a%2Eb spells as a.b
// does), and so could a space, which the spelling writes as a hyphen, although a shared listener's
// ENVOY_MACHINE_ID may hold one. A wildcard or a control character is refused as a
// BROKER_NATS_SERVICES entry refuses it. An empty list would render a grant of the whole consumer
// and key-value reach serving no project.
//
// Publish, in place of every notification topic, this list and no other notification topic:
//   - the agent subjects (contracts.AgentTopicPrefix): a send;
//   - the role subjects of each project, in the form that names the project
//     (contracts.RoleTopicPrefix + project): a role message;
//   - the Legion report subject of each project (bus.LegionReportSubject): the receipt its relay
//     sends a Legion daemon of that project once its session answered a frame done. So an edge
//     machine can write a receipt or a dead letter for its own projects' daemon notices alone, as
//     it can already message their roles; a shared listener writes every project's;
//   - the relay subjects (bus.DeliverSubjectPrefix): a frame to a session whose consumer it holds;
//   - every edge machine's relay receipts (bus.RelayReplyPrefix), which the listener serving a
//     session's relay socket publishes a frame's receipt on, on the family of the machine that
//     holds the session's consumer (EdgeRelayReplyPrefix): cmd/listener's relay socket
//     (relay_socket.go) publishes the receipt its client sends there;
//   - the resume lane (bus.SessionResumeSubjectPrefix): where a deleted session consumer stopped;
//   - the exception lanes (bus.ExceptionTopicPrefix) of the agent subjects and of each project's
//     role subjects;
//   - the refused-message end lane (bus.RefusedMessageEndSubjectPrefix), with exactly one
//     session token after the prefix.
//
// So a direct publish of the edge's reaches no Dispatch, GitHub, Slack, team or Legion event, no
// other project's role lane and no role lane in the form that names no project, nothing on the
// kept role lane (bus.KeptTopicPrefix, its copies and drain cursors, which only a listener that
// takes the role lane writes), no exception of any other topic and no reply to another client's
// request. A message on a role lane of its own project that names a role of another project is
// the shared listeners' role lane to refuse. It holds no create or update of the stream or of any
// bucket's stream, no direct get of any bucket, and no calls on the listener state, refusal
// history, or last-seen buckets (ListenerState, Refusals, LastSeen), so it cannot change any
// stream's configuration - its subjects, its limits, or a republish. Two answers the server
// sends with no body on a reply subject a client names, each needing no other client, could reach
// the stream API: a no_wait pull on a consumer with nothing to deliver is answered a "404 No
// Messages" status, and a synchronous ack an empty reply (the consumer calls below), so either
// aimed at $JS.API.STREAM.DELETE.<s> would delete stream <s> on a server that took the publish.
// That reach is availability only - no message of any project crosses it - and was accepted for
// day one until the hub that renders this set ran nats-server 2.15.3, which refuses every publish
// whose reply is under $JS. That is met: the clustered hub, the only hub the deployment renders
// this set on, runs 2.15.4, which refuses it too
// (TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete), so no deployed edge has the reach. The two
// routes that would change a stream's configuration are both held off:
//   - A republish carries the stored value to its destination with that value as its body, so a
//     destination under $JS.API. would be a request of the account's; nats-server 2.15.4
//     suppresses a republish there (TestTheEdgeCannotSetABucketToRepublishIntoTheJetStreamAPI).
//   - The stream itself answers a direct get, through the account's own JetStream client, on
//     whatever reply subject the request names, with the stored value as the body, so a direct get
//     aimed at $JS.API. would have the API take that value as a request of the account's;
//     nats-server 2.15.4 refuses the request at its publish
//     (TestTheEdgeHoldsNoDirectGetWhoseAnswerReachesTheJetStreamAPI). So the edge reads each
//     bucket with a stream message get (bus.WithStreamMessageReads), whose answer the JetStream API
//     publishes as its own; in the same row that get, a stream info and a stored publish, each
//     with its reply aimed at the API, are refused at their publish too.
//
// Its start reads the stream and, when the server holds none, waits for it: the start tries the
// read again by the listener's start rule (cmd/listener/README.md, "Start"), logging at each try
// an error that names the stream (cmd/listener's edgeStreamMissingLine), until a shared listener
// creates it. It opens copied buckets without creating them: when the server lacks the interest,
// role or session bucket, the start waits for the operator to provision it, and /healthz answers 503
// "waiting" naming it. It finds the spent-proof bucket at its open (bus.EnsureKeyValue): when the
// server lacks that bucket, or holds any bucket at fewer copies than the deployment's count, the
// start tries the open again by that rule, logging at each try an error that names the create or
// raise the server refused. The Legion agent bucket's open logs one error and is retried in the
// background, and so is the known-session bucket's, which raises no bucket it finds. A full
// listener must create the spent-proof and consumer repair buckets before an edge can use them.
// An edge has neither the delivery lease nor the shared last-seen store; run one edge pod per
// machine id. It holds the presence records' calls (Presence) but their direct get, for the sessions
// registered at the edge. The selection writes cover a session's record alone, neither the record of
// the edge's own durable nor the sentinel: the sweep on a shared listener alone may end the bucket's
// replay mode.
//
// It holds no subject of the Legion task bucket, as Listener holds none.
// Nor does it hold the merge-state bucket's purge: an edge listener mounts no GitHub webhook route,
// so it retires no merge-state record.
//
// It holds no read of the successors of a role's holder: the answer names sessions of projects that the edge
// does not serve, and the role service gives an edge listener no answer to it.
//
// It holds no read of the stream's consumer names (migrationNames), which Listener adds after the
// session consumers' calls: an edge listener owns no stream, so its start moves no role lane off
// one and lists no consumer.
//
// Its publish deny is Listener's: Dispatch's lane, GitHub's lane and the CI lane (dispatchLane,
// githubLane, ciLane). An edge listener publishes none of them, and only Dispatch's user and the
// webhook listener's take a lane off. Its publish list names none of them, so the deny refuses
// nothing that list admits today. It keeps each lane refused if the list grows.
//
// Subscribe: its own machine's inbox prefix (EdgeInboxPrefix) in place of every reply inbox, so
// the server delivers it no other client's replies; every session's relay subject
// (bus.DeliverSubject), which the listener serving a session's relay socket subscribes for that
// session; and its own machine's relay receipts (EdgeRelayReplyPrefix), which its session relay
// names its frames' receipts under (cmd/listener's startSessionRelays), so a receipt a relay socket
// publishes for a frame reaches the machine that relayed it, whichever replica serves the socket.
// Neither is a reply inbox, which no session's grant reaches at the edge: an edge session answers
// its frames over its relay socket. It subscribes no role lane, so it takes no share of any
// project's role messages: a shared listener resolves a role's holder and forwards the message to
// the holder's agent subject, which the holder's session consumer delivers. Its lists name no agent
// stream subject. nats-server 2.15.4 refuses it a subscription
// to notifications.envoy.deliver.> under the allow entry notifications.envoy.deliver.*: it checks
// a subscription against the allow list as a filter (client.go:3474-3480, Sublist.MatchFilter at
// sublist.go:565-596), and that entry covers a filter of one token past the prefix, not ">"
// (TestTheEdgeGrantsConsumerCallsReachPastItsPublishList).
//
// What the lists do not hold back. TestTheEdgeGrantsConsumerCallsReachPastItsPublishList,
// TestAnEdgePushConsumerDeliveringOnItsAccountsJetStreamAPI,
// TestAPushConsumersHeartbeatAimedAtAStreamDeleteWhileAClientSubscribesIt and
// TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete exercise these on nats-server 2.15.4.
// The bucket-stream consumer is read from the server's rule, not run:
//   - The session consumers' calls name the consumer by *, since each session's consumer is named
//     for its session (bus.SessionConsumerName). A NATS wildcard matches a whole token and a
//     consumer name is one token, so no permission can hold these calls to the edge's own
//     consumers: the edge can create, update (a create with the update action), delete, read,
//     pull, pause and reset any consumer of the stream, every session's consumer among them, and
//     so take the push deliveries of a listener that no inventory names. The auth service issues
//     the grant through ProtectedConsumers.Deny, which takes away those calls, the read apart, on
//     each protected consumer unless the owner list keeps them. A hub adds no such deny to a copy.
//   - nats-server checks a push consumer's deliver subject against no permission: 2.15.4, which
//     the clustered hub runs, checks only that it is not reserved, which refuses one under
//     $JS.API. (consumer.go:840 at v2.15.4), and that the stream does not carry it, and it
//     delivers only where a client subscribes. A delivery is sent under the message's own stream
//     subject, not the deliver subject: each subscription that matches the deliver subject
//     receives it, and it reads as a message of the stream's subject. So through a consumer it
//     creates, the edge can hand any message it stored, or any message of the stream, to any
//     subscriber of any subject the stream does not carry: every project's role lanes and their
//     exception lanes, any reply inbox, and the agent stream subjects. A deliver subject the
//     stream carries is refused as a cycle. A stream whose subjects take the deliver subject -
//     another stream of the account, a key-value bucket's stream among them - stores the delivery
//     under its stream subject, as a message of that stream and never as a key, and counts it
//     toward that stream's limits. A consumer created with an idle heartbeat also sends its
//     heartbeats, empty status messages with no stored subject, to the deliver subject, through
//     the stream's own client, so a heartbeat aimed at a stream delete would be a request of the
//     account's. Each of these push routes needs some other client to subscribe the deliver
//     subject, since the edge subscribes none a stream takes and no $JS.API. subject, and no Envoy
//     client subscribes one. A delivery or a heartbeat aimed under $JS.API. never reaches the API
//     on the clustered hub, the only hub that renders this set, since 2.15.4 refuses the
//     consumer's create (TestAnEdgePushConsumerDeliveringOnItsAccountsJetStreamAPI,
//     TestAPushConsumersHeartbeatAimedAtAStreamDeleteWhileAClientSubscribesIt).
//   - The consumer calls the edge keeps also answer two requests directly, needing no subscriber:
//     a no_wait pull on a consumer with nothing to deliver
//     (CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*) is answered a "404 No Messages" status, and a
//     synchronous ack ($JS.ACK.ENVOY_NOTIFICATIONS.*.>) an empty reply. The server sends each with
//     no body on whatever reply subject the requester names, so one aimed at
//     $JS.API.STREAM.DELETE.<s> would delete stream <s> with no other client on a server that took
//     the publish. nats-server 2.15.4, which the clustered hub runs, refuses that publish,
//     naming its reply (TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete).
//   - Its KV calls include a consumer on each bucket's stream (CONSUMER.CREATE.KV_<bucket>.>),
//     and that stream does not carry the notification subjects, so such a consumer can deliver a
//     bucket's message onto the Dispatch, GitHub, Slack, Legion, team, kept, resume and takeover
//     subjects wherever a client subscribes them: the cycle refusal holds only for the
//     notification stream's own consumers.
//   - Today's agent, relay and resume subjects name no project, so it can publish on any
//     session's, and a consumer on any filter reads any stored message.
//   - Its KV calls write every record of the eight buckets of bus.ListenerBuckets: interests,
//     roles, sessions, known sessions, Legion agents, CI state, merge state and DPoP proofs. Its selection
//     bucket write reaches every session's selection record, which names the
//     consumer a session's messages come from in the fresh naming mode, and its repair claims'
//     writes (ConsumerRepairs) write every session's claims: no reach past the consumer calls
//     above, which already create, update and delete any session's consumer.
//   - Its presence writes (Presence) write and delete every session's record, by which the role
//     service judges a role's holder: a key names a session and no project.
func Edge(machineID string, projects []string) (Permissions, error) {
	if !MachineIDToken(machineID) {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's machine id %q is empty or holds a wildcard, a space or a control character", machineID)
	}
	if err := bus.CheckListenerMachineID(machineID); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's machine id %q %w", machineID, err)
	}
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: the edge serves no project")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's projects %q are no list of project keys: %w", projects, err)
	}
	removed := []string{bus.NotificationTopicPrefix + ">"}
	for _, bucket := range bus.ListenerBuckets() {
		removed = append(removed, jsAPI+"DIRECT.GET."+kvStream+bucket+".>")
	}
	removed = append(removed, ListenerState(machineID)...)
	removed = append(removed, Refusals(machineID)...)
	removed = append(removed, LastSeen()...)
	removed = append(removed, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	removed = append(removed, migrationNames, RolesTogether)
	removed = append(removed, jsAPI+"DIRECT.GET."+kvStream+native.PresenceBucket)
	removed = append(removed, successorsRead(machineID)...)
	publish := []string{contracts.AgentTopicPrefix + ">"}
	for _, project := range projects {
		publish = append(publish, contracts.RoleTopicPrefix+project+".>")
		publish = append(publish, bus.EdgeControllerClaimPrefix+project+"."+bus.ListenerSpelling(machineID),
			bus.ControllerFeedIntakePrefix+project+"."+bus.ListenerSpelling(machineID))
	}
	for _, project := range projects {
		publish = append(publish, bus.LegionReportSubject(project))
	}
	publish = append(publish, bus.EdgeControllerClaimPrefix+bus.EdgeControllerStateProject+"."+bus.ListenerSpelling(machineID))
	publish = append(publish,
		bus.DeliverSubjectPrefix+"*",
		bus.RelayReplyPrefix+">",
		bus.SessionResumeSubjectPrefix+">",
		bus.ExceptionTopicPrefix+contracts.AgentTopicPrefix+">",
		bus.RefusedMessageEndSubjectPrefix+"*",
	)
	for _, project := range projects {
		publish = append(publish, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+project+".>")
	}
	listener := Listener(machineID, nil)
	for _, entry := range listener.Publish {
		switch {
		case slices.Contains(removed, entry), configuresStream(entry), entry == bus.DirectSendOriginSubject,
			entry == topology.MarkedExpirySubject, entry == topology.ControllerFeedReceiptSubjects,
			entry == jsAPI+"STREAM.MSG.GET."+topology.ControllerFeedReceiptsStream,
			entry == bus.ControllerDeliveryServicePrefix+"*", entry == bus.EdgeControllerClaimReplyPrefix+">",
			entry == bus.ControllerFeedIntakeAnswerPrefix+">", entry == bus.HistoricalMailFloorReplyPrefix+"*":
		case entry == kvSubjects+consumernames.SessionBucket+".>":
			publish = append(publish, kvSubjects+consumernames.SessionBucket+".*")
		default:
			publish = append(publish, entry)
		}
	}
	return built(Permissions{
		Publish: publish,
		Subscribe: []string{EdgeInboxPrefix(machineID) + ".>", bus.DeliverSubjectPrefix + "*", EdgeRelayReplyPrefix(machineID) + ".>",
			bus.EdgeControllerClaimReplyPrefix + bus.ListenerSpelling(machineID) + ".*",
			bus.ControllerFeedIntakeAnswerPrefix + bus.ListenerSpelling(machineID) + ".*"},
		PublishDeny: listener.PublishDeny,
	}), nil
}

func KVWrite(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.UPDATE." + stream,
		jsAPI + "DIRECT.GET." + stream + ".>",
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + bucket + ".>",
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DELETE." + stream + ".>",
		jsFlow + stream + ".>",
	}
}

func KVRecordStore(bucket string) []string {
	return []string{
		jsAPI + "STREAM.MSG.GET." + kvStream + bucket,
		kvSubjects + bucket + ".>",
	}
}

func KVRead(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
	}
}

func ListenerState(machineID string) []string {
	durable := bus.ListenerDurable(machineID)
	return keyedBucketCalls(bus.ListenerStateBucket,
		bus.ListenerLeaseKey(machineID),
		bus.ListenerHandBackPrefix(durable)+"*",
		bus.ListenerStandbyPrefix(durable)+"*",
		bus.ListenerLedgerPrefix(durable)+"*.*",
		bus.ListenerRenewalFailurePrefix(durable)+"*",
	)
}

func keyedBucketCalls(bucket string, keys ...string) []string {
	stream := kvStream + bucket
	calls := []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.UPDATE." + stream,
	}
	for _, key := range keys {
		calls = append(calls, jsAPI+"DIRECT.GET."+stream+"."+kvSubjects+bucket+"."+key)
	}
	for _, key := range keys {
		calls = append(calls, kvSubjects+bucket+"."+key)
	}
	return calls
}

func LastSeen() []string {
	return keyedBucketCalls(bus.LastSeenBucket, bus.LastSeenPrefix+"*")
}

// Refusals grants the refusal bucket's stream info, create and update, and direct gets and writes
// on refusal.<machine durable>.<message digest>.<session token> for this machine only. The
// key scope does not restrict stream configuration or access to replies on shared inboxes.
// Host strips stream create and update; Edge holds none of these calls.
func Refusals(machineID string) []string {
	return keyedBucketCalls(bus.RefusalsBucket, bus.RefusalPrefix(bus.ListenerDurable(machineID))+"*.*")
}

func PrivateProjectsRead() []string {
	return privateProjectsCalls(false)
}

func PrivateProjectsWrite() []string {
	return privateProjectsCalls(true)
}

func privateProjectsCalls(write bool) []string {
	const stream = kvStream + bus.PrivateProjectsBucket
	size := 5
	if write {
		size++
	}
	calls := make([]string, 0, size)
	calls = append(calls,
		jsAPI+"STREAM.INFO."+stream,
		jsAPI+"STREAM.MSG.GET."+stream,
		jsAPI+"CONSUMER.CREATE."+stream+".>",
		jsAPI+"CONSUMER.DELETE."+stream+".>",
		jsFlow+stream+".>",
	)
	if write {
		calls = append(calls, "$KV."+bus.PrivateProjectsBucket+".>")
	}
	return calls
}

func DispatchDurables() []string {
	return []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable, bus.DispatchPullRequestDurable}
}

// TransferReads are the two reads of the records of session moves (native.TransfersBucket), each
// answered by the stream's leader: its info, whose subjects are the keys, and its stored-message get.
// A direct get is no part of them: a replica answers one, and its answer to a missing key can be
// older than a record that the leader holds. Listener, DispatchListener and Dispatch ask on addresses
// under bus.TransferReplyPrefix, since Host hears the ordinary inbox.
func TransferReads() []string { return KVRead(native.TransfersBucket) }

func DispatchReservedDurables() []string {
	return append(DispatchDurables(), bus.DispatchCIDurable, bus.DispatchCINotificationsDurable, bus.DispatchMergeBotRunnerDurable)
}

// DispatchOutboxInbox is the inbox prefix of the one connection envoy-dispatch's outbox sends on,
// for the Dispatch whose user holds Dispatch(machineID) (cmd/dispatch's dispatch-outbox client,
// bus.DialReplyPath), so every answer its sends wait for arrives under it: the stream's
// acknowledgement of each topic send and role forward, a fast batch's flow acknowledgements and
// commit, and the answers to that connection's JetStream API calls. It is the outbox token of
// Dispatch's reply prefix (DispatchReplyPrefix), outside _INBOX., where a session's grant
// publishes, and no grant but Dispatch's reaches it. Under a grant without that prefix the server
// refuses the connection's subscriptions: the outbox sends nothing, and a Dispatch whose inbox was
// never confirmed reports itself not ready.
func DispatchOutboxInbox(machineID string) string {
	return DispatchReplyPrefix(machineID) + ".outbox"
}

// Dispatch is the grant of Dispatch's one NATS user, which envoy-dispatch and the envoy-listener
// beside it share until a deployment gives that listener an entry of its own kind (DispatchListener):
// the listener grant (listenerGrant) of the listener's machine id, then what
// Dispatch itself needs. It holds no session-consumer call (sessionConsumerCalls), so the listener
// beside envoy-dispatch keeps its own durable alone and refuses every registration that asks for
// consumer delivery 503 no_grant (bus.ErrConsumerNotGranted), writing nothing of the session it
// names. No session connects as this user either, so it holds none of the session's grant: it is
// a direct publish to a session's frames, or a subscription to its control subject, that is
// refused. The user's reach is the whole server even so: its _INBOX.> subscription receives every
// reply any client gets, other listeners' durable push deliveries included; the create on
// delivery-events, with a filter in its subject or none, lets it create that durable on any
// filter, so it can read any retained notification; and a consumer it creates can deliver any
// payload onto a session's frames, since
// NATS checks no push consumer's deliver subject. Publish, in this order: the stream calls and
// acknowledgements of each durable it takes over (DispatchDurables), the CI intake's calls, the
// merge bot's runner durable's calls, the KV calls for its webhook-redelivery bucket, every
// session's agent stream control subject, the document-room subjects, the opening and the lines to
// each session of the ACP relay (package acprelay), the read of the stream's
// consumer names (migrationNames), with which the start of the listener beside envoy-dispatch, an
// owning one, lists the consumers of a stream that still carries the role lanes (envoy-dispatch's
// own start owns no stream; this user reads no consumer but Dispatch's durables and its listener's,
// so that start is refused the read of the first other consumer it lists, and returns the
// refusal), the sessions' presence records' two leader reads (KVRead) and batched direct
// get, which lists every session without a consumer, since a create under a free name would cover
// each other reader of that bucket too, the requests to the listener's endpoints for this Dispatch
// and their answers (native.DispatchEndpoints, DispatchEndpointsReplyPrefix), since envoy-dispatch
// asks and the listener beside it can answer as this one user, the two leader reads of the records
// of moves (TransferReads), the read of the held roles from the role service
// (native.RoleHoldersSubject) under its own machine id in the listener's spelling, and last the
// question who follows a topic (FanoutAsk). The presence and record reads are allows with no deny
// beside them, so a hub takes them by a reload and no deny digest changes. Subscribe: the account
// replies of the listener beside envoy-dispatch, for
// storeWords as Listener takes them, every session's agent stream frames, the document-room
// subjects, the server's answers about the records of moves (bus.TransferReplyPrefix), every subject
// under Dispatch's reply prefix (DispatchReplyPrefix), each endpoint's requests in the endpoints'
// queue group alone (bus.DispatchEndpointsQueue), since a plain subscription would take a second
// copy of each, and fan-out's answers (FanoutDispatchAnswers).
//
// The topology declares dispatch-ci on ENVOY_CI_COPIES and dispatch-ci-receipts on
// ENVOY_CI_RECEIPTS, and Dispatch's CI intake only binds them, so the grant holds no create of
// either. The intake creates dispatch-ci-notifications on the notification stream itself with
// action create (bus.Client.CreateCIDurable), as a release that reads the combined lane creates
// dispatch-ci there.
// The create of several filter subjects uses no filter token in its subject. The intake never
// deletes a CI durable: under interest retention, deleting it removes its unread messages.
// Stream info and stored-message reads are in listenerGrant.
//
// Its publish deny is the listener grant's with Dispatch's lane (dispatchLane), the CI lane
// (ciLane), GitHub's lane (githubLane) and both stream barriers taken off, then the listener's
// resume lane (resumeLane), which is all it denies. It allows Dispatch's lane, since
// envoy-dispatch's outbox publishes every event there as this user.
//
// The auth service issues this grant, and a hub renders it, with the protected families' denies
// (FamilyDeny), which refuse both barriers. A deployment compares Dispatch's entry, which holds
// this function's output (cmd/dispatch-grant), across releases, so a deny that Dispatch's grant
// gains goes there and not here. For the same reason this grant allows the CI lane, which Dispatch
// never publishes. No session connects as this user, so no session publishes on that lane through
// it.
//
// Dispatch publishes CI repair and replay messages on GitHub's lane. NATS applies a deny before
// an allow, so the whole lane must come off the deny for those messages to reach the stream.
//
// It keeps the rest of the listener's own lanes, the kept lane (bus.KeptTopicPrefix) and the
// takeover lane (bus.TakeoverSubjectPrefix), and every public wake subject (named below),
// since this user publishes them. The outbox keeps a role route's copy on the kept lane
// (internal/dispatch/outbox/role.go). The listener beside envoy-dispatch keeps a role message with
// no holder there and moves the kept lane's drain cursors (cmd/listener/role_keep.go). Its sweep
// also runs the passes of the takeover records, and a pass writes its record again on the takeover
// lane (cmd/listener/role_takeover.go). It also reports role, agent and followed-topic wakes on
// the shared wake subject (bus.LegionWakeTopic) and on each known project's
// (contracts.LegionWakeSubject), and its listener_ready on the shared one alone
// (cmd/listener/wake.go). It keeps every session's agent subject
// too (contracts.LegacyAgentSubject): Dispatch queues a person's targeted message there for a
// session no store of the listener's holds (internal/dispatch/api/conversations/message_queue_publish.go).
//
// Dispatch may also publish private.*.notifications.dispatch.record.>, the private form of a
// project's Legion records. NATS cannot require its first project token to equal the record's own,
// so the publisher must enforce that equality.
//
// On the ACP relay Dispatch may publish what a viewer says to each session's agent, and subscribe to
// what the agent says back (acprelay.Subject).
//
// Dispatch may publish and subscribe on the document-room subjects (bus.RoomSubjectPrefix).
// Replies stay under that prefix, so Dispatch needs neither allow_responses nor publish
// access to _INBOX.>. No other grant in this package reaches the room subjects. A user
// whose permissions a deployment writes itself (the hub components' permissions input)
// has the deployment's grant and is outside this rule.
func Dispatch(machineID string, storeWords []string) Permissions {
	listener := publishing(listenerGrant(machineID), dispatchLane, ciLane, bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier)
	listener = publishing(listener, githubLane)
	listener.Subscribe = append(listener.Subscribe, accountReplies(machineID, storeWords)...)
	publish := listener.Publish
	publish = append(publish, bus.DirectSendOriginSubject)
	publish = append(publish, contracts.PrivateSubject("*", contracts.DispatchRecordTopicPrefix+">"))
	for _, durable := range DispatchDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
			jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
		)
		if durable == bus.DispatchDeliveryDurable {
			publish = append(publish, jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable)
		}
		publish = append(publish,
			jsAPI+"CONSUMER.DELETE."+bus.Stream+"."+durable,
			jsAck+bus.Stream+"."+durable+".>",
		)
	}
	publish = append(publish,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAPI+"CONSUMER.MSG.NEXT."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAck+bus.Stream+"."+bus.DispatchCIDurable+".>",
	)
	copyConsumer := topology.CICopiesStream + "." + bus.DispatchCIDurable
	receiptConsumer := topology.CIReceiptsStream + "." + cievidence.ReceiptsDurable
	notificationConsumer := bus.Stream + "." + bus.DispatchCINotificationsDurable
	publish = append(publish,
		jsAPI+"STREAM.INFO."+topology.CICopiesStream,
		jsAPI+"CONSUMER.INFO."+copyConsumer,
		jsAPI+"CONSUMER.MSG.NEXT."+copyConsumer,
		jsAck+copyConsumer+".>",
		jsAPI+"STREAM.INFO."+topology.CIReceiptsStream,
		jsAPI+"CONSUMER.INFO."+receiptConsumer,
		jsAPI+"CONSUMER.MSG.NEXT."+receiptConsumer,
		jsAck+receiptConsumer+".>",
		jsAPI+"CONSUMER.INFO."+notificationConsumer,
		jsAPI+"CONSUMER.CREATE."+notificationConsumer,
		jsAPI+"CONSUMER.MSG.NEXT."+notificationConsumer,
		jsAck+notificationConsumer+".>",
	)
	durable := bus.DispatchMergeBotRunnerDurable
	publish = append(publish,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable,
		jsAPI+"CONSUMER.MSG.NEXT."+bus.Stream+"."+durable,
		jsAck+bus.Stream+"."+durable+".>",
	)
	publish = append(publish, KVWrite(bus.WebhookRedeliveryBucket)...)
	publish = append(publish, jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.ClickHouseDurable)
	publish = append(publish, contracts.AgentStreamControlSubject("*"), bus.RoomSubjectPrefix+">", acprelay.Subject("*", "open"), acprelay.Subject("*", "down.*"), migrationNames)
	publish = append(publish, KVRead(native.PresenceBucket)...)
	publish = append(publish, jsAPI+"DIRECT.GET."+kvStream+native.PresenceBucket)
	subscribe := append(listener.Subscribe, contracts.AgentStreamFramesSubject("*"), bus.RoomSubjectPrefix+">", acprelay.Subject("*", "up.*"), bus.TransferReplyPrefix+">", DispatchReplyPrefix(machineID)+".>")
	publish = append(publish, dispatchEndpointSubjects(machineID)...)
	served := dispatchEndpointsServed(machineID)
	publish = append(publish, served.Publish...)
	subscribe = append(subscribe, served.Subscribe...)
	publish = append(publish, TransferReads()...)
	publish = append(publish, roleCall(native.RoleHoldersSubject(bus.ListenerSpelling(machineID)))...)
	publish = append(publish, FanoutAsk)
	subscribe = append(subscribe, FanoutDispatchAnswers+".>")
	return built(Permissions{
		Publish:     publish,
		Subscribe:   subscribe,
		PublishDeny: append(listener.PublishDeny, resumeLane),
	})
}

// DispatchStaged is what the auth service gives a dispatch entry beyond Dispatch, ahead of Dispatch's
// published grant: rights that code of this or a later release may ask for, which no Dispatch release
// may require before production's brokers serve them. These are the question about a mailbox's floor
// to the listeners (bus.HistoricalMailFloorSubject) with its answers, and the controller rights: the
// controller delivery service and its replies, the controller feed receipts' message read, the
// marked-expiry notice with the reads of its durable, and the cutover operator's requests to each
// worker (bus.ControllerProjectionOperatorPrefix) with their answers (bus.ControllerProjectionReplyPrefix).
// Dispatch publishes no such request: the ControllerCutoverOperator grant alone does. Dispatch writes no
// marked-expiry notice either: the listener beside Dispatch writes it. That listener signs in with its
// service token as an entry of its own, and on production that entry is of kind dispatch, so it holds
// this grant there; elsewhere it is of kind dispatch-listener (DispatchListener). It reads no other
// service's consumer: a listener reads a mailbox's floor for Dispatch. cmd/dispatch-grant
// renders it apart (dispatch-grant-staged.json) and leaves it out of dispatch-grant.json, so a
// deployment's pin rule counts it on the broker's side alone. A later release moves each entry into
// Dispatch. It holds allows alone: the auth service joins no deny of it, and built would add denies to
// the empty lists that such a later release leaves.
func DispatchStaged() Permissions {
	markedConsumer := topology.KeptNoticesStream + "." + topology.MarkedExpiryDurable
	return staged(
		[]string{
			jsAPI + "STREAM.MSG.GET." + topology.ControllerFeedReceiptsStream,
			bus.ControllerDeliveryServicePrefix + "*",
			bus.ControllerDeliveryReplyPrefix + "*",
			bus.ControllerProjectionReplyPrefix + "*",
			topology.MarkedExpirySubject,
			jsAPI + "CONSUMER.INFO." + markedConsumer,
			jsAPI + "CONSUMER.MSG.NEXT." + markedConsumer,
			jsAck + markedConsumer + ".>",
			bus.HistoricalMailFloorSubject,
		},
		[]string{
			bus.ControllerDeliveryServicePrefix + "* " + bus.ControllerDeliveryServiceQueue,
			bus.ControllerDeliveryReplyPrefix + "*",
			bus.ControllerProjectionOperatorPrefix + "*",
			bus.HistoricalMailFloorReplyPrefix + "*",
		},
	)
}

func staged(publish, subscribe []string) Permissions {
	return Permissions{Publish: publish, Subscribe: subscribe}
}

// DispatchListener is the grant of the listener beside envoy-dispatch where it signs in under an entry
// of its own kind (KindDispatchListener): of the grant that every listener starts from (listenerGrant),
// what this listener uses. It receives no webhook, takes no broker token and holds no session's
// consumer, so of the CI state, merge state and spent-proof buckets it holds only what raises their
// copies and makes the last of them, and nothing of the refusal history. Of the last-seen bucket it
// leaves out the create alone: it answers Dispatch from the records, and a role claim sent to it
// refreshes the claimant's entry and its last-seen record. It
// keeps listenerGrant's denies but that of Dispatch's whole lane, and denies the resume lane too, since
// a listener writes that lane only where it deletes a session's consumer.
//
// Of Dispatch's lane it writes the copies that its send route stores for Dispatch, each for one
// session, on the subject that native.DispatchAgentSubject makes: Dispatch names a project in the send,
// or none (contracts.NoProject). Nothing else of that lane is its to write, since Dispatch's outbox
// publishes the events there. A deny beats an allow in NATS, so it denies each other family of the lane
// by name, and each subject of the lane with fewer or more tokens than those copies have. That leaves
// open one with as many, in a family that contracts.SubjectProjectFamilies does not name. The publish
// route refuses every topic of the lanes of Dispatch, GitHub and CI itself, those copies' subjects too.
//
// It adds the origin record of a direct send, which Dispatch makes through this listener, the read of
// the stream's consumer names, which a start that owns the stream makes (migrationNames), the two
// leader reads of the records of moves (TransferReads), the read of the successors of a role's holder,
// whose answer comes under the reply prefix that RoleDispatchListener adds, the addresses of the server's
// answers about those records of moves (bus.TransferReplyPrefix), its own account replies, for storeWords as
// Listener takes them, and the listener's side of the endpoints for the Dispatch of its
// machine id: their requests in the endpoints' queue group and the answers, but no request, which
// Dispatch alone makes. It reads the sessions' presence records, which say whether the recipient of a
// message runs on the new path, and writes none: no session registers at this listener, and no program
// ends one through it.
//
// It writes the marked-expiry notice (topology.MarkedExpirySubject) too: it runs the kept role sweep of
// every listener that is not an edge one, and that sweep writes the notice of a kept copy's end. That
// sweep and the role claims it serves call the controller delivery service
// (bus.ControllerDeliveryServicePrefix) where the controller gate is on, so it makes those calls and
// hears their answers (bus.ControllerDeliveryReplyPrefix), as Listener does.
//
// Dispatch's own rights are not here: a fault in this listener can then not speak as Dispatch, and one
// in Dispatch cannot take a role from an agent at work.
func DispatchListener(machineID string, storeWords []string) Permissions {
	grant := publishing(listenerGrant(machineID), dispatchLane)
	unused := append(Refusals(machineID), jsAPI+"STREAM.CREATE."+kvStream+bus.LastSeenBucket)
	copied := []string{jsAPI + "STREAM.CREATE." + kvStream + bus.DPoPProofBucket}
	for _, bucket := range []string{bus.CIStateBucket, bus.MergeStateBucket, bus.DPoPProofBucket} {
		unused = append(unused, KVWrite(bucket)...)
		copied = append(copied, jsAPI+"STREAM.INFO."+kvStream+bucket, jsAPI+"STREAM.UPDATE."+kvStream+bucket)
	}
	grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return slices.Contains(unused, entry) })
	grant.Publish = slices.Concat(grant.Publish, copied, []string{bus.DirectSendOriginSubject, migrationNames}, TransferReads(), KVRead(native.PresenceBucket), successorsRead(machineID))
	grant.Publish = append(grant.Publish, topology.MarkedExpirySubject)
	grant.Subscribe = append(grant.Subscribe, bus.TransferReplyPrefix+">")
	grant.Subscribe = append(grant.Subscribe, accountReplies(machineID, storeWords)...)
	grant.Publish = append(grant.Publish, bus.ControllerDeliveryServicePrefix+"*")
	grant.Subscribe = append(grant.Subscribe, bus.ControllerDeliveryReplyPrefix+"*")
	served := dispatchEndpointsServed(machineID)
	grant.Publish = append(grant.Publish, served.Publish...)
	grant.Subscribe = append(grant.Subscribe, served.Subscribe...)
	grant.PublishDeny = slices.Concat(grant.PublishDeny, []string{resumeLane}, dispatchLaneButSessionCopies())
	return built(grant)
}

func dispatchEndpointSubjects(machineID string) []string {
	var subjects []string
	for _, endpoint := range native.DispatchEndpoints() {
		subjects = append(subjects, native.DispatchEndpointPrefix(endpoint)+bus.ListenerSpelling(machineID))
	}
	return subjects
}

func dispatchEndpointsServed(machineID string) Permissions {
	served := Permissions{Publish: []string{DispatchEndpointsReplyPrefix(machineID) + ".>"}}
	for _, subject := range dispatchEndpointSubjects(machineID) {
		served.Subscribe = append(served.Subscribe, subject+" "+bus.DispatchEndpointsQueue)
	}
	return served
}

func liveView(sessionID, replies string) Permissions {
	return Permissions{
		Publish:   []string{replies, contracts.AgentStreamFramesSubject(sessionID)},
		Subscribe: []string{contracts.AgentStreamControlSubject(sessionID)},
	}
}

func viewers(sessionID string) Permissions {
	grant := liveView(sessionID, bus.SessionReplies(sessionID))
	// Not in liveView: Host has the rights of SessionPattern, and a machine's login must not read or
	// answer the viewers of every session.
	grant.Publish = append(grant.Publish, acprelay.Subject(sessionID, "up.*"))
	grant.Subscribe = append(grant.Subscribe, acprelay.Subject(sessionID, "open"), acprelay.Subject(sessionID, "down.*"))
	return grant
}

func session(sessionID string, grant Permissions) Permissions {
	grant.Subscribe = append([]string{bus.DeliverSubject(sessionID)}, grant.Subscribe...)
	return built(grant)
}

func SessionPattern() Permissions {
	return session("*", liveView("*", inboxes))
}

func Session(sessionID string) (Permissions, error) {
	if !SessionToken(sessionID) {
		return Permissions{}, fmt.Errorf("session id %q is not one subject token", sessionID)
	}
	return session(sessionID, viewers(sessionID)), nil
}

func SessionToken(id string) bool {
	return native.ValidSubjectToken(id)
}

func MachineIDToken(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func ServiceMachineID(id string) bool {
	return MachineIDToken(id) && !strings.ContainsAny(id, "/=") && id != "-"
}

// DispatchMachineIDRefusal answers why Dispatch cannot take id as its machine id (ENVOY_MACHINE_ID),
// in words that follow the name of the setting and do not repeat the id. It answers "" for an id that
// Dispatch can take: one that MachineIDToken and bus.CheckListenerMachineID take and whose outbox
// inbox (DispatchOutboxInbox) bus.QuotedAsItIs holds, as bus.DialReplyPath requires.
func DispatchMachineIDRefusal(id string) string {
	if id == "" {
		return "is empty"
	}
	if !MachineIDToken(id) {
		return "holds a wildcard, a space or a control character"
	}
	if err := bus.CheckListenerMachineID(id); err != nil {
		return err.Error()
	}
	if !bus.QuotedAsItIs(DispatchOutboxInbox(id)) {
		return "holds a double quote, a character that does not print or a byte that is not UTF-8, so the outbox could not read the server's refusal of its inbox"
	}
	return ""
}

func Daemon() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + ".>",
			jsAPI + "CONSUMER.CREATE." + bus.Stream + ".>",
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".>",
			jsAck + bus.Stream + ".>",
			githubRateLane,
			daemonStateLane,
			daemonWorkerLane,
		},
		Subscribe: []string{
			listenerwire.GitHubRepositoryCacheSubject,
			inboxes,
		},
	})
}

const githubRateLane = contracts.GithubRateTopicPrefix + ">"

func Host(machineID string) Permissions {
	listener, agent := listenerGrant(machineID), SessionPattern()
	subscribe := union(listener.Subscribe, []string{bus.NotificationTopicPrefix + ">"})
	outside := slices.DeleteFunc(agent.Subscribe, func(entry string) bool {
		return strings.HasPrefix(entry, bus.NotificationTopicPrefix)
	})
	return built(Permissions{
		Publish:       slices.DeleteFunc(union(listener.Publish, agent.Publish), configuresStream),
		Subscribe:     union(subscribe, outside),
		PublishDeny:   append(union(listener.PublishDeny, agent.PublishDeny), contracts.LegionWakeSubject("*"), levelOnePrivateWakes, bus.PrivateLegionWakeSubjects()),
		SubscribeDeny: listener.SubscribeDeny,
	})
}

func configuresStream(entry string) bool {
	return strings.HasPrefix(entry, jsAPI+"STREAM.CREATE.") || strings.HasPrefix(entry, jsAPI+"STREAM.UPDATE.")
}

// BrokerWake publishes only the brokers' wake lane and subscribes only the inbox that they share.
func BrokerWake() Permissions {
	return built(Permissions{
		Publish:   []string{native.BrokerWakePrefix + "*"},
		Subscribe: []string{bus.BrokerWakeInbox + ".>"},
	})
}

func Measure() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
			jsAPI + "DIRECT.GET." + kvStream + bus.ListenerStateBucket + "." + kvSubjects + bus.ListenerStateBucket + ".lease.>",
			jsAPI + "STREAM.MSG.GET." + kvStream + consumernames.SessionBucket,
			legacyMeasureInbox + ".cutover.>",
			MeasureInbox + ".cutover.>",
		},
		Subscribe: []string{legacyMeasureInbox + ".>", MeasureInbox + ".>"},
	})
}

const JSReadInbox = "_INBOX_legion_jsread"

func JSRead() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
		},
		Subscribe: []string{JSReadInbox + ".>"},
	})
}

const ProofFrontierInbox = "_INBOX_proof_frontier"

const proofFrontierDurablePrefix = "proof-frontier-dispatch-"

func ProofFrontier(projects []string) (Permissions, error) {
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: proof-frontier requires at least one project key")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the proof-frontier projects %q are no list of project keys: %w", projects, err)
	}

	const durablePrefix = bus.Stream + "." + proofFrontierDurablePrefix
	publish := make([]string, 0, 4*len(projects))
	for _, project := range projects {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durablePrefix+project,
			jsAPI+"CONSUMER.MSG.NEXT."+durablePrefix+project,
			jsAck+durablePrefix+project+".>",
			jsAPI+"CONSUMER.CREATE."+durablePrefix+project+"."+contracts.DispatchIssueTopicPrefix+project+".>",
		)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{ProofFrontierInbox + ".>"}}), nil
}

const StepDownInbox = "_INBOX_envoy_stepdown"

// StepDown moves a leader and does nothing else, for a person who repairs a hub on which a stream or a
// reader stands still: the leader of the notification stream, of each store of the native message path, and of
// the readers of those that have durable ones. Fan-out's liveness store has no reader of its own. It is one
// grant for every server: where a store does not stand, its entry reaches nothing.
func StepDown() Permissions {
	publish := []string{
		jsAPI + "STREAM.LEADER.STEPDOWN." + bus.Stream,
		jsAPI + "CONSUMER.LEADER.STEPDOWN." + bus.Stream + ".>",
		jsAPI + "CONSUMER.LEADER.STEPDOWN." + native.MailboxStream + ".>",
		jsAPI + "CONSUMER.LEADER.STEPDOWN." + kvStream + native.FanoutBucket + ".>",
	}
	streams := []string{native.MailboxStream}
	for n := range topology.RoleMailStreams {
		streams = append(streams, n.Name())
	}
	for _, bucket := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, topology.SessionRecordsBucket, bus.RoleOutcomesBucket,
		native.FanoutBucket, topology.FanoutLivenessBucket,
	} {
		streams = append(streams, kvStream+bucket)
	}
	for _, stream := range streams {
		publish = append(publish, jsAPI+"STREAM.LEADER.STEPDOWN."+stream)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{StepDownInbox + ".>"}})
}

const OSSVFindInbox = "_INBOX_ossv_find"

const OSSVFindConsumersInbox = "_INBOX_ossv_find_consumers"

const OSSVFindDurable = "ossv-find-builder"

func OSSVFind() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + "." + OSSVFindDurable,
			jsAck + bus.Stream + "." + OSSVFindDurable + ".>",
		},
		Subscribe: []string{OSSVFindInbox + ".>"},
	})
}

func OSSVFindConsumers() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
		},
		Subscribe: []string{OSSVFindConsumersInbox + ".>"},
	})
}

// SessionWatchInbox is the inbox prefix of theorem-session's watch (SessionWatch): every answer to
// its JetStream calls and every delivery of its wake durable arrives under it.
const SessionWatchInbox = ReplyRoot + "._session_watch"

// SessionWatchDurable is the one durable consumer of the notification stream that the session watch
// creates and reads, with the shared wake subject (bus.LegionWakeTopic) as its one filter. It has one
// fixed name because one watch serves each hub: two readers of one durable would each take a share
// of the wakes, and a staging hub and a production hub each have a watch of their own.
const SessionWatchDurable = "theorem-session-watch-wake"

// SessionWatch is the grant of theorem-session's watch: create and read one named durable that
// filters notifications.legion.wake, plus a lookup of the private-projects list (STREAM.INFO and
// STREAM.MSG.GET on KV_envoy_private_projects), and nothing else. The lookup is there because a
// session whose token lists a private project is not suspended until the watch can read that
// project's private wakes.
//
// The durable's create subject carries the shared wake subject, so nats-server refuses a create of
// SessionWatchDurable whose one filter is not that subject. The watch creates the durable by the
// stream's name, so the grant needs no stream call on the notification stream. ProtectedConsumers
// lists the durable, so the auth service takes each of its calls but the info away from every
// other grant, and SessionWatchOwner keeps the create, the pull and the acknowledgements.
//
// The lookup is KVRead of the bucket: the stream's info, whose subjects filter lists the keys, and
// a stream message get of a key's last record by last_by_subj. With no consumer call on the
// bucket, nats.go's KeyValue Get, Keys, ListKeys and Watch fail. The grant holds no publish
// permission on any bucket subject. How the watch reads a key, and when its list is complete, is
// in cmd/cipherd/README.md.
//
// It subscribes only SessionWatchInbox, which the watch names as its connection's inbox prefix.
//
// Known limits, which nats-server does not check: it checks no permission on a consumer's deliver
// subject, so the create can make the durable a push consumer that delivers the wakes, or idle
// heartbeats, to a subject that the stream does not carry, as Edge describes; the clustered hub's
// nats-server 2.15.4 refuses such a create whose deliver subject is under $JS.API. The same create
// subject takes a request that sets both direct and sourcing: on a stream without interest
// retention, or on a clustered server, the server then makes an ephemeral push consumer named for
// the durable with a random suffix (jetstream_api.go, jsConsumerCreateRequest), with the same one
// filter, as often as the watch asks. Before the first hold, in one account, the server sends the
// answer to any of these requests to whatever reply subject the request names that the server
// does not reserve, a stream's subject among them.
func SessionWatch() Permissions {
	const durable = bus.Stream + "." + SessionWatchDurable
	publish := []string{
		jsAPI + "CONSUMER.CREATE." + durable + "." + bus.LegionWakeTopic,
		jsAPI + "CONSUMER.INFO." + durable,
		jsAPI + "CONSUMER.MSG.NEXT." + durable,
		jsAck + durable + ".>",
	}
	return built(Permissions{
		Publish:   append(publish, KVRead(bus.PrivateProjectsBucket)...),
		Subscribe: []string{SessionWatchInbox + ".>"},
	})
}

const ClickHouseCIDurable = "clickhouse-ci"

type clickHouseDurable struct{ stream, durable string }

func clickHouseDurables() []clickHouseDurable {
	return []clickHouseDurable{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, ClickHouseCIDurable}}
}

func ClickHouse() Permissions {
	var publish []string
	for _, d := range clickHouseDurables() {
		durable := d.stream + "." + d.durable
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durable,
			jsAPI+"CONSUMER.MSG.NEXT."+durable,
			jsAck+durable+".>",
		)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{inboxes}})
}

const ConsumerAgeInbox = ReplyRoot + "._consumer_age"

func ConsumerAge() Permissions {
	var publish []string
	for _, d := range clickHouseDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+d.stream+"."+d.durable,
			jsAPI+"STREAM.MSG.GET."+d.stream,
		)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{ConsumerAgeInbox + ".>"}})
}

const ConsumerDrillInbox = ReplyRoot + "._consumer_drill"

func ConsumerDrill() Permissions {
	const durable = bus.Stream + ".clickhouse-drill"
	return built(Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + durable,
			jsAPI + "CONSUMER.INFO." + durable,
			jsAPI + "CONSUMER.DELETE." + durable,
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
		},
		Subscribe: []string{ConsumerDrillInbox + ".>"},
	})
}

const SessionMoveInbox = ReplyRoot + "._session_move"

// SessionMove is the grant of the tool that moves one session from the old message path to the new
// one. It writes the records of moves (native.TransfersBucket) and no other store. It reads those
// records and their keys (TransferReads), the notification stream's info and stored messages, any
// consumer's info there, a session's selection record with the info of its store
// (consumernames.SessionBucket), its interests and its known-session record, and of the new path
// fan-out's places and the read service's records. The info of the known-session store lists the
// sessions that the listeners know, for a repair of every record. Each read is the leader's, since a
// move is decided on what the stream holds now. It asks the read service to end the list of any
// session (native.CatchupMoveEndPrefix). It holds no consumer create, delete, pull or ack, no mailbox,
// no direct get and no publish on a notification topic.
func SessionMove() Permissions {
	publish := append([]string{kvSubjects + native.TransfersBucket + ".>"}, TransferReads()...)
	publish = append(publish,
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		jsAPI+"CONSUMER.INFO."+bus.Stream+".*",
		jsAPI+"STREAM.INFO."+kvStream+consumernames.SessionBucket,
		jsAPI+"STREAM.INFO."+kvStream+bus.KnownSessionBucket,
	)
	for _, bucket := range []string{consumernames.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		publish = append(publish, jsAPI+"STREAM.MSG.GET."+kvStream+bucket)
	}
	publish = slices.Concat(publish, KVRead(native.FanoutBucket), KVRead(topology.SessionRecordsBucket))
	publish = append(publish, CatchupMoveEnds)
	return built(Permissions{Publish: publish, Subscribe: []string{SessionMoveInbox + ".>"}})
}

const CaptureReadInbox = ReplyRoot + "._capture_read"

func CaptureRead() Permissions {
	return built(Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable,
		},
		Subscribe: []string{CaptureReadInbox + ".>"},
	})
}

// CalloutUserLife is the longest the hub's auth callout keeps a user it admits, whatever its
// credential allows. nats-server closes a connection when its user ends, so a service's keeper logs
// in again before then; natscred.LoginLife holds the one value both read.
const CalloutUserLife = natscred.LoginLife

// AuditSubject is the subject nats-server publishes its JetStream audit events on, each in the
// account that serves the request.
const AuditSubject = "$JS.EVENT.ADVISORY.API"

// AuditAccountSubjects are the names under which the audit events reach their reader where several accounts
// have stores, one for each of them (AuditAccountSubject). An account may take one name from one other account
// alone, and each account with stores publishes AuditSubject.
const AuditAccountSubjects = "envoy.audit.*"

// AuditAccountSubject is the name of the events of the store account with this word.
func AuditAccountSubject(word string) string {
	return strings.TrimSuffix(AuditAccountSubjects, "*") + word
}

const AuditReadInbox = ReplyRoot + "._audit_read"

// AccountInfo is the subject of the request for an account's JetStream usage. It changes nothing, and
// nats-server publishes an audit event for it, with or without a reply subject.
const AccountInfo = jsAPI + "INFO"

// AuditRead is the audit reader's grant. Each audit event holds a request, its answer, and the
// caller's user, host and connection name, so the grant reads other clients' requests in every
// project. The one request that it may make is AccountInfo, which has a hub that nobody else asks
// publish an audit event. The reader names no reply subject with it, and may subscribe to none.
func AuditRead() Permissions {
	return Permissions{Publish: []string{AccountInfo, AuditReadInbox + ".>"}, Subscribe: []string{AuditSubject, AuditAccountSubjects}}
}

// AuditDrillStream is the stream each audit drill deletes. nats-server refuses the name at a create
// and at a restore, since it holds a path separator, so the delete always finds no stream.
const AuditDrillStream = "audit/drill"

const auditDrillDelete = jsAPI + "STREAM.DELETE." + AuditDrillStream

const AuditDrillInbox = ReplyRoot + "._audit_drill"

const AuditDrillControlInbox = ReplyRoot + "._audit_drill_control"

func AuditDrill() Permissions { return auditDrill(AuditDrillInbox) }

func AuditDrillControl() Permissions { return auditDrill(AuditDrillControlInbox) }

func auditDrill(inbox string) Permissions {
	return Permissions{
		Publish:   []string{auditDrillDelete, inbox + ".>"},
		Subscribe: []string{inbox + ".>"},
	}
}

const TopologyInbox = ReplyRoot + "._topology"

// Topology is the topology service's grant. It reads the stream info of KV_envoy_privacy_answer, which
// topology.Declared does not name: an earlier envoy-infra topology reads it, and stops at the first read that is refused.
// It updates the notification stream, whose session listener makes it, for deny_delete and deny_purge and for the lanes
// that ENVOY_TOPOLOGY_ADD_LANES names.
// It deletes topology.LeftoverStream, and no other stream. It reads the two stores of the role groups and writes the
// record of each group there, since the run that makes them writes the first ones (internal/rolestore.CreateGroup).
// It reads a stored controller feed receipt by sequence or by its subject (STREAM.MSG.GET of
// topology.ControllerFeedReceiptsStream): with it an operator shows that an edge resent nothing after
// its receipt. It is the one operator login that reads a receipt's body, which names a session, a
// stream and a sequence of any project, since STREAM.MSG.GET cannot be scoped to a project. The
// JetStream reader (JSRead), which a Legion pod signs in with, reads no stored message.
func Topology() Permissions {
	publish := []string{jsAPI + "INFO", jsAPI + "STREAM.MSG.GET." + topology.ControllerFeedReceiptsStream}
	for _, store := range topology.Declared() {
		stream := store.Name()
		publish = append(publish,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
		)
		publish = append(publish, declaredConsumerCalls(store)...)
	}
	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		publish = append(publish, jsAPI+"STREAM.MSG.GET."+kvStream+bucket,
			kvSubjects+bucket+"."+bus.RoleGroupSmall, kvSubjects+bucket+"."+bus.RoleGroupRest)
	}
	publish = append(publish, jsAPI+"STREAM.INFO.KV_envoy_privacy_answer", jsAPI+"STREAM.INFO."+bus.Stream, jsAPI+"STREAM.UPDATE."+bus.Stream)
	for _, reader := range topology.FanoutLogReaders() {
		publish = append(publish, consumerMakingCalls(reader.Stream, reader.Consumer)...)
	}
	publish = append(publish,
		jsAPI+"STREAM.INFO."+topology.LeftoverStream, jsAPI+"STREAM.DELETE."+topology.LeftoverStream,
		jsAPI+"CONSUMER.INFO."+topology.LeftoverStream+"."+topology.LeftoverStreamReader)
	return built(Permissions{Publish: publish, Subscribe: []string{TopologyInbox + ".>"}})
}

func declaredConsumerCalls(store topology.Store) []string {
	var calls []string
	for _, consumer := range store.Consumers {
		calls = append(calls, consumerMakingCalls(store.Name(), consumer)...)
	}
	return calls
}

func consumerMakingCalls(stream string, consumer topology.Consumer) []string {
	durable := stream + "." + consumer.Config.Durable
	return []string{
		jsAPI + "CONSUMER.INFO." + durable,
		jsAPI + "CONSUMER.CREATE." + durable,
		jsAPI + "CONSUMER.CREATE." + durable + ".>",
	}
}

const ReplyRoot = "_INBOX_envoy"

// ListenerAccountReplyPattern is the listeners' reply prefix for the store account whose word is
// word, _INBOX_envoy.listener.<listener id>.<word>.>. Of the listeners' prefixes, that account
// exports only this one to the listeners' account, so a push consumer's deliveries reach a listener
// only under that account's word. The account word is always the fourth token.
func ListenerAccountReplyPattern(word string) string {
	return accountReplyPrefix("*", word) + ".>"
}

// ListenerAccountReplyPrefix is ListenerAccountReplyPattern's prefix for the listener of machine
// machineID alone, the machine id in the listener's spelling (bus.ListenerSpelling), so a dotted id
// is one subject token. The listener's grant subscribes under it, so a connection of that listener
// whose inboxes begin with it is within its grant.
func ListenerAccountReplyPrefix(machineID, word string) string {
	return accountReplyPrefix(bus.ListenerSpelling(machineID), word)
}

func accountReplyPrefix(listener, word string) string {
	return ReplyRoot + ".listener." + listener + "." + word
}

func accountReplies(machineID string, storeWords []string) []string {
	replies := make([]string, len(storeWords))
	for i, word := range storeWords {
		replies[i] = ListenerAccountReplyPrefix(machineID, word) + ".>"
	}
	return replies
}

const MeasureInbox = ReplyRoot + "._measure"

const legacyMeasureInbox = "_INBOX_envoy_measure"

var streamConfigurationCalls = []string{
	jsAPI + "STREAM.CREATE.>",
	jsAPI + "STREAM.UPDATE.>",
	jsAPI + "STREAM.DELETE.>",
	jsAPI + "STREAM.RESTORE.>",
}

// ForCallout is p as the auth service answers it: no publish entry can reach a stream create,
// update, delete or restore (streamConfigurationCalls), and every other subject p allows it still
// allows, in lists of its own. An entry those calls contain (a create of one stream, or of every
// stream) is dropped; an entry that reaches one of them and other subjects too (a wildcard such as
// $JS.API.> or >) stays, and each call it reaches is added to the publish deny list, which
// nats-server applies after the allow list. One exception: the two audit drills keep the delete of
// audit/drill, a stream that cannot exist, with no deny for it, since a deny wins over an allow.
// internal/cipher/natscallout answers every connection but the operator's and the topology
// service's through it once the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is true, and infra/core
// renders every static user beside a callout through it once the hub's streamsOperatorMade input is
// true (core.Authorization.StreamsOperatorMade), so no other client can make, change or remove a
// stream: a create or an update carries a configuration of the caller's choosing, and a source or a
// republish in it reads every stream of the account, since nats-server checks a republish
// destination only against the stream's own subjects. The topology service keeps Topology whole,
// the create and update of each stream of topology.Declared by name, the update of the log and the
// delete of topology.LeftoverStream, since the topology Job makes the first from that table and adds
// lanes to the log, and no other login could remove the last outside a hold; so its account can read
// every stream that way, and a deployment runs it only in that Job. The operator's grant holds stream
// calls only while the writer hold is held (Operator), and every other start beside the auth service
// reads its streams and makes none (bus.StreamsOperatorMadeEnvVar).
//
// A bucket's writer (KVWrite) keeps its stream info, its direct and stream gets, its key writes,
// its watchers' consumer calls and their flow-control replies; the listener's grant keeps the
// notification stream's info and stored-message get. Measure holds no stream call to remove. No
// grant of this package holds a wildcard that reaches one of the calls, so none of them is answered
// with a deny. The static sets stay as they are: a hub that runs no auth service renders them, and
// so does a hub beside one whose streamsOperatorMade input is unset, and the programs of either
// make their own streams. An auth service whose BROKER_NATS_STREAMS_OPERATOR_MADE is false answers
// each grant whole too.
func ForCallout(p Permissions) Permissions {
	var publish []string
	if p.Publish != nil {
		publish = make([]string, 0, len(p.Publish))
	}
	deny := slices.Clone(p.PublishDeny)
	for _, entry := range p.Publish {
		if entry == auditDrillDelete {
			publish = append(publish, entry)
			continue
		}
		tokens := strings.Split(entry, ".")
		if slices.ContainsFunc(streamConfigurationCallTokens, func(call []string) bool { return bus.TokensContain(call, tokens) }) {
			continue
		}
		publish = append(publish, entry)
		for index, call := range streamConfigurationCallTokens {
			if bus.TokensOverlap(tokens, call) && !slices.Contains(deny, streamConfigurationCalls[index]) {
				deny = append(deny, streamConfigurationCalls[index])
			}
		}
	}
	return Permissions{
		Publish:       publish,
		Subscribe:     slices.Clone(p.Subscribe),
		PublishDeny:   deny,
		SubscribeDeny: slices.Clone(p.SubscribeDeny),
	}
}

var streamConfigurationCallTokens = func() [][]string {
	tokens := make([][]string, len(streamConfigurationCalls))
	for index, call := range streamConfigurationCalls {
		tokens[index] = strings.Split(call, ".")
	}
	return tokens
}()

type OperatorPhase string

const (
	OperatorPhaseReleased OperatorPhase = "released"
	OperatorPhasePrepare  OperatorPhase = "prepare"
	OperatorPhaseHeld     OperatorPhase = "held"
)

// OperatorPhases are the phases of the writer hold in their order.
func OperatorPhases() []OperatorPhase {
	return []OperatorPhase{OperatorPhaseReleased, OperatorPhasePrepare, OperatorPhaseHeld}
}

const OperatorInbox = ReplyRoot + "._operator"

const HoldBarrierStream = "ENVOY_HOLD_BARRIER"

const measureStream = topology.MeasureStream

func copiedBuckets() []string {
	return []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.CIStateBucket}
}

func otherProtectedBuckets() []string {
	return []string{kvStream + bus.LegionAgentBucket, kvStream + bus.DPoPProofBucket, kvStream + bus.WebhookRedeliveryBucket}
}

func otherDeclaredStreams() []string {
	return append([]string{bus.Stream}, otherProtectedBuckets()...)
}

// FanoutSignCalls are the operator's calls for envoy-infra fanout sign, which checks a slice's note of a
// lost message: it gives each server the lead of the log or of the mailboxes in turn, reads messages there
// by number, and reads and ends the note. They reach no other key of native.FanoutBucket.
func FanoutSignCalls() []string {
	return []string{
		jsAPI + "STREAM.LEADER.STEPDOWN." + bus.Stream,
		jsAPI + "STREAM.LEADER.STEPDOWN." + native.MailboxStream,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		jsAPI + "STREAM.MSG.GET." + native.MailboxStream,
		jsAPI + "DIRECT.GET." + kvStream + native.FanoutBucket + "." + fanoutSigns,
		fanoutSigns,
	}
}

const fanoutSigns = kvSubjects + native.FanoutBucket + ".sign.*"

func operatorReleased() []string {
	publish := []string{
		jsAPI + "INFO",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.INFO." + topology.CICopiesStream,
		jsAPI + "CONSUMER.INFO." + topology.CICopiesStream + "." + bus.DispatchCIDurable,
		jsAPI + "STREAM.INFO." + kvStream + consumernames.SessionBucket,
	}
	for _, bucket := range copiedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+kvStream+bucket)
	}
	publish = append(publish, FanoutSignCalls()...)
	publish = append(publish, CatchupOperatorCalls()...)
	return append(publish,
		jsAPI+"STREAM.MSG.GET."+kvStream+consumernames.SessionBucket,
		bus.StreamConsumerNamesSubject,
		jsAPI+"CONSUMER.INFO."+bus.Stream+".*",
		jsAPI+"STREAM.INFO."+measureStream,
	)
}

func operatorPrepare() []string {
	publish := append(operatorReleased(), jsAPI+"CONSUMER.CREATE."+bus.Stream+".*")
	for _, stream := range otherProtectedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream)
	}
	return publish
}

func operatorHeld() []string {
	publish := append(operatorPrepare(),
		jsAPI+"STREAM.CREATE."+HoldBarrierStream,
		jsAPI+"STREAM.DELETE."+HoldBarrierStream,
		jsAPI+"STREAM.LIST",
		jsAPI+"STREAM.NAMES",
		jsAPI+"CONSUMER.LIST.*",
		jsAPI+"CONSUMER.DELETE."+bus.Stream+".*",
		jsAPI+"STREAM.CREATE."+measureStream,
		kvSubjects+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.CREATE."+kvStream+consumernames.SessionBucket,
		jsAPI+"STREAM.SNAPSHOT."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.ACK."+kvStream+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.RESTORE."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.RESTORE."+kvStream+consumernames.SessionBucket+".*",
	)
	for _, bucket := range copiedBuckets() {
		stream := kvStream + bucket
		publish = append(publish,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
			jsAPI+"STREAM.DELETE."+stream,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
			kvSubjects+bucket+".hold.barrier.*",
		)
	}
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish, jsAPI+"STREAM.CREATE."+stream)
	}
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish, jsAPI+"STREAM.UPDATE."+stream)
	}
	publish = append(publish, jsAPI+"STREAM.DELETE.*", jsAPI+"CONSUMER.DELETE.*.*")
	publish = append(publish, jsAPI+"STREAM.MSG.GET."+topology.CICopiesStream, jsAPI+"STREAM.PURGE."+topology.CICopiesStream)
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
	}
	return append(publish, operatorHeldRows()...)
}

// Operator is the grant of the administrator's login in phase, a phase of the writer hold. A phase
// outside the three, as while the hold row cannot be read, gets the released grant without the
// deletes of the role service's stores (RoleServiceStores) and without the write on fan-out's notes
// of a loss (FanoutSignCalls), since a hold may stand then.
func Operator(phase OperatorPhase) Permissions {
	var publish []string
	switch phase {
	case OperatorPhaseReleased:
		publish = append(operatorReleased(), roleServiceStoreDeletes()...)
	case OperatorPhasePrepare:
		publish = append(operatorPrepare(), roleServiceStoreDeletes()...)
	case OperatorPhaseHeld:
		publish = operatorHeld()
	default:
		publish = withoutFanoutSigns(operatorReleased())
	}
	return operatorGrant(phase, publish)
}

// HeldClientsOperator is the grant of the administrator's login in the account CLIENTS while the hold
// row reads held at a layout step: Operator(prepare) without the deletes of the role service's stores
// (RoleServiceStores) and without the write on fan-out's notes of a loss (FanoutSignCalls). The two differ
// because a hold must not let this login delete a store that a move reads, or write a store of fan-out:
// under a hold, the operator user of the account that holds the store has both (OperatorHeldIn).
func HeldClientsOperator() Permissions {
	return operatorGrant(OperatorPhasePrepare, withoutFanoutSigns(operatorPrepare()))
}

func withoutFanoutSigns(publish []string) []string {
	return slices.DeleteFunc(publish, func(call string) bool { return call == fanoutSigns })
}

func operatorGrant(phase OperatorPhase, publish []string) Permissions {
	grant := WithFlowControlDeny(Permissions{Publish: publish, Subscribe: []string{OperatorInbox + ".>"}})
	if phase == OperatorPhaseHeld {
		return withRoleLeaseKeyDeny(grant, RoleLeaseKeys())
	}
	return WithRoleLeaseKeyDeny(grant)
}

const holdProbeSubject = "_ENVOY_HOLD_PROBE.none"

func HoldProbe() Permissions {
	return built(Permissions{Publish: []string{holdProbeSubject}, Subscribe: []string{holdProbeSubject}})
}

const systemAccountPrefix = "$SYS"

// NamesSystemSubject is the first entry of p that reaches a subject of the system account, and false
// where p has none. It passes over LoginSubject in exactly the four grants that hold it, RoleStorage,
// RoleService, CatchupAnswer and Fanout, with the allows of their builders in the same order and at
// least their denies, and in no other grant.
func NamesSystemSubject(p Permissions) (string, bool) {
	for _, entries := range [...][]string{p.Publish, p.Subscribe} {
		for _, entry := range entries {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				continue
			}
			first, _, _ := strings.Cut(fields[0], ".")
			if first == systemAccountPrefix || first == "*" || first == ">" {
				if asksAboutItsLogin(p) {
					return "", false
				}
				return entry, true
			}
		}
	}
	return "", false
}

func OpenDirection(p Permissions) (string, bool) {
	blank := func(entry string) bool { return strings.TrimSpace(entry) == "" }
	switch {
	case len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, blank):
		return "publish", true
	case len(p.Subscribe) == 0 || slices.ContainsFunc(p.Subscribe, blank):
		return "subscribe", true
	}
	return "", false
}

func union(a, b []string) []string {
	for _, entry := range b {
		if !slices.Contains(a, entry) {
			a = append(a, entry)
		}
	}
	return a
}
