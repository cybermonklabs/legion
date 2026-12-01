// Package natsgrant is the one table of NATS grants Envoy's clients hold: the sets a hub renders
// into its static authorization (packages/envoy/infra/core wraps each as the rules a User takes) and
// the grants the auth service answers a connection with (internal/cipher/natscallout). Both read
// the same functions, so a hub's static user and a connection the auth service admits for the same
// kind hold the same lists, built from the names internal/bus and internal/contracts export.
//
// Each call returns lists of its own, so a caller may narrow a grant without changing another's.
package natsgrant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Permissions are one NATS user's publish and subscribe allow lists, and the deny lists nats-server
// applies after them: a subject an allow entry admits and a deny entry names is refused. A deny
// list narrows a direction and never opens one: a direction whose allow list is empty is every
// subject however many deny entries stand beside it, which OpenDirection refuses. A subscribe entry
// may carry a queue group after a space, as nats-server's configuration writes one.
type Permissions struct {
	Publish, Subscribe         []string
	PublishDeny, SubscribeDeny []string
}

// The subject spaces of NATS itself that nats.go sends JetStream and KV calls in. nats.go exports
// no name for them.
const (
	jsAPI      = "$JS.API." // the JetStream API
	jsAck      = "$JS.ACK." // a consumer's acknowledgements
	jsFlow     = "$JS.FC."  // an ordered consumer's flow-control replies
	kvStream   = "KV_"      // the stream behind a KV bucket, KV_<bucket>
	kvSubjects = "$KV."     // a KV bucket's keys, $KV.<bucket>.<key>
)

// inboxes matches every reply inbox nats.go makes.
const inboxes = nats.InboxPrefix + ">"

// listenerGrant is the grant every user that runs envoy-listener holds as machine machineID, built
// from Envoy's own names: Listener adds the session consumers' calls to it (sessionConsumerCalls),
// ListenerHost those and the subscribe to every notification topic, Dispatch what Dispatch itself
// needs, and Host the session's entries. Publish, in this order:
//   - every notification topic (bus.NotificationTopicPrefix): the stream's subjects, the role
//     lanes, every exception lane, the session relay subjects (bus.DeliverSubjectPrefix), and any
//     other topic the listener publishes over core NATS, a role lane's forward among them
//     (/v1/messages/publish refuses by name a notifications. topic no stream subject captures);
//   - the stream's info, create and update, its stored-message get, its durable's
//     (bus.ListenerDurable) info and create, the durable's acknowledgements, and JetStream's
//     account info. The stored-message get reads one stored message at a time and can create,
//     change or delete nothing; SessionPattern does not hold it, so no session reads the stream's
//     stored messages itself and each takes its own from the consumer its listener relays;
//   - for each bucket of bus.ListenerBuckets in turn (the buckets the listener's keeper raises),
//     the calls nats.go's KV makes and the raise a start sends (KVWrite): the bucket's stream
//     info, create and update, direct and stream message gets, writes to its keys, its watchers'
//     consumer create and delete, and their flow-control replies;
//   - the purge of the interest bucket, which its delete-marker collection sends.
//
// Subscribe: reply inboxes, then the role lanes in the machine's queue group (bus.ListenerQueue),
// which a listener of an earlier release subscribes in, and in the queue group every listener
// shares (bus.RoleLaneQueue). Every user built on this grant runs a listener that subscribes a
// role lane, Dispatch's user included (the envoy-listener beside envoy-dispatch), so each holds
// both groups.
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
	}
	// Each bucket named here is granted to every user built on this grant: the listener's own,
	// the host user a host's sessions share (Host) and Dispatch's. What that lets a session on a
	// host write, and where it is narrowed, is the README's to say
	// (packages/envoy/infra/README.md, "Permission sets").
	for _, bucket := range bus.ListenerBuckets() {
		publish = append(publish, KVWrite(bucket)...)
	}
	publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bus.InterestBucket)
	return Permissions{
		Publish: publish,
		Subscribe: []string{
			inboxes,
			contracts.RoleTopicPrefix + "> " + bus.ListenerQueue(machineID),
			contracts.RoleTopicPrefix + "> " + bus.RoleLaneQueue,
		},
	}
}

// sessionConsumerCalls are the calls bus.SessionConsumers makes, which only the sets of a user no
// session shares hold (Listener and ListenerHost): consumer create, with and without a filter
// subject in its subject, info, delete, pull (CONSUMER.MSG.NEXT) and acknowledgements, each on any
// consumer of the stream, since a session consumer is named for its session
// (bus.SessionConsumerName), and the stream's consumer list, which a listener that starts relaying
// every session at once reads instead of one info each
// (bus.SessionConsumers.ListSessionConsumers). A NATS wildcard is a whole token, so these reach
// every consumer of the stream, other listeners' durables and Dispatch's included, and a consumer
// created through them can deliver the stream's messages to any subject. That reach is the
// listener user's alone: Dispatch and Host keep their per-durable scope and hold none of these, so
// the listener those users run refuses every registration that asks for consumer delivery 503
// no_grant (the consumer call returns bus.ErrConsumerNotGranted), writes nothing of the session it
// names, and keeps only its own durable.
func sessionConsumerCalls() []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*.>",
		jsAPI + "CONSUMER.INFO." + bus.Stream + ".*",
		jsAPI + "CONSUMER.DELETE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".*",
		jsAPI + "CONSUMER.LIST." + bus.Stream,
		jsAck + bus.Stream + ".*.>",
	}
}

// Listener is the grant envoy-listener needs as machine machineID: the listener grant
// (listenerGrant), then the session consumers' calls (sessionConsumerCalls), which only this set
// and ListenerHost hold, and the session consumers' selection bucket's leader read and key writes
// (KVRecordStore of consumernames.SessionBucket), which the fresh consumer naming mode keeps and
// the operator alone creates. A hub that renders this set for its own listener gives that listener
// consumer delivery; a listener connecting as a host or Dispatch user does not have it, and has no
// session of its own registered at all: every registration it cannot give a consumer is refused by
// name and writes nothing.
func Listener(machineID string) Permissions {
	grant := listenerGrant(machineID)
	grant.Publish = append(grant.Publish, sessionConsumerCalls()...)
	grant.Publish = append(grant.Publish, KVRecordStore(consumernames.SessionBucket)...)
	return grant
}

// ListenerHost is the grant of a listener's own NATS user, one no session shares, as machine
// machineID: the listener's set (Listener), the session consumers' calls included, then a
// subscribe to every notification topic (bus.NotificationTopicPrefix) that nothing now uses. It
// existed for the opt-in that had a listener hold a core subscription on notifications.> for the
// sessions it served, and that opt-in went with the listener's push to a session's serving port,
// so this set grants the listener's set and the one subscribe nothing reads. It keeps the
// subscribe rather than dropping it, and so stays a set of its own rather than an alias, because a
// change to a set rewrites every hub's rendered authorization: it replaces a VM hub's instance and
// reaches a clustered hub only as a live reload, which is left to later work. The set holds none
// of the session's publish entries, so a process connecting as this user can neither publish a
// session's agent stream frames nor subscribe to a session's control subject. Host stays the set
// of a user a host's sessions share.
func ListenerHost(machineID string) Permissions {
	grant := Listener(machineID)
	grant.Subscribe = append(grant.Subscribe, bus.NotificationTopicPrefix+">")
	return grant
}

// edgeInboxPrefix begins the inbox prefix of every edge listener (EdgeInboxPrefix).
const edgeInboxPrefix = "_INBOX_envoy_edge_"

// EdgeInboxPrefix is the inbox prefix of every connection the edge listener of machine machineID
// makes (cmd/listener in edge mode, nats.CustomInboxPrefix): _INBOX_envoy_edge_<machine id>. So
// its request replies and its push consumers' deliveries arrive under a prefix of its own, which
// Edge subscribes in place of every reply inbox, and one edge machine is delivered no other
// machine's replies. Edge refuses a machine id that is not one subject token, so no machine's
// prefix covers another's.
func EdgeInboxPrefix(machineID string) string {
	return edgeInboxPrefix + machineID
}

// EdgeRelayReplyPrefix is the receipt family of the edge listener of machine machineID:
// bus.RelayReplyPrefix followed by the machine id, under which its session relay names a relay
// frame's receipt subject (that family, then a nuid, the session id and a token). Edge subscribes
// only its own machine's family, so no edge machine subscribes another machine's receipts, and
// since it can
// change no stream's subjects, no stream it reads captures them. It publishes every edge
// machine's (bus.RelayReplyPrefix): the listener serving a session's relay socket may be another
// edge machine than the one holding the session's consumer, and it publishes the receipt on the
// owner's family. So one edge machine can forge a receipt for another machine's frame, which adds
// nothing past the reach Edge already leaves it: it can update or delete any consumer of the
// stream. Edge refuses a machine id that is not one subject token, so no machine's family covers
// another's.
func EdgeRelayReplyPrefix(machineID string) string {
	return bus.RelayReplyPrefix + machineID
}

// Edge is the grant of an edge listener's own NATS user as machine machineID, serving projects:
// the listener that serves an outside person's sessions, which no session and no other listener
// shares. It is Listener's set with these changes and no other. machineID must be one subject
// token (SessionToken), and projects a non-empty list oauthwire.ValidProjects takes, as
// ENVOY_EDGE_PROJECTS and an edge-listener entry of BROKER_NATS_SERVICES are read: project keys,
// sorted, each once. Anything else is refused naming why before any subject is built: a key or a
// machine id that is no one subject token would widen the subjects it names to other projects' or
// other machines', and an empty list would render a grant of the whole consumer and key-value
// reach serving no project.
//
// Publish, in place of every notification topic, this list and no other notification topic:
//   - the agent subjects (contracts.AgentTopicPrefix): a send;
//   - the role subjects of each project, in the form that names the project
//     (contracts.RoleTopicPrefix + project): a role message;
//   - the relay subjects (bus.DeliverSubjectPrefix): a frame to a session whose consumer it holds;
//   - every edge machine's relay receipts (bus.RelayReplyPrefix), which the listener serving a
//     session's relay socket publishes a frame's receipt on, on the family of the machine that
//     holds the session's consumer (EdgeRelayReplyPrefix): cmd/listener's relay socket
//     (relay_socket.go) publishes the receipt its client sends there;
//   - the resume lane (bus.SessionResumeSubjectPrefix): where a deleted session consumer stopped;
//   - the exception lanes (bus.ExceptionTopicPrefix) of the agent subjects and of each project's
//     role subjects: a failed delivery's report, and an unheld role's refusal.
//
// So a direct publish of the edge's reaches no Dispatch, GitHub, Slack, team or Legion event, no
// other project's role lane and no role lane in the form that names no project, nothing on the
// kept role lane (bus.KeptTopicPrefix, its copies and drain cursors, which only a listener that
// takes the role lane writes), no exception of any other topic and no reply to another client's
// request. A message on a role lane of its own project that names a role of another project is
// the shared listeners' role lane to refuse. It holds no create or update of the stream or of any
// bucket's stream, and no direct get of any bucket, so it cannot change any stream's
// configuration - its subjects, its limits, or a republish. It can, though, delete any stream of
// its account, through two answers the server sends with no body on whatever reply subject a
// client names, each needing no other client: a no_wait pull on a consumer with nothing to
// deliver is answered a "404 No Messages" status, and a synchronous ack an empty reply, so either
// aimed at $JS.API.STREAM.DELETE.<s> deletes stream <s> (the consumer calls below,
// TestAPullStatusAndAnAckAnswerOnTheAPIDeleteAStream). That reach is availability only - no
// message of any project crosses it - and is accepted for day one until the hub's nats-server is
// raised from 2.15.1 to 2.15.3, which refuses a reply into $JS.API. The two routes that would
// change a stream's configuration are both held off:
//   - A republish carries the stored value to its destination with that value as its body, and a
//     destination under $JS.API. is a request of the account's: on the hub's image an empty value
//     republished to a stream delete deletes the stream, and a non-empty one is refused as that
//     request's body (TestTheEdgeCannotSetABucketToRepublishIntoTheJetStreamAPI).
//   - The stream itself answers a direct get, through the account's own JetStream client, on
//     whatever reply subject the request names, with the stored value as the body. Aimed at
//     $JS.API., the API takes that value as a request of the account's: a value written as a
//     stream update changes that stream, and an empty one aimed at a delete deletes it
//     (TestTheEdgeHoldsNoDirectGetWhoseAnswerReachesTheJetStreamAPI). So the edge reads each
//     bucket with a stream message get (bus.WithStreamMessageReads), whose answer the JetStream API
//     publishes; that answer, a stream info answer and a stored publish's acknowledgement, aimed the
//     same way, take no action there in the same row.
//
// Its start reads the stream and refuses when it is missing, and finds each bucket it opens
// (bus.EnsureKeyValue): the interest, role, session and spent-proof buckets end the start, naming
// the create or raise the server refused, when the server lacks one or holds it at fewer copies
// than the deployment's count; the Legion agent bucket's open logs one error and is retried in the
// background, and so is the known-session bucket's, which raises no bucket it finds. Every other
// listener of this build creates the spent-proof bucket at its start (cmd/listener's
// ensureSpentProofBucket), so a full listener starts before an edge listener. The rest of
// Listener's publish list stays as it is: the stream's info and stored-message get, its durable's
// calls, JetStream's account info, the KV calls of every bucket of bus.ListenerBuckets but its
// stream's create, its update and its direct get, the interest bucket's purge, the session
// consumers' calls, and the session consumers' selection bucket's leader read (KVRecordStore of
// consumernames.SessionBucket), which the fixed naming mode's read of the cutover marker and the
// fresh mode's selection records take, and which holds no direct get. Its writes to that bucket
// are narrowed (edgeSelectionWrites): a session's record, under a key of one token, and its own
// durable's record alone, so it writes neither the sentinel (consumernames.SentinelKey) nor another
// listener's durable record. A shared listener's sweep ends the bucket's replay mode, which
// rewrites the sentinel; an edge listener's sweep does not (cmd/listener's sessionConsumerSweep).
//
// Subscribe: its own machine's inbox prefix (EdgeInboxPrefix) in place of every reply inbox, so
// the server delivers it no other client's replies; every session's relay subject
// (bus.DeliverSubject), which the listener serving a session's relay socket subscribes for that
// session; and its own machine's relay receipts (EdgeRelayReplyPrefix), which its session relay
// names its frames' receipts under (cmd/listener's startSessionRelays), so a receipt a relay socket
// publishes for a frame reaches the machine that relayed it, whichever replica serves the socket.
// Neither is a reply inbox, which no session's grant reaches at the edge: an edge session answers
// its frames over its relay socket. It subscribes no role lane, so it
// takes no share of any project's role messages: a shared listener resolves a role's holder and
// forwards the message to the holder's agent subject, which the holder's session consumer
// delivers. Its lists name no agent stream subject. nats-server (2.15.1) admits a subscription to
// notifications.envoy.deliver.> under the allow entry notifications.envoy.deliver.*, and delivers
// it a subject of two tokens past the prefix: no Envoy program publishes one, since
// bus.DeliverSubject names a session by one token.
//
// What the lists do not hold back. TestTheEdgeGrantsConsumerCallsReachPastItsPublishList,
// TestTheEdgeGrantsPushConsumerReachesItsAccountsJetStreamAPI,
// TestAPushConsumersHeartbeatOnTheAPIDeletesAStreamWhileAClientSubscribesIt and
// TestAPullStatusAndAnAckAnswerOnTheAPIDeleteAStream pin these on the hub's image; the
// bucket-stream consumer is read from the server's rule, not run:
//   - The session consumers' calls name the consumer by *, since each session's consumer is named
//     for its session (bus.SessionConsumerName). A NATS wildcard matches a whole token and a
//     consumer name is one token, so no permission can hold these calls to the edge's own
//     consumers: the edge can create, update (a create with the update action), delete, read and
//     pull any consumer of the stream, every other listener's durable, Dispatch's and every
//     session's consumer among them, and so take another listener's push deliveries.
//   - nats-server checks a push consumer's deliver subject against no permission, only that the
//     stream does not carry it, and delivers only where a client subscribes. A delivery is sent
//     under the message's own stream subject, not the deliver subject: each subscription that
//     matches the deliver subject receives it, and it reads as a message of the stream's subject.
//     So through a consumer it creates, the edge can hand any message it stored, or any message of
//     the stream, to any subscriber of any subject the stream does not carry: every project's role
//     lanes and their exception lanes, any reply inbox, and the agent stream subjects. A deliver
//     subject the stream carries is refused as a cycle. The JetStream API's import sees the stream
//     subject, not $JS.API., so a delivery to a stream delete, purge or update, or to a bucket's
//     stream delete, takes no action. A stream whose subjects take the deliver subject - another
//     stream of the account, a key-value bucket's stream among them - stores the delivery under
//     its stream subject, as a message of that stream and never as a key, and counts it toward
//     that stream's limits. A consumer created with an idle heartbeat also sends its heartbeats,
//     empty status messages with no stored subject, to the deliver subject: a heartbeat aimed at a
//     stream delete deletes that stream. Each of these push routes needs some other client to
//     subscribe the deliver subject, since the edge subscribes none a stream takes and no $JS.API.
//     subject, and no Envoy client subscribes one.
//   - The consumer calls the edge keeps also answer two requests directly, needing no subscriber:
//     a no_wait pull on a consumer with nothing to deliver
//     (CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*) is answered a "404 No Messages" status, and a
//     synchronous ack ($JS.ACK.ENVOY_NOTIFICATIONS.*.>) an empty reply. The server sends each with
//     no body on whatever reply subject the requester names, so one aimed at
//     $JS.API.STREAM.DELETE.<s> deletes stream <s> on the hub's nats-server (2.15.1), with no
//     other client (TestAPullStatusAndAnAckAnswerOnTheAPIDeleteAStream). nats-server 2.15.3, which
//     the hub is to run, refuses a reply into $JS.API.; this is the availability reach accepted for
//     day one.
//   - Its KV calls include a consumer on each bucket's stream (CONSUMER.CREATE.KV_<bucket>.>),
//     and that stream does not carry the notification subjects, so such a consumer can deliver a
//     bucket's message onto the Dispatch, GitHub, Slack, Legion, team, kept, resume and takeover
//     subjects wherever a client subscribes them: the cycle refusal holds only for the
//     notification stream's own consumers.
//   - Today's agent, relay and resume subjects name no project, so it can publish on any
//     session's, and a consumer on any filter reads any stored message.
//   - Its KV calls write every record of the seven buckets of bus.ListenerBuckets: interests,
//     roles, sessions, known sessions, Legion agents, CI state and DPoP proofs. Its selection
//     bucket writes (edgeSelectionWrites) write every session's selection record, which names the
//     consumer a session's messages come from in the fresh naming mode: no reach past the consumer
//     calls above, which already create, update and delete any session's consumer.
func Edge(machineID string, projects []string) (Permissions, error) {
	if !SessionToken(machineID) {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's machine id %q is not one subject token", machineID)
	}
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: the edge serves no project")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's projects %q are no list of project keys: %w", projects, err)
	}
	removed := []string{
		bus.NotificationTopicPrefix + ">",
		jsAPI + "STREAM.CREATE." + bus.Stream,
		jsAPI + "STREAM.UPDATE." + bus.Stream,
	}
	for _, bucket := range bus.ListenerBuckets() {
		removed = append(removed, jsAPI+"STREAM.CREATE."+kvStream+bucket, jsAPI+"STREAM.UPDATE."+kvStream+bucket, jsAPI+"DIRECT.GET."+kvStream+bucket+".>")
	}
	publish := []string{contracts.AgentTopicPrefix + ">"}
	for _, project := range projects {
		publish = append(publish, contracts.RoleTopicPrefix+project+".>")
	}
	publish = append(publish,
		bus.DeliverSubjectPrefix+"*",
		bus.RelayReplyPrefix+">",
		bus.SessionResumeSubjectPrefix+">",
		bus.ExceptionTopicPrefix+contracts.AgentTopicPrefix+">",
	)
	for _, project := range projects {
		publish = append(publish, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+project+".>")
	}
	for _, entry := range Listener(machineID).Publish {
		switch {
		case slices.Contains(removed, entry):
		case entry == kvSubjects+consumernames.SessionBucket+".>":
			publish = append(publish, edgeSelectionWrites(machineID)...)
		default:
			publish = append(publish, entry)
		}
	}
	return Permissions{
		Publish:   publish,
		Subscribe: []string{EdgeInboxPrefix(machineID) + ".>", bus.DeliverSubjectPrefix + "*", EdgeRelayReplyPrefix(machineID) + ".>"},
	}, nil
}

// edgeSelectionWrites are the edge listener's writes to the session consumers' selection bucket,
// in place of Listener's write of every key (KVRecordStore): a session's record, whose key is one
// token (a session id, consumernames.CheckKey), and the record of its own durable
// (consumernames.DurableKey of bus.ListenerDurable). The sentinel's key (consumernames.SentinelKey)
// and another listener's durable key are each two tokens, so neither is among them: a holder of an
// edge credential cannot mark the bucket converted, which stops every fixed-mode listener at its
// next connect until an operator rewrites the sentinel, nor rewrite another listener's durable
// record.
func edgeSelectionWrites(machineID string) []string {
	return []string{
		kvSubjects + consumernames.SessionBucket + ".*",
		kvSubjects + consumernames.SessionBucket + "." + consumernames.DurableKey(bus.ListenerDurable(machineID)),
	}
}

// KVWrite are the calls nats.go's KV makes on one bucket, in the order the grants list them:
// listenerGrant lists them for each of bus.ListenerBuckets, Dispatch for the redelivery bucket.
// Beside them is the update of the bucket's stream: a start, and the program's keeper every 30
// seconds after it, raises a bucket found with fewer copies than the deployment's replica count
// (bus.ReplicasEnvVar) with a stream update (bus.EnsureKeyValue, bus.WithKeptBuckets). Without
// that grant the server refuses the raise and the start stops naming the bucket, the setting and
// the refusal.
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

// KVRecordStore is the two calls consumernames.KVStore makes on bucket, and nothing else: the
// leader read of a key's last message (STREAM.MSG.GET) and the writes to its keys. It holds no
// create or update of the bucket's stream, so its holder never makes a bucket another made, nor
// makes it again empty after a loss, and none of nats.go's KV calls (the stream's info, a direct
// get, a watcher's consumer and its flow control) that the store does not make. The listener holds
// it for the session consumers' selection bucket (Listener), which the operator's create-bucket
// alone creates: every session-consumer call refuses until the operator's recovery.
func KVRecordStore(bucket string) []string {
	return []string{
		jsAPI + "STREAM.MSG.GET." + kvStream + bucket,
		kvSubjects + bucket + ".>",
	}
}

// KVRead are the calls a reader of one bucket makes and nothing that writes it: the bucket's
// stream info, direct and stream message gets, its watchers' consumer create and delete, and their
// flow-control replies. It holds no write to a key ($KV.<bucket>.>) and no create or update of
// the bucket's stream, so a holder can neither change an entry nor make the bucket.
func KVRead(bucket string) []string {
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

// DispatchDurables are the fixed durable consumers of the stream that Dispatch's grant lets it
// bind, beside the listener durable of its machine id. Two users holding Dispatch would bind the
// same ones.
func DispatchDurables() []string {
	return []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable}
}

// The first segment of the names Dispatch gives the connections a take-over and a cleanup of its
// durables' fresh generations open (DispatchIntakeConnection, DispatchCleanupConnection), and the
// listener beside it those of its own durable's (ListenerIntakeConnection,
// ListenerCleanupConnection).
const (
	dispatchIntakeConnection  = "dispatch-intake"
	dispatchCleanupConnection = "dispatch-cleanup"
	listenerIntakeConnection  = "listener-intake"
	listenerCleanupConnection = "listener-cleanup"
)

// maxGenerationLen bounds a generation token's length. A fresh name's generation is 22 characters
// (consumernames.FreshName).
const maxGenerationLen = 64

// DispatchIntake is what a Dispatch connection asks of its grant by its own name, beside the fixed
// grant every Dispatch connection holds: the fresh generations of one of Dispatch's durables
// (DispatchDurables), or of the listener beside it, that one take-over or one cleanup acts on.
// Each generation's consumer is named <durable>~<generation>. The zero value asks for nothing.
type DispatchIntake struct {
	// Logical is the durable's logical name, one of DispatchDurables, or "" for a listener intake.
	Logical string
	// ListenerMachine is the machine id a listener intake connection names, whose listener
	// durable's (bus.ListenerDurable) generations it asks for; "" for Dispatch's own durables. Only
	// the grant's own machine id is granted any (Dispatch): the name never chooses the machine.
	ListenerMachine string
	// Generation is the generation an intake connection creates, reads and acknowledges, or the one
	// a cleanup connection reads and deletes.
	Generation string
	// Old is the generation an intake connection's take-over reads and deletes, or "".
	Old string
	// Cleanup is set for a cleanup connection.
	Cleanup bool
}

// DispatchIntakeConnection is the name of the connection a take-over of logical's durable opens to
// create generation and deliver from it, after it reads and deletes old ("" when it replaces
// none): dispatch-intake/<logical>/<generation>[/<old>].
func DispatchIntakeConnection(logical, generation, old string) string {
	name := dispatchIntakeConnection + "/" + logical + "/" + generation
	if old != "" {
		name += "/" + old
	}
	return name
}

// DispatchCleanupConnection is the name of the connection that reads and deletes one retired
// generation of logical's durable: dispatch-cleanup/<logical>/<generation>.
func DispatchCleanupConnection(logical, generation string) string {
	return dispatchCleanupConnection + "/" + logical + "/" + generation
}

// ListenerIntakeConnection is the name of the connection the listener beside Dispatch, as machine
// machineID, opens to create generation of its own durable and deliver from it, after it reads and
// deletes old ("" when it replaces none): listener-intake/<machine id>/<generation>[/<old>].
func ListenerIntakeConnection(machineID, generation, old string) string {
	name := listenerIntakeConnection + "/" + machineID + "/" + generation
	if old != "" {
		name += "/" + old
	}
	return name
}

// ListenerCleanupConnection is the name of the connection that reads and deletes one retired
// generation of the durable of the listener beside Dispatch, as machine machineID:
// listener-cleanup/<machine id>/<generation>.
func ListenerCleanupConnection(machineID, generation string) string {
	return listenerCleanupConnection + "/" + machineID + "/" + generation
}

// ParseDispatchConnection is the intake a connection's name asks for: DispatchIntakeConnection's
// and DispatchCleanupConnection's shapes, for a logical name of DispatchDurables, and
// ListenerIntakeConnection's and ListenerCleanupConnection's, with each generation one to
// maxGenerationLen letters and digits and
// an old generation other than the new one. Any other name, Dispatch's publisher's and the fixed
// mode's intakes' included, asks for nothing (the zero DispatchIntake), so no name reaches past
// Dispatch's own two durables and its own listener's or holds a wildcard, a dot or a space.
func ParseDispatchConnection(name string) DispatchIntake {
	parts := strings.Split(name, "/")
	if len(parts) < 3 || len(parts) > 4 || !generationToken(parts[2]) {
		return DispatchIntake{}
	}
	old := ""
	if len(parts) == 4 {
		old = parts[3]
		if !generationToken(old) || old == parts[2] {
			return DispatchIntake{}
		}
	}
	switch {
	case parts[0] == listenerIntakeConnection && parts[1] != "":
		return DispatchIntake{ListenerMachine: parts[1], Generation: parts[2], Old: old}
	case parts[0] == listenerCleanupConnection && parts[1] != "" && old == "":
		return DispatchIntake{ListenerMachine: parts[1], Generation: parts[2], Cleanup: true}
	case !slices.Contains(DispatchDurables(), parts[1]):
		return DispatchIntake{}
	case parts[0] == dispatchCleanupConnection && old == "":
		return DispatchIntake{Logical: parts[1], Generation: parts[2], Cleanup: true}
	case parts[0] == dispatchIntakeConnection:
		return DispatchIntake{Logical: parts[1], Generation: parts[2], Old: old}
	}
	return DispatchIntake{}
}

// generationToken reports whether token can be a generation: one to maxGenerationLen ASCII letters
// and digits.
func generationToken(token string) bool {
	if token == "" || len(token) > maxGenerationLen {
		return false
	}
	return !strings.ContainsFunc(token, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

// entries are the literal-named consumer calls intake asks for of machineID's grant, each naming
// one generation's consumer, <durable>~<generation>, as a whole subject token: an intake
// connection's create, info and acknowledgements of its own generation, then the info and delete
// of the old one; a cleanup connection's info and delete of its one generation. A Dispatch durable's
// create is nats.go's form with the filter subject after the name; a listener generation's is the
// one form the listener's fixed durable is granted (listenerGrant), without it. None for the zero
// DispatchIntake, nor for a listener intake naming another machine than machineID.
func (intake DispatchIntake) entries(machineID string) []string {
	durable, create := intake.Logical, ".>"
	switch {
	case intake.ListenerMachine != "" && intake.ListenerMachine == machineID:
		durable, create = bus.ListenerDurable(machineID), ""
	case intake.ListenerMachine != "", intake.Logical == "":
		return nil
	}
	consumer := func(generation string) string { return bus.Stream + "." + durable + "~" + generation }
	own := consumer(intake.Generation)
	if intake.Cleanup {
		return []string{jsAPI + "CONSUMER.INFO." + own, jsAPI + "CONSUMER.DELETE." + own}
	}
	entries := []string{
		jsAPI + "CONSUMER.INFO." + own,
		jsAPI + "CONSUMER.CREATE." + own + create,
		jsAck + own + ".>",
	}
	if intake.Old != "" {
		old := consumer(intake.Old)
		entries = append(entries, jsAPI+"CONSUMER.INFO."+old, jsAPI+"CONSUMER.DELETE."+old)
	}
	return entries
}

// listenerSelection is what the listener beside Dispatch, as machine machineID, needs of the
// session consumers' selection bucket (consumernames.SessionBucket): the two calls its store
// makes (consumernames.KVStore, as KVRecordStore grants them to the listener), the stream's
// leader-answered message get, which reads the bucket's sentinel and the listener's own record,
// and the write of that one record's key alone (consumernames.DurableKey of its durable), never
// the bucket's wildcard. No other call of the bucket's stream is granted, its info included, so
// it changes no record but its own, creates no bucket, and binds no nats.go KV handle.
//
// The get takes the key in its body, so it reads any key of the bucket, and that is kept on
// purpose: the listener runs with Dispatch's credential, which already reaches every delivery
// (Dispatch), so reading other sessions' records, which hold session ids and physical consumer
// names, gives it nothing it does not hold. A per-key direct get could be scoped by subject, but
// a follower may answer it, and a stale selection record could name a retired generation.
func listenerSelection(machineID string) []string {
	stream := kvStream + consumernames.SessionBucket
	return []string{
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + consumernames.SessionBucket + "." + consumernames.DurableKey(bus.ListenerDurable(machineID)),
	}
}

// Dispatch is the grant of Dispatch's one NATS user, which envoy-dispatch and the envoy-listener
// beside it share: the listener grant (listenerGrant) of the listener's machine id, then what
// Dispatch itself needs. It holds no session-consumer call (sessionConsumerCalls), so the listener
// beside envoy-dispatch keeps its own durable alone and refuses every registration that asks for
// consumer delivery 503 no_grant (bus.ErrConsumerNotGranted), writing nothing of the session it
// names. No session connects as this user either, so it holds none of the session's grant: it is
// a direct publish to a session's frames, or a subscription to its control subject, that is
// refused. The user's reach is the whole server even so: its _INBOX.> subscription receives every
// reply any client gets, other listeners' durable push deliveries included; the filtered create on
// delivery-events lets it create that durable on any filter, so it can read any retained
// notification; and a consumer it creates can deliver any payload onto a session's frames, since
// NATS checks no push consumer's deliver subject. Publish, in this order: the stream calls and
// acknowledgements of each fixed durable Dispatch binds, the KV calls for its webhook-redelivery
// bucket, every session's agent stream control subject, the listener's own selection record
// (listenerSelection), and then the literal-named calls of the fresh generations intake names
// (DispatchIntake): the auth service reads intake from the connection's own name
// (ParseDispatchConnection) and answers again at each reconnect, and a hub's static user, which no
// name changes, passes the zero DispatchIntake. The fixed durables' entries stay beside them.
// Subscribe: every session's agent stream frames.
func Dispatch(machineID string, intake DispatchIntake) Permissions {
	listener := listenerGrant(machineID)
	publish := listener.Publish
	for _, durable := range DispatchDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
			jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
			jsAPI+"CONSUMER.DELETE."+bus.Stream+"."+durable,
			jsAck+bus.Stream+"."+durable+".>",
		)
	}
	publish = append(publish, KVWrite(bus.WebhookRedeliveryBucket)...)
	publish = append(publish, contracts.AgentStreamControlSubject("*"))
	publish = append(publish, listenerSelection(machineID)...)
	publish = append(publish, intake.entries(machineID)...)
	return Permissions{
		Publish:   publish,
		Subscribe: append(listener.Subscribe, contracts.AgentStreamFramesSubject("*")),
	}
}

// session is the grant of the session sessionID names, which SessionPattern fills with * and
// Session with one session's id. Publish: replies (the receipt of each relay frame, the answer to
// the listener's connection probe and to Dispatch's agent stream replay), on the subjects replies
// names, then the session's agent stream frames (contracts.AgentStreamFramesSubject). Subscribe:
// its relay subject (bus.DeliverSubject), the subject the listener that owns the session publishes
// every message of the session's consumer (bus.SessionConsumerName) on, then its agent stream's
// control subject (contracts.AgentStreamControlSubject), and no other subject.
func session(sessionID, replies string) Permissions {
	return Permissions{
		Publish: []string{replies, contracts.AgentStreamFramesSubject(sessionID)},
		Subscribe: []string{
			bus.DeliverSubject(sessionID),
			contracts.AgentStreamControlSubject(sessionID),
		},
	}
}

// SessionPattern is the grant any agent session needs, with * for the session id: the user a hub
// renders for the sessions that share it. A session subscribes to no notification topic that
// carries a message: it receives what its consumer delivers, on the relay subject, and nothing
// else. The listener's connection probe (cmd/listener) asks on that same relay subject and is
// answered on a reply subject under _INBOX. that names the session (bus.SessionReplySubject),
// which this set's _INBOX.> publish admits, so it needs no rule of its own; the README names the
// entries that carry it (packages/envoy/infra/README.md, "Permission sets").
//
// A Legion controller session needs nothing added for its project's notice lane
// (notifications.legion.<project>.controller, the daemon's notify.ControllerTopic): it registers
// that lane as an interest while it holds the project's controller role
// (bus.ReachesPrivateStreamSubject), and the listener's relay hands it the notices on the relay
// subject, as it hands it every other message. No session subscribes to the lane itself, which
// this set rightly refuses.
//
// What this set does not solve: every session on a shared user holds the same set, so the relay
// subject carries * and one session can read another's relay frames and answer them. A session the
// auth service admits holds Session instead, which names its own id alone.
func SessionPattern() Permissions {
	return session("*", inboxes)
}

// Session is the grant of one session, sessionID: SessionPattern's entries with that id in place
// of *, so the session subscribes its own relay subject and control subject and publishes its own
// frames, and no other session's. It publishes replies under its own id alone
// (bus.SessionReplies, _INBOX.*.<session id>.>), where SessionPattern publishes to every _INBOX.
// subject: every request a session answers - each relay frame, the listener's connection probe,
// Dispatch's agent stream replay - asks on a reply subject naming the session it asks
// (bus.SessionReplySubject), so the session answers all of them and can answer no other session's
// request, nor publish into a requester's own inbox. An id that is not one
// subject token (SessionToken) is refused naming it, because a dot, a wildcard or a space in it
// would reach other sessions' subjects.
func Session(sessionID string) (Permissions, error) {
	if !SessionToken(sessionID) {
		return Permissions{}, fmt.Errorf("session id %q is not one subject token", sessionID)
	}
	return session(sessionID, bus.SessionReplies(sessionID)), nil
}

// SessionToken reports whether id is one NATS subject token that names nothing but itself:
// non-empty, and holding no '.', '*', '>', whitespace or control character.
func SessionToken(id string) bool {
	if id == "" {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return r == '.' || r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// Daemon is the NATS grant of one Legion daemon. Its three durable consumers inspect and create
// consumers in Envoy's notification stream, fetch their messages, and acknowledge them; the
// consumer subjects end in `>`, so the grant reaches every consumer of the stream, not only those
// three. Its state read gets stored messages of the stream one at a time (`STREAM.MSG.GET`): the
// oldest message each consumer has not acknowledged, whose time is the consumer's lag. The get
// only reads: it can create, change or delete nothing. It also receives role-lane delivery
// exceptions and JetStream API replies. Those replies arrive on `_INBOX.>`, so the daemon's user
// receives every reply any client on the server gets, key-value reads and watch updates included,
// such as the listener's envoy_roles and envoy_sessions watchers.
func Daemon() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + ".>",
			jsAPI + "CONSUMER.CREATE." + bus.Stream + ".>",
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".>",
			jsAck + bus.Stream + ".>",
		},
		Subscribe: []string{
			bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">",
			inboxes,
		},
	}
}

// Host is the grant of a host's one NATS user, which its listener and every session on the host
// share: in each direction the listener grant (listenerGrant), then each entry of the session's it
// lacks, and in the subscribe direction the plain notifications.> entry this set names itself. It
// holds no session-consumer call (sessionConsumerCalls), so a listener connecting as a host user
// keeps its own durable alone and can give no session a consumer. A listener whose user no session
// shares takes ListenerHost instead, which holds those calls beside the same notifications.>
// subscribe.
//
// That subscribe is this set's own, not one it takes from the session's: SessionPattern holds it
// no longer. It is the reach the sessions sharing a host user already have - one user is one
// grant, so each of them may subscribe to every notification topic. No Envoy program reads it: the
// listener holds no core subscription on notifications.> any more, and a start that still sets
// ENVOY_SUBSCRIBE_ALL_TOPICS is warned about by name and otherwise ignored (cmd/listener/main.go's
// warnIgnoredEnv). Dropping it would rewrite every deployed host user, and a hub's users are
// rendered into the VM's cloud-config, which changes only by replacing the VM, so it stays until
// sessions connect through the auth service and take Session instead.
func Host(machineID string) Permissions {
	listener, agent := listenerGrant(machineID), SessionPattern()
	// notifications.> admits every notification subject the session's set names, its relay subject
	// among them, so only the session entries outside that family are added: a second entry for
	// subjects already allowed would re-render every deployed host user, and a hub's users are
	// rendered into the VM's cloud-config, which changes only by replacing the VM.
	subscribe := union(listener.Subscribe, []string{bus.NotificationTopicPrefix + ">"})
	outside := slices.DeleteFunc(agent.Subscribe, func(entry string) bool {
		return strings.HasPrefix(entry, bus.NotificationTopicPrefix)
	})
	return Permissions{
		Publish:   union(listener.Publish, agent.Publish),
		Subscribe: union(subscribe, outside),
	}
}

// Measure is the grant of Envoy's measurement job, which the deployment repository deploys as a
// static user of both hubs (envoy-cluster/hub.go, hubMeasurePublish and hubMeasureSubscribe). It
// reads the account's JetStream state, the listener's lease keys in KV_envoy_listener, and a
// session's selection record in KV_envoy_session_consumers, from the stream's leader only, as
// consumernames.KVStore reads it (no direct get, no write); and owns one test stream,
// ENVOY_MEASURE, on subjects of its own. It subscribes only its own inbox prefixes, never
// _INBOX.>, where the listener's and Dispatch's push consumer deliveries and request replies
// arrive, so no subscription of its own receives another client's replies or deliveries. That alone
// does not keep every other client's message from it: it still holds ENVOY_MEASURE's stream create
// and update, whose configuration can source another stream and republish what it holds onto the
// job's own inbox, until #4679 removes those calls. Its inbox prefixes are two while the job moves
// under ReplyRoot: legacyMeasureInbox, which the deployed job sets today, and MeasureInbox, which
// it sets once it moves. The legacy one goes when no measurement job sets it.
func Measure() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
			jsAPI + "DIRECT.GET." + kvStream + "envoy_listener." + kvSubjects + "envoy_listener.lease.>",
			jsAPI + "STREAM.MSG.GET." + kvStream + consumernames.SessionBucket,
			jsAPI + "STREAM.CREATE.ENVOY_MEASURE",
			jsAPI + "STREAM.UPDATE.ENVOY_MEASURE",
			jsAPI + "STREAM.DELETE.ENVOY_MEASURE",
			"envoy-measure.>",
		},
		Subscribe: []string{legacyMeasureInbox + ".>", MeasureInbox + ".>"},
	}
}

// ReplyRoot is the subject token Envoy's reply prefixes move under, so that a render that moves
// JetStream into an account of its own exports one reply root to the clients' account rather than
// a prefix for each client: a push or ordered consumer's deliveries and a stream's republish are
// published inside JetStream's account and reach a client only through a subject that account
// exports. A request's reply needs no export, since it comes back through the service import's
// response mapping. The listener, Dispatch and the Legion daemon still use nats.go's _INBOX.
// (Listener, ListenerHost, Host, Dispatch and Daemon subscribe _INBOX.>), and the edge listener its
// own machine's prefix, _INBOX_envoy_edge_<machine id> (EdgeInboxPrefix, #4807); until each moves
// under the root, such a render exports those prefixes as well: _INBOX.> once, and
// _INBOX_envoy_edge_<machine id>.> once per edge machine, since that prefix shares the root's
// characters but not its token, so the root's export does not reach it, and a wildcard matches
// whole tokens, so no one export reaches every edge machine's prefix. The measurement job's prefix
// before its move (legacyMeasureInbox) is outside the root too, and goes once no job sets it.
const ReplyRoot = "_INBOX_envoy"

// MeasureInbox is the measurement job's inbox prefix (nats.js's inboxPrefix) under ReplyRoot.
const MeasureInbox = ReplyRoot + "._measure"

// legacyMeasureInbox is the measurement job's inbox prefix before it moved under ReplyRoot, which
// the deployed job still sets. It shares the root's characters but not its token, so ReplyRoot's
// export does not reach it.
const legacyMeasureInbox = "_INBOX_envoy_measure"

// systemAccountPrefix is the first token of every subject of nats-server's own, the auth
// service's authorization requests ($SYS.REQ.USER.AUTH) among them.
const systemAccountPrefix = "$SYS"

// NamesSystemSubject returns the first entry of p, publish then subscribe, that can match a
// system subject: one whose first token is $SYS, or a wildcard that a $SYS subject's first token
// matches (* or >). A subscribe entry's queue group is not part of its subject, and the entry is
// split as nats-server splits it (server/client.go, splitSubjectQueue: strings.Fields), at any
// whitespace, so a tab or a no-break space before a queue group hides no subject from this.
// The auth service refuses any answer whose grant names one: the server takes from a callout
// client only the publish of $SYS.REQ.USER.AUTH, so a grant naming a system subject would hand a
// connection a subscribe the server does not take away.
func NamesSystemSubject(p Permissions) (string, bool) {
	for _, entries := range [...][]string{p.Publish, p.Subscribe} {
		for _, entry := range entries {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				continue
			}
			first, _, _ := strings.Cut(fields[0], ".")
			if first == systemAccountPrefix || first == "*" || first == ">" {
				return entry, true
			}
		}
	}
	return "", false
}

// OpenDirection returns the first direction of p, "publish" then "subscribe", whose allow list is
// empty or holds a blank entry, and true. An empty allow list is not "nothing": nats-io/jwt/v2
// drops it when it encodes a user (types.go, omitempty), and nats-server then applies no allow
// list to that direction (server/accounts.go, client.go), so a user answered with one may publish,
// or subscribe, to every subject but the ones a deny list names. A deny list beside it narrows
// that and closes nothing, so an empty allow list is open whatever PublishDeny or SubscribeDeny
// hold, and the auth service refuses every grant this names (internal/cipher/natscallout).
// A blank entry is the same fault: jwt skips an empty entry when it adds it to a user
// (StringList.Add skips ""), so a list of "" encodes as an empty one, and a whitespace entry names
// no subject any grant of this package means.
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

// union is a followed by each entry of b it does not hold yet.
func union(a, b []string) []string {
	for _, entry := range b {
		if !slices.Contains(a, entry) {
			a = append(a, entry)
		}
	}
	return a
}
