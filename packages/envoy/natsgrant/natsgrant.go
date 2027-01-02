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

func logReads() []string {
	return []string{
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		jsAPI + "INFO",
		jsAPI + "STREAM.NAMES",
	}
}

func laneDenies() []string {
	return []string{dispatchLane, githubLane, ciLane, bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
}

func listenerGrant(machineID string, storeWords []string) Permissions {
	publish := slices.Concat([]string{bus.NotificationTopicPrefix + ">"}, logReads(), []string{
		jsAPI + "STREAM.CREATE." + bus.Stream,
		jsAPI + "STREAM.UPDATE." + bus.Stream,
		bus.StreamConsumerNamesSubject,
		jsAPI + "CONSUMER.INFO." + bus.Stream + ".*",
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*." + native.SessionListPrefix + ">",
		jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".*",
	}, KVRead(native.PresenceBucket), []string{jsAPI + "DIRECT.GET." + kvStream + native.PresenceBucket}, TransferReads())
	return Permissions{
		Publish:       publish,
		Subscribe:     append([]string{inboxes, bus.TransferReplyPrefix + ">"}, accountReplies(machineID, storeWords)...),
		PublishDeny:   laneDenies(),
		SubscribeDeny: []string{ciLane},
	}
}

func durableUpkeep() []string {
	calls := []string{
		jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + bus.ClickHouseDurable,
		jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + bus.RetentionDurable,
	}
	for generation := 1; bus.RetentionDurableName(generation) != bus.RetentionDurable; generation++ {
		calls = append(calls, jsAPI+"CONSUMER.DELETE."+bus.Stream+"."+bus.RetentionDurableName(generation))
	}
	return calls
}

func checkWaitCalls() []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*." + githubLane,
		jsAPI + "CONSUMER.DELETE." + bus.Stream + ".*",
	}
}

// Listener is the static part of envoy-listener's grant as machine machineID. ListenerEntry adds what
// the listener asks of the role service and of the list of private projects, and everything that renders
// a listener's user or answers its sign-in renders ListenerEntry.
//
// On the notification stream it holds: each notification topic but the lanes of other programs; the read
// of the stream and of its stored messages; the create and update with which a start that owns the stream
// makes it, and the names and states of its consumers, with which that start finds one that still reads
// subjects of an older stream; a consumer on the session lists (native.SessionListPrefix) alone, from which
// the listener knows who follows a topic, and the pulls from it; the create of ClickHouse's durable; and the
// create of the durable that keeps the stream's messages (bus.RetentionDurable) with the delete of those of
// earlier generations. For a caller that waits for a pull request's checks (listenerwire.CheckWaitPath) it
// makes a consumer on GitHub's topics alone, and deletes it as the wait ends. NATS compares a consumer's name
// as one token, so the pull and the delete name no consumer: the auth service and a hub refuse them on each
// protected consumer of another program (ProtectedConsumers.Deny).
//
// It then holds the calls of its own buckets (bus.ListenerBuckets), the merge-state bucket's purge,
// which retires a record's earlier generations without leaving a tombstone in that unexpiring bucket
// (internal/mergestate), the reads of the CI copies, and the reads of the sessions' presence and of the
// records of session moves (TransferReads), of which it writes none.
//
// It has a direct get of no store that it writes. The server answers a direct get with the stored message
// itself, on whatever reply subject the asker names, so a login with both rights could put a message of its
// own on a subject that it may not publish. The listener reads those stores from their leader
// (bus.WithStreamMessageReads), whose answer is JSON.
//
// It subscribes every reply inbox, the addresses of the server's answers about the records of moves
// (bus.TransferReplyPrefix), and the listener's own reply prefix of each store account
// (ListenerAccountReplyPrefix), whose words are storeWords: natslayout.StoreAccountWords, which this package
// cannot call, since natslayout imports it. It names each word and never the prefix above them, because the
// role service's replies to a listener lie below that prefix too (native.RoleServiceReplyPrefix), and a
// listener whose own projects differ from its entry has to be refused those replies.
//
// It denies Dispatch's lane, GitHub's lane and the CI lane. The listener that receives GitHub's webhook
// takes WebhookListener instead. The protected families' denies (FamilyDeny) keep it from the lanes, the
// stores and the presence records that earlier listeners wrote.
func Listener(machineID string, storeWords []string) Permissions {
	grant := listenerGrant(machineID, storeWords)
	for _, bucket := range []string{bus.LegionAgentBucket, bus.CIStateBucket, bus.MergeStateBucket} {
		grant.Publish = append(grant.Publish, kvWriteFromLeader(bucket)...)
	}
	grant.Publish = append(grant.Publish, spentProofCalls()...)
	grant.Publish = append(grant.Publish,
		jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket,
		jsAPI+"STREAM.MSG.GET."+topology.CICopiesStream,
		jsAPI+"STREAM.INFO."+topology.CICopiesStream,
	)
	grant.Publish = append(grant.Publish, durableUpkeep()...)
	grant.Publish = append(grant.Publish, checkWaitCalls()...)
	return built(grant)
}

// DispatchReplyPrefix is the reply prefix of the Dispatch whose user holds Dispatch(machineID):
// ReplyRoot.dispatch.<machine id>, the machine id in the listener's spelling (bus.ListenerSpelling),
// so a dotted id, such as a fully qualified host name, is one subject token. Dispatch's grant
// subscribes every subject under it, and no other grant's allow entry reaches its outbox token
// (<prefix>.outbox).
func DispatchReplyPrefix(machineID string) string {
	return ReplyRoot + ".dispatch." + bus.ListenerSpelling(machineID)
}

// DispatchEndpointsReplyPrefix is where the endpoints for Dispatch (native.DispatchEndpoints) answer that
// Dispatch's requests. It lies beside the outbox's inbox, which takes any message under it as the stream's
// answer.
func DispatchEndpointsReplyPrefix(machineID string) string {
	return DispatchReplyPrefix(machineID) + ".endpoints"
}

// DispatchPublisherReplyPrefix is where the stream acknowledges what Dispatch's own publisher stores
// (envoybus.ConnectPublisher).
func DispatchPublisherReplyPrefix(machineID string) string {
	return DispatchReplyPrefix(machineID) + ".publisher"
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

func KVRead(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
	}
}

func kvWriteFromLeader(bucket string) []string {
	return slices.DeleteFunc(KVWrite(bucket), func(call string) bool { return strings.HasPrefix(call, jsAPI+"DIRECT.GET.") })
}

func spentProofCalls() []string {
	const stream = kvStream + bus.DPoPProofBucket
	return append(KVRead(bus.DPoPProofBucket),
		jsAPI+"STREAM.CREATE."+stream,
		jsAPI+"STREAM.UPDATE."+stream,
		kvSubjects+bus.DPoPProofBucket+".>",
	)
}

func kvWatch(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "DIRECT.GET." + stream + ".>",
		jsAPI + "STREAM.MSG.GET." + stream,
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DELETE." + stream + ".>",
		jsFlow + stream + ".>",
	}
}

// PrivateProjectsRead are the two reads of the list of private projects, each answered by the stream's
// leader.
func PrivateProjectsRead() []string { return KVRead(bus.PrivateProjectsBucket) }

// PrivateProjectsWrite are the calls with which Dispatch, and nobody else, keeps the list of private
// projects.
func PrivateProjectsWrite() []string {
	const stream = kvStream + bus.PrivateProjectsBucket
	return append(PrivateProjectsRead(),
		jsAPI+"CONSUMER.CREATE."+stream+".>",
		jsAPI+"CONSUMER.DELETE."+stream+".>",
		jsFlow+stream+".>",
		kvSubjects+bus.PrivateProjectsBucket+".>",
	)
}

func DispatchDurables() []string {
	return []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable, bus.DispatchPullRequestDurable}
}

// TransferReads are the two reads of the records of session moves (native.TransfersBucket), each
// answered by the stream's leader: its info, whose subjects are the keys, and its stored-message get.
// A direct get is no part of them: a replica answers one, and its answer to a missing key can be
// older than a record that the leader holds. A listener asks on addresses under
// bus.TransferReplyPrefix, since Host hears the ordinary inbox.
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

// Dispatch is the grant of Dispatch's one NATS user, which no listener shares: the listener beside
// envoy-dispatch signs in under an entry of its own kind (DispatchListener). No session connects as this
// user either, so it holds none of the session's grant: it is a direct publish to a session's frames, or a
// subscription to its control subject, that is refused. The user's reach is the whole server even so: its
// _INBOX.> subscription receives every reply any client gets; the create on delivery-events, with a filter
// in its subject or none, lets it create that durable on any filter, so it can read any retained
// notification; and a consumer it creates can deliver any payload onto a session's frames, since NATS checks
// no push consumer's deliver subject.
//
// Publish, in this order: each notification topic that its denies leave, the reads of the notification
// stream, the reads and watches of the two stores in which it looks up who holds a role
// (bus.RoleClaimBucket, bus.SessionBucket), which it does not write, the CI state and merge-state buckets,
// the origin record of a person's direct send, the private form of a project's Legion records, the stream
// calls and acknowledgements of each durable it takes over (DispatchDurables), the CI intake's
// calls, the merge bot's runner durable's calls, the KV calls for its webhook-redelivery bucket, every
// session's agent stream control subject, the document-room subjects, the opening and the lines to each
// session of the ACP relay (package acprelay), the sessions' presence records' two leader reads (KVRead) and
// batched direct get, which lists every session without a consumer, since a create under a free name would
// cover each other reader of that bucket too, the requests to the endpoints for this Dispatch
// (native.DispatchEndpoints), the read of the held roles from the role service (native.RoleHoldersSubject)
// under its own machine id in the listener's spelling, and last the question who follows a topic (FanoutAsk).
// Subscribe: every session's agent stream frames, the document-room subjects, every subject under Dispatch's
// reply prefix (DispatchReplyPrefix), its reply prefix of each store account, whose words are storeWords as
// Listener takes them, and fan-out's answers (FanoutDispatchAnswers).
//
// The topology declares dispatch-ci on ENVOY_CI_COPIES and dispatch-ci-receipts on
// ENVOY_CI_RECEIPTS, and Dispatch's CI intake only binds them, so the grant holds no create of
// either. The intake creates dispatch-ci-notifications on the notification stream itself with
// action create (bus.Client.CreateCIDurable), as a release that reads the combined lane creates
// dispatch-ci there.
// The create of several filter subjects uses no filter token in its subject. The intake never
// deletes a CI durable: under interest retention, deleting it removes its unread messages.
//
// Its publish deny is the listener's resume lane (resumeLane) alone. It allows Dispatch's lane, since
// envoy-dispatch's outbox publishes every event there as this user.
//
// The auth service issues this grant, and a hub renders it, with the protected families' denies
// (FamilyDeny), which refuse both stream barriers. A deployment compares Dispatch's entry, which holds
// this function's output (cmd/dispatch-grant), across releases, so a deny that Dispatch's grant
// gains goes there and not here. For the same reason this grant allows the CI lane, which Dispatch
// never publishes. No session connects as this user, so no session publishes on that lane through
// it.
//
// Dispatch publishes CI repair and replay messages on GitHub's lane. NATS applies a deny before
// an allow, so no deny covers a part of that lane.
//
// It may publish the kept lane (bus.KeptTopicPrefix), the takeover lane (bus.TakeoverSubjectPrefix) and
// every public wake subject: the outbox keeps a role route's copy on the kept lane
// (internal/dispatch/outbox/role.go). It may publish every session's agent subject too
// (contracts.LegacyAgentSubject): Dispatch queues a person's targeted message there for a session that
// no longer runs (internal/dispatch/api/conversations/message_queue_publish.go).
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
	publish := slices.Concat([]string{bus.NotificationTopicPrefix + ">"}, logReads(),
		kvWatch(bus.RoleClaimBucket), kvWatch(bus.SessionBucket), KVWrite(bus.CIStateBucket), KVWrite(bus.MergeStateBucket))
	publish = append(publish, bus.DirectSendOriginSubject, contracts.PrivateSubject("*", contracts.DispatchRecordTopicPrefix+">"))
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
	publish = append(publish, contracts.AgentStreamControlSubject("*"), bus.RoomSubjectPrefix+">", acprelay.Subject("*", "open"), acprelay.Subject("*", "down.*"))
	publish = append(publish, KVRead(native.PresenceBucket)...)
	publish = append(publish, jsAPI+"DIRECT.GET."+kvStream+native.PresenceBucket)
	publish = append(publish, dispatchEndpointSubjects(machineID)...)
	publish = append(publish, roleCall(native.RoleHoldersSubject(bus.ListenerSpelling(machineID)))...)
	publish = append(publish, FanoutAsk)
	subscribe := []string{inboxes, contracts.AgentStreamFramesSubject("*"), bus.RoomSubjectPrefix + ">", acprelay.Subject("*", "up.*"), DispatchReplyPrefix(machineID) + ".>"}
	subscribe = append(subscribe, accountReplies(machineID, storeWords)...)
	subscribe = append(subscribe, FanoutDispatchAnswers+".>")
	return built(Permissions{
		Publish:     publish,
		Subscribe:   subscribe,
		PublishDeny: []string{resumeLane},
	})
}

// DispatchListener is the grant of the listener beside envoy-dispatch, which signs in under an entry of its
// own kind (KindDispatchListener): of Listener's grant, what this listener uses. It receives no webhook and
// takes no broker token, so of the CI state, merge state and spent-proof buckets it holds only what raises
// their copies and makes the last of them, and neither ClickHouse's durable nor the one that keeps the
// stream's messages is its to make.
//
// Of Dispatch's lane it writes the copies that its send route stores for Dispatch, each for one
// session, on the subject that native.DispatchAgentSubject makes: Dispatch names a project in the send,
// or none (contracts.NoProject). Nothing else of that lane is its to write, since Dispatch's outbox
// publishes the events there. A deny beats an allow in NATS, so it denies each other family of the lane
// by name, and each subject of the lane with fewer or more tokens than those copies have. That leaves
// open one with as many, in a family that contracts.SubjectProjectFamilies does not name. The publish
// route refuses every topic of the lanes of Dispatch, GitHub and CI itself, those copies' subjects too.
//
// It holds the listener's side of the endpoints for the Dispatch of its machine id
// (native.DispatchEndpoints): their requests in the endpoints' queue group alone
// (bus.DispatchEndpointsQueue), since a plain subscription would take a second copy of each, and the
// answers, but no request, which Dispatch alone makes.
//
// Dispatch's own rights are not here: a fault in this listener can then not speak as Dispatch, and one
// in Dispatch cannot speak to the role service as a listener.
func DispatchListener(machineID string, storeWords []string) Permissions {
	grant := publishing(listenerGrant(machineID, storeWords), dispatchLane)
	grant.Publish = append(grant.Publish, kvWriteFromLeader(bus.LegionAgentBucket)...)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.CREATE."+kvStream+bus.DPoPProofBucket)
	for _, bucket := range []string{bus.CIStateBucket, bus.MergeStateBucket, bus.DPoPProofBucket} {
		grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+kvStream+bucket, jsAPI+"STREAM.UPDATE."+kvStream+bucket)
	}
	served := dispatchEndpointsServed(machineID)
	grant.Publish = append(grant.Publish, served.Publish...)
	grant.Subscribe = append(grant.Subscribe, served.Subscribe...)
	grant.PublishDeny = append(grant.PublishDeny, dispatchLaneButSessionCopies()...)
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
		},
		Subscribe: []string{
			listenerwire.GitHubRepositoryCacheSubject,
			inboxes,
		},
	})
}

const githubRateLane = contracts.GithubRateTopicPrefix + ">"

// Host is the grant of a host's NATS user, which the sessions on the host share: every session's rights
// (SessionPattern), the reads of the notification stream, the subscription to each reply inbox and to each
// notification topic but the CI lane. Of the notification topics it publishes those that the lanes' denies,
// the private wakes' and the protected families' leave. It reaches no bucket and no consumer. No right of it
// names machineID, which keeps the users of two hosts apart where a hub names them.
func Host(machineID string) Permissions {
	agent := SessionPattern()
	outside := slices.DeleteFunc(agent.Subscribe, func(entry string) bool {
		return strings.HasPrefix(entry, bus.NotificationTopicPrefix)
	})
	return built(Permissions{
		Publish:       union(append([]string{bus.NotificationTopicPrefix + ">"}, logReads()...), agent.Publish),
		Subscribe:     append([]string{inboxes, bus.NotificationTopicPrefix + ">"}, outside...),
		PublishDeny:   append(laneDenies(), contracts.LegionWakeSubject("*"), levelOnePrivateWakes, bus.PrivateLegionWakeSubjects()),
		SubscribeDeny: []string{ciLane},
	})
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
	streams := []string{native.MailboxStream, native.RoleMailboxStream}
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
// heartbeats, to a subject that the stream does not carry, and the server delivers wherever a client
// subscribes that subject; the clustered hub's nats-server 2.15.4 refuses such a create whose deliver
// subject is under $JS.API. The same create subject takes a request that sets both direct and sourcing: on a stream without interest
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
// It deletes topology.LeftoverStream, and no other stream.
func Topology() Permissions {
	publish := []string{jsAPI + "INFO"}
	for _, store := range topology.Declared() {
		stream := store.Name()
		publish = append(publish,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
		)
		publish = append(publish, declaredConsumerCalls(store)...)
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
	}
	for _, bucket := range bus.CopiedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+kvStream+bucket)
	}
	publish = append(publish, FanoutSignCalls()...)
	publish = append(publish, CatchupOperatorCalls()...)
	return append(publish,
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
	)
	for _, bucket := range bus.CopiedBuckets() {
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
