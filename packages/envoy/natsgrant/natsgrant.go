// Package natsgrant is the one table of NATS grants Envoy's clients hold: the sets a hub renders
// into its static authorization (packages/envoy/infra/core wraps each as the rules a User takes) and
// the grants the auth service answers a connection with (internal/cipher/natscallout). Both read
// the same functions, so a hub's static user and a connection the auth service admits for the same
// kind hold the same lists, built from the names internal/bus, internal/contracts and topology
// export.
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
	"github.com/sjawhar/envoy/topology"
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

// resumeLane is the listener's resume lane (bus.SessionResumeSubjectPrefix): each session's resume
// record, the floor its consumer starts again at. Only bus.SessionConsumers writes one, when it
// deletes a session consumer or drops a restart's pending start, so only a listener that holds the
// session consumers' calls writes it. Dispatch holds none of them, so no Dispatch path publishes
// the lane, and that set denies it. A user that could publish there could write a whole record, a
// floor and the stream's id, which STREAM.INFO reads. A session that comes back would then start
// past the messages stored while it was away. The listener sets keep the lane, since their
// listener writes the record itself, and so does Host.
const resumeLane = bus.SessionResumeSubjectPrefix + ">"

// ciEventsLane is the CI events subject family, which no current grant publishes directly.
const ciEventsLane = topology.CIEventsSubjectPrefix + ">"

// catchupDurableDelete is the delete of the catch-up service's durable on the notification
// stream (topology.CatchupRetirementsDurable), by its exact name. The topology's provisioning makes
// that durable from its row and no serving process makes one, so a delete would leave the
// retirement requests unread until the next apply. The consumer deletes grants hold name the
// consumer by a wildcard token (sessionConsumerCalls, the held operator's census removals), which
// no allow entry can narrow to every consumer but one, so a deny entry, which nats-server applies
// after the allow list, refuses this one.
const catchupDurableDelete = jsAPI + "CONSUMER.DELETE." + bus.Stream + "." + topology.CatchupRetirementsDurable

// everyGrantDeny is the publish deny every grant of this package starts from,
// catchupDurableDelete, then own, the grant's own deny entries. Every grant takes it, the
// operator's in each phase included, so a hub's static user (packages/envoy/infra/core renders it)
// and a connection the auth service admits (internal/cipher/natscallout encodes it) both carry
// it. Each call builds the list afresh, so a caller that edits one grant's deny changes no other's.
func everyGrantDeny(own ...string) []string {
	deny := make([]string, 0, 1+len(own))
	deny = append(deny, catchupDurableDelete)
	return append(deny, own...)
}

// listenerGrant is the grant every user that runs envoy-listener holds as machine machineID, built
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// from Envoy's own names: Listener adds the session consumers', selection bucket's and repair
// claims' calls, ListenerHost those and the subscribe to every notification topic, Dispatch what
// Dispatch itself needs, and Host the session's entries. Publish, in this order:
//   - every notification topic (bus.NotificationTopicPrefix) but the three lanes the deny below
//     names: the stream's subjects, the role lanes, every exception lane, the session relay
//     subjects (bus.DeliverSubjectPrefix), and any other topic the listener publishes over core
//     NATS, a role lane's forward among them (/v1/messages/publish refuses by name a
//     notifications. topic no stream subject captures);
//   - the stream's info, create and update, its stored-message get, its durable's
//     (bus.ListenerDurable) info and create, the durable's acknowledgements, JetStream's account
//     info, and JetStream's stream names ($JS.API.STREAM.NAMES). The stored-message get reads one
//     stored message at a time and can create, change or delete nothing; SessionPattern does not
//     hold it, so no session reads the stream's stored messages itself and each takes its own from
//     the consumer its listener relays. $JS.API.STREAM.NAMES is answered by the meta leader alone
//     from its applied assignments: a bucket write (bus.KeyValue, writtenOn and writtenWithin) and
//     a stored publish (bus.Client.sendStored) read it after a stream-not-found answer to
//     STREAM.INFO so a lagging assigned member is distinguished from a deleted stream. Every set
//     built on listenerGrant holds it — Listener, ListenerHost, WebhookListener,
//     WebhookListenerHost, Edge, Dispatch, and Host (the host user its listener shares with
//     sessions) — and no session-only or daemon set does;
//   - for each bucket of bus.ListenerBuckets in turn (the buckets the listener's keeper raises),
//     the calls nats.go's KV makes and the raise a start sends (KVWrite): the bucket's stream
//     info, create and update, direct and stream message gets, writes to its keys, its watchers'
//     consumer create and delete, and their flow-control replies;
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// from Envoy's own names: Listener adds the session consumers' calls (sessionConsumerCalls) and
// the selection bucket's calls to it, ListenerHost those and the subscribe to every notification topic,
// Dispatch what Dispatch itself needs, and Host the session's entries. Publish, in this order:
//   - every notification topic (bus.NotificationTopicPrefix) but the two lanes the deny below
//     names: the stream's subjects, the role lanes, every exception lane, the session relay
//     subjects (bus.DeliverSubjectPrefix), and any other topic the listener publishes over core
//     NATS, a role lane's forward among them (/v1/messages/publish refuses by name a
//     notifications. topic no stream subject captures);
//   - the stream's info, create and update, its stored-message get, its durable's
//     (bus.ListenerDurable) info and create, the durable's acknowledgements, JetStream's account
//     info, and JetStream's stream names ($JS.API.STREAM.NAMES). The stored-message get reads one
//     stored message at a time and can create, change or delete nothing; SessionPattern does not
//     hold it, so no session reads the stream's stored messages itself and each takes its own from
//     the consumer its listener relays. $JS.API.STREAM.NAMES is answered by the meta leader alone
//     from its applied assignments: a bucket write (bus.KeyValue, writtenOn and writtenWithin) and
//     a stored publish (bus.Client.sendStored) read it after a stream-not-found answer to
//     STREAM.INFO so a lagging assigned member is distinguished from a deleted stream. Every set
//     built on listenerGrant holds it — Listener, ListenerHost, WebhookListener,
//     WebhookListenerHost, Edge, Dispatch, and Host (the host user its listener shares with
//     sessions) — and no session-only or daemon set does;
//   - for each bucket of bus.ListenerBuckets in turn (the buckets the listener's keeper raises),
//     the calls nats.go's KV makes and the raise a start sends (KVWrite): the bucket's stream
//     info, create and update, direct and stream message gets, writes to its keys, its watchers'
//     consumer create and delete, and their flow-control replies;
=======
// from Envoy's own names: Listener adds the session consumers' calls (sessionConsumerCalls) and
// the selection bucket's calls to it, ListenerHost those and the subscribe to every notification topic,
// Dispatch what Dispatch itself needs, and Host the session's entries. Publish, in this order:
//   - every notification topic (bus.NotificationTopicPrefix) except the publisher lanes,
//     store-service lanes and CI events subjects the deny below names: the stream's subjects,
//     the role lanes, every exception lane, the session relay subjects (bus.DeliverSubjectPrefix), and every other
//     notification topic the listener publishes over core NATS, a role lane's forward among them
//     (/v1/messages/publish refuses by name a notifications. topic no stream subject captures);
//   - the stream's info and stored-message get, its durable's (bus.ListenerDurable) info and
//     create, the durable's acknowledgements, JetStream's account info, and JetStream's stream
//     names ($JS.API.STREAM.NAMES). The stored-message get reads one stored message at a time and
//     can create, change or delete nothing; SessionPattern does not hold it, so no session reads
//     the stream's stored messages itself and each takes its own from the consumer its listener
//     relays. $JS.API.STREAM.NAMES is answered by the meta leader alone from its applied
//     assignments, and lists streams without creating or changing one: a bucket write
//     (bus.KeyValue, writtenOn and writtenWithin) and a stored publish (bus.Client.sendStored)
//     read it after a stream-not-found answer to STREAM.INFO so a lagging assigned member is
//     distinguished from a deleted stream. Every set built on listenerGrant holds it — Listener,
//     ListenerHost, WebhookListener, WebhookListenerHost, Edge, Dispatch, and Host (the host user
//     its listener shares with sessions) — and no session-only or daemon set does;
//   - for each bucket of bus.ListenerBuckets in turn (the buckets the listener opens), the calls
//     nats.go's KV makes on a bucket it finds (KVWrite): the bucket's stream info, direct and
//     stream message gets, writes to its keys, its watchers' consumer create and delete, and their
//     flow-control replies;
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//   - for the listener state bucket (bus.ListenerStateBucket), the calls a listener that opens it
//     makes and no wider one (ListenerState): the bucket's stream info, and a direct get and a
//     write of each of its key families, which are the machine's own keys alone - its delivery
//     lease (bus.ListenerLeaseKey), the clean-hand-back marks of its stopping pods
//     (bus.ListenerHandBackPrefix) and its delivery ledger (bus.ListenerLedgerPrefix), so one
//     machine's user cannot write another machine's lease, marks or ledger by a key write,
//     nor request a read of one by a direct get. What every listener user of the fleet can
//     still do to the whole bucket is ListenerState's to say;
//   - for the last-seen bucket (bus.LastSeenBucket), the calls a listener that opens it makes and
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
//     no wider one (LastSeen): the bucket's stream info, create and update, and a direct get and a
//     write of every session's last-seen record (bus.LastSeenPrefix), fleet-wide because a record
//     will be read across machines. No listener of this build opens either bucket yet; these are
//     the calls the listener that opens both will make;
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
//     no wider one (LastSeen): the bucket's stream info, create and update, and a direct get and a
//     write of every session's last-seen record (bus.LastSeenPrefix), fleet-wide because a record
//     will be read across machines. No listener of this build opens either bucket yet; the
//     listener of dispatch://INFRA-557 and dispatch://INFRA-6344 will open both and make these
//     calls;
=======
//     no wider one (LastSeen): the bucket's stream info, and a direct get and a write of every
//     session's last-seen record (bus.LastSeenPrefix), fleet-wide because a record will be read
//     across machines. No listener of this build opens either bucket yet; the listener of
//     dispatch://INFRA-557 and dispatch://INFRA-6344 will open both and make these calls;
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//   - the purge of the interest bucket, which its delete-marker collection sends, and of the
//     known-session bucket, which the purge of its replaced chunks' markers sends. NATS grants a
//     purge by stream alone (the subject a purge filters to is in its request), so each reaches
//     the whole bucket; a user that holds the bucket's writes can already delete or roll up every
//     key of it, so neither removes a record that user could not, and a purge changes no
//     configuration.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The publish deny names Dispatch's lane, GitHub's lane and the CI lane (dispatchLane, githubLane,
// ciLane), on which one user alone publishes directly each; the comment on dispatchLane says what
// the deny does not stop. Each call builds the deny afresh, so a grant that takes a lane off
// (publishing) changes no other call's.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The publish deny names Dispatch's lane and GitHub's lane (dispatchLane, githubLane), on which
// one user alone publishes directly each; the comment on dispatchLane says what the deny does not
// stop. Each call builds the deny afresh, so a grant that takes one lane off (publishing) changes
// no other call's.
=======
// It holds no create, update, delete or restore of the stream or of any bucket's stream: a create
// or an update carries a configuration of the caller's choosing, and a subject transform, a
// Sources entry or a republish in it would store a publish under any subject the stream takes,
// Dispatch's and GitHub's lanes among them, or read every stream of the account (the comment on
// Measure). The topology's provisioning makes the stream and every bucket (topology.Declared), and
// once streams are operator-made the held operator alone changes one (Operator). A start that finds
// one of them missing, or holding fewer copies than the deployment's count, sends a create or a
// raise, which the server refuses naming its subject (TestNoServingUserCanChangeTheNotificationStream,
// TestAListenerUserCannotChangeABucketsConfiguration).
//
// The publish deny is every grant's (everyGrantDeny), the delete of the catch-up service's durable,
// then Dispatch's lane and GitHub's lane (dispatchLane, githubLane), on which one user alone
// publishes directly each, all store-service lanes (bus.StoreServiceLanes), and the CI events
// subjects (topology.CIEventsSubjectPrefix), which no current grant publishes directly. The
// comment on dispatchLane says what a deny does not stop. Each call builds the deny afresh, so
// taking one lane off changes no other call's.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// Subscribe: reply inboxes, then the role lanes in the machine's queue group (bus.ListenerQueue),
// which a listener of an earlier release subscribes in, and in the queue group every listener
// shares (bus.RoleLaneQueue). Every user built on this grant runs a listener that subscribes a
// role lane, Dispatch's user included (the envoy-listener beside envoy-dispatch), so each holds
// both groups. The subscribe deny names the CI lane (ciLane): no program reads the lane but
// through JetStream (the webhook listener publishes it, and its readers pull a durable of the CI
// events stream), and nats-server delivers a push consumer's messages on its deliver subject only
// while a client holds a subscription to that very subject, which the deny refuses to the users
// that keep it, ListenerHost's notifications.> subscribe among them. Edge and Dispatch drop it:
// neither subscribes a subject of the lane. So a user that aims a push consumer at the lane finds
// no subscriber for it.
func listenerGrant(machineID string) Permissions {
	durable := bus.ListenerDurable(machineID)
	publish := []string{
		bus.NotificationTopicPrefix + ">",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		jsAPI + "CONSUMER.INFO." + bus.Stream + "." + durable,
		jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + durable,
		jsAck + bus.Stream + "." + durable + ".>",
		jsAPI + "INFO",
		jsAPI + "STREAM.NAMES",
	}
	// Each bucket named here is granted to every user built on this grant: the listener's own,
	// the host user a host's sessions share (Host) and Dispatch's. What that lets a session on a
	// host write, and where it is narrowed, is the README's to say
	// (packages/envoy/infra/README.md, "Permission sets").
	for _, bucket := range bus.ListenerBuckets() {
		publish = append(publish, KVWrite(bucket)...)
	}
	publish = append(publish, ListenerState(machineID)...)
	publish = append(publish, LastSeen()...)
	publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bus.InterestBucket, jsAPI+"STREAM.PURGE."+kvStream+bus.KnownSessionBucket)
	return Permissions{
		Publish: publish,
		Subscribe: []string{
			inboxes,
			contracts.RoleTopicPrefix + "> " + bus.ListenerQueue(machineID),
			contracts.RoleTopicPrefix + "> " + bus.RoleLaneQueue,
		},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		PublishDeny:   []string{dispatchLane, githubLane, ciLane},
		SubscribeDeny: []string{ciLane},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		PublishDeny: []string{dispatchLane, githubLane},
=======
		PublishDeny: everyGrantDeny(slices.Concat([]string{dispatchLane, githubLane}, bus.StoreServiceLanes(), []string{ciEventsLane})...),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
}

// sessionConsumerCalls are the calls bus.SessionConsumers makes, which only the sets of a user no
// session shares hold (Listener and ListenerHost): consumer create, with and without a filter
// subject in its subject, info, delete, pull (CONSUMER.MSG.NEXT), pause, reset and
// acknowledgements, each on any consumer of the stream, since a session consumer is named for its
// session (bus.SessionConsumerName), and the stream's consumer list, which a listener that starts
// relaying every session at once reads instead of one info each
// (bus.SessionConsumers.ListSessionConsumers). A NATS wildcard is a whole token, so these reach
// every consumer of the stream, other listeners' durables, Dispatch's and the catch-up service's
// included, though every grant's deny refuses the delete of the catch-up service's
// (everyGrantDeny), and a consumer created through them can deliver the stream's messages to any
// subject. That reach is the listener user's alone: Dispatch and Host keep their per-durable scope
// and hold none of these, so the listener those users run refuses every registration that asks for
// consumer delivery 503 no_grant (the consumer call returns bus.ErrConsumerNotGranted), writes
// nothing of the session it names, and keeps only its own durable.
//
// The grant gives CONSUMER.LIST and CONSUMER.INFO together. bus.SessionConsumers.ProbeConsumerCalls
// uses LIST to check for the INFO permission bus.Client.SessionReadFloor needs.
//
// PAUSE and RESET are the calls of a relay's hand-over of a session's consumer: a pause holds the
// consumer's deliveries while the old relay's pull request can still reach the server, and a
// reset gives back what the old relay took. nats-server answers RESET from v2.14.0 on. No listener
// of this build sends either yet; the grant holds them first, so that every hub renders them
// before a listener that sends them connects, since a listener keeps the grant it connected with
// until it reconnects.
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

// ConsumerRepairs are the calls of the store that keeps the claims of a fixed-mode repair of a
// session consumer past the stream's end, on bus.ConsumerRepairsBucket, and no other: the bucket's
// create (STREAM.INFO, then STREAM.CREATE, with no update, so its holder never changes a bucket
// another made), the leader read of a key's last message and the walk over a session's keys
// (STREAM.MSG.GET, which only the stream's leader answers, so a copy behind the newest claims
// cannot list too few), and the claims' writes, each an expected-sequence publish on the key. It
// holds none of nats.go's KV reads (a direct get, a watcher's consumer), which a member behind the
// newest claims answers. No listener of this build makes these calls yet.
func ConsumerRepairs() []string {
	stream := kvStream + bus.ConsumerRepairsBucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + bus.ConsumerRepairsBucket + ".>",
	}
}

// Listener is the grant envoy-listener needs as machine machineID: the listener grant
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// (listenerGrant), then the merge-state bucket's purge, which retires a record's earlier
// generations without leaving a tombstone in that unexpiring bucket (internal/mergestate), and which
// no Host, Dispatch or session set holds, then the session consumers' calls (sessionConsumerCalls).
// Then come the session consumers' selection bucket's leader read and key writes (KVRecordStore of
// consumernames.SessionBucket), which the fresh consumer naming mode keeps and the operator alone
// creates, and last the repair claims' calls (ConsumerRepairs). ListenerHost, WebhookListener and
// WebhookListenerHost hold these calls too. Edge narrows the selection writes (edgeSelectionWrites)
// and holds no repair-bucket create.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// (listenerGrant), then the session consumers' calls (sessionConsumerCalls). Last come the session
// consumers' selection bucket's leader read and key writes (KVRecordStore of
// consumernames.SessionBucket), which the fresh consumer naming mode keeps and the operator alone
// creates. ListenerHost, WebhookListener and WebhookListenerHost hold these calls too.
=======
// (listenerGrant), then the session consumers' calls (sessionConsumerCalls). Last come the session
// consumers' selection bucket's leader read and key writes (KVRecordStore of
// bus.SessionConsumersBucket, consumernames.SessionBucket), which the fresh consumer naming mode
// keeps and no listener creates: the topology's provisioning makes the bucket (topology.Declared),
// and the held operator alone besides it.
// ListenerHost, WebhookListener and WebhookListenerHost hold these calls too.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// A hub that renders this set for its own listener gives that listener consumer delivery.
// A listener connecting as a host or Dispatch user has none, and has no session of its own registered
// at all: every registration it cannot give a consumer is refused by name and writes nothing.
// It keeps the listener grant's deny of Dispatch's lane, GitHub's lane and the CI lane.
// The listener that receives GitHub's webhook takes WebhookListener instead.
//
// No listener reads the Legion task bucket, and this grant holds no subject of it.
func Listener(machineID string) Permissions {
	grant := listenerGrant(machineID)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	grant.Publish = append(grant.Publish, sessionConsumerCalls()...)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	grant.Publish = append(grant.Publish, KVRecordStore(consumernames.SessionBucket)...)
	grant.Publish = append(grant.Publish, ConsumerRepairs()...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	grant.Publish = append(grant.Publish, KVRecordStore(consumernames.SessionBucket)...)
=======
	grant.Publish = append(grant.Publish, KVRecordStore(bus.SessionConsumersBucket)...)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	return grant
}

// ListenerHost is the grant of a listener's own NATS user, one no session shares, as machine
// machineID. It takes Listener's set, which already includes the session consumers' calls, then
// adds a subscribe to every notification topic (bus.NotificationTopicPrefix) that nothing now uses.
// It existed for the opt-in that had a listener hold a core subscription on
// notifications.> for the sessions it served, and that opt-in went with the listener's push to a
// session's serving port, so this set grants the listener's set and the one subscribe nothing
// reads. It keeps the subscribe rather than dropping it, and so stays a set of its own rather than
// an alias, because a change to a set rewrites every hub's rendered authorization: it replaces a VM
// hub's instance and reaches a clustered hub only as a live reload, which is left to later work.
// The set holds none of the session's publish entries, so a process connecting as this user can
// neither publish a session's agent stream frames nor subscribe to a session's control subject.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// It keeps the listener grant's deny of Dispatch's lane, GitHub's lane and the CI lane; the
// listener that receives GitHub's webhook takes WebhookListenerHost instead. Host stays the set of
// a user a host's sessions share.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// It keeps the listener grant's deny of Dispatch's lane and GitHub's lane; the listener that
// receives GitHub's webhook takes WebhookListenerHost instead. Host stays the set of a user a
// host's sessions share.
=======
// It keeps the listener grant's deny: every grant's (everyGrantDeny), Dispatch's and GitHub's
// lanes, every store-service lane and the CI events subjects; the listener that receives GitHub's
// webhook takes WebhookListenerHost instead. Host stays the set of a user a host's sessions share.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func ListenerHost(machineID string) Permissions {
	grant := Listener(machineID)
	grant.Subscribe = append(grant.Subscribe, bus.NotificationTopicPrefix+">")
	return grant
}

// edgeInboxPrefix begins the inbox prefix of every edge listener (EdgeInboxPrefix).
const edgeInboxPrefix = "_INBOX_envoy_edge_"

// EdgeInboxPrefix is the inbox prefix of every connection the edge listener of machine machineID
// makes (cmd/listener in edge mode, nats.CustomInboxPrefix): _INBOX_envoy_edge_<machine id>, the
// machine id in the listener's spelling (bus.ListenerSpelling), as its durable spells it. So its
// request replies and its push consumers' deliveries arrive under a prefix of its own, which Edge
// subscribes in place of every reply inbox, and one edge machine is delivered no other machine's
// replies. The spelling writes each dot as %2E, so a dotted id, such as a fully qualified host
// name, is one subject token, and an id with no dot, '/' or '\' stays as it is. Edge refuses an id
// that holds '%' or a space, whose spelling another id can share, so no machine's prefix covers or
// equals another's.
func EdgeInboxPrefix(machineID string) string {
	return edgeInboxPrefix + bus.ListenerSpelling(machineID)
}

// EdgeRelayReplyPrefix is the receipt family of the edge listener of machine machineID:
// bus.RelayReplyPrefix followed by the machine id in the listener's spelling (bus.ListenerSpelling),
// under which its session relay names a relay frame's receipt subject (that family, then a nuid,
// the session id and a token). Edge subscribes only its own machine's family, so no edge machine
// subscribes another machine's receipts, and since it can change no stream's subjects, no stream
// it reads captures them. It publishes every edge machine's (bus.RelayReplyPrefix): the listener
// serving a session's relay socket may be another edge machine than the one holding the session's
// consumer, and it publishes the receipt on the owner's family. So one edge machine can forge a
// receipt for another machine's frame, which adds nothing past the reach Edge already leaves it:
// it can update or delete any consumer of the stream. The spelling makes a dotted id one subject
// token, and Edge refuses the ids EdgeInboxPrefix names, so no machine's family covers or equals
// another's.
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
//     role subjects. At this head only a role subject's exception goes there: a failed delivery's
//     report, or an unheld role's refusal. No listener publishes an exception for an agent
//     subject (cmd/listener's isControlTopic covers the role subjects alone).
//
// So a direct publish of the edge's reaches no Dispatch, GitHub, Slack, team or Legion event, no
// other project's role lane and no role lane in the form that names no project, nothing on the
// kept role lane (bus.KeptTopicPrefix, its copies and drain cursors, which only a listener that
// takes the role lane writes), no exception of any other topic and no reply to another client's
// request. A message on a role lane of its own project that names a role of another project is
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// the shared listeners' role lane to refuse. It holds no create or update of the stream or of any
// bucket's stream, no direct get of any bucket, and none of the calls of the listener state bucket
// (ListenerState) or of the last-seen bucket (LastSeen), which Listener holds and which include
// those buckets' stream create, update and direct gets, so it cannot change any stream's
// configuration - its subjects, its limits, or a republish. Two answers the server sends with no
// body on whatever reply subject a client names, each needing no other client, could still reach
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// the shared listeners' role lane to refuse. It holds no create or update of the stream or of any
// bucket's stream, no direct get of any bucket, and none of the calls of the listener state bucket
// (ListenerState) or of the last-seen bucket (LastSeen), which Listener holds and which include
// those buckets' stream create, update and direct gets, so it cannot change any stream's
// configuration - its subjects, its limits, or a republish. On nats-server 2.15.1 a holder of this
// set could, though, delete any stream of its account, through two answers the server sends with
// no body on whatever reply subject a client names, each needing no other client: a no_wait pull
// on a consumer with nothing to deliver is answered a "404 No Messages" status, and a synchronous
// ack an empty reply, so either aimed at $JS.API.STREAM.DELETE.<s> deletes stream <s> (the
// consumer calls below, TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete). That reach is
// availability only - no message of any project crosses it - and was accepted for day one until
// the hub that renders this set ran nats-server 2.15.3. That is met: nats-server 2.15.3, which the
// clustered hub runs, refuses every publish whose reply is under $JS., and the clustered hub is the
// only hub the deployment renders this set on, so no deployed edge has the reach. The two routes
// that would change a stream's configuration are both held off:
//   - A republish carries the stored value to its destination with that value as its body, and a
//     destination under $JS.API. is a request of the account's: on nats-server 2.15.1 an empty
//     value republished to a stream delete deletes the stream, and a non-empty one is refused as
//     that request's body; 2.15.3 suppresses a republish there
//     (TestTheEdgeCannotSetABucketToRepublishIntoTheJetStreamAPI).
=======
// the shared listeners' role lane to refuse. Like Listener, it holds no create or update of the
// stream or of any bucket's stream, so it cannot change any stream's configuration - its subjects,
// its limits, or a republish; and it holds no direct get of any bucket, and none of the calls of
// the listener state bucket (ListenerState) or of the last-seen bucket (LastSeen), which Listener
// holds and which include those buckets' direct gets. On nats-server 2.15.1 a holder of this
// set could, though, delete any stream of its account, through two answers the server sends with
// no body on whatever reply subject a client names, each needing no other client: a no_wait pull
// on a consumer with nothing to deliver is answered a "404 No Messages" status, and a synchronous
// ack an empty reply, so either aimed at $JS.API.STREAM.DELETE.<s> deletes stream <s> (the
// consumer calls below, TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete). That reach is
// availability only - no message of any project crosses it - and was accepted for day one until
// the hub that renders this set ran nats-server 2.15.3. That is met: nats-server 2.15.3, which the
// clustered hub runs, refuses every publish whose reply is under $JS., and the clustered hub is the
// only hub the deployment renders this set on, so no deployed edge has the reach. The two routes
// that would change a stream's configuration are both held off:
//   - A republish carries the stored value to its destination with that value as its body, and a
//     destination under $JS.API. is a request of the account's: on nats-server 2.15.1 an empty
//     value republished to a stream delete deletes the stream, and a non-empty one is refused as
//     that request's body; 2.15.3 suppresses a republish there
//     (TestTheEdgeCannotSetABucketToRepublishIntoTheJetStreamAPI).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//   - The stream itself answers a direct get, through the account's own JetStream client, on
//     whatever reply subject the request names, with the stored value as the body, so a direct get
//     aimed at $JS.API. would have the API take that value as a request of the account's;
//     nats-server 2.15.4 refuses the request at its publish
//     (TestTheEdgeHoldsNoDirectGetWhoseAnswerReachesTheJetStreamAPI). So the edge reads each
//     bucket with a stream message get (bus.WithStreamMessageReads), whose answer the JetStream API
//     publishes as its own; in the same row that get, a stream info and a stored publish, each
//     with its reply aimed at the API, are refused at their publish too.
//
// Its start reads the stream and refuses when it is missing, and finds each bucket it opens
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// (bus.EnsureKeyValue): the interest, role, session and spent-proof buckets end the start, naming
// the create or raise the server refused, when the server lacks one or holds it at fewer copies
// than the deployment's count; the Legion agent bucket's open logs one error and is retried in the
// background, and so is the known-session bucket's, which raises no bucket it finds. Every other
// listener of this build creates the spent-proof bucket at its start (cmd/listener's
// ensureSpentProofBucket), so a full listener starts before an edge listener. It holds no call of
// the listener state bucket (ListenerState) or of the last-seen bucket (LastSeen), so a listener
// under this grant cannot open either bucket. The rest of Listener's publish list stays as it is:
// the stream's info and stored-message get, its durable's calls, JetStream's account info and
// stream names ($JS.API.STREAM.NAMES), the KV calls of every bucket of bus.ListenerBuckets but its
// stream's create, its update and its direct get, the purges of the interest bucket and of the
// known-session bucket (the edge's known-session store runs the chunk-marker pass too), the session
// consumers' calls, the session consumers' selection bucket's leader read (KVRecordStore of
// consumernames.SessionBucket), which the fixed naming mode's read of the cutover marker and the
// fresh mode's selection records take, and which holds no direct get, and the repair claims' calls
// but the repairs bucket's create (ConsumerRepairs), so an edge listener reads and writes the
// claims in a bucket a full listener made. Its writes to the selection bucket are narrowed
// (edgeSelectionWrites): a session's record, under a key of one token, and its own durable's record
// alone, so it writes neither the sentinel (consumernames.SentinelKey) nor another listener's
// durable record. A shared listener's sweep ends the bucket's replay mode, which rewrites the
// sentinel; an edge listener's sweep does not (cmd/listener's sessionConsumerSweep).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// (bus.EnsureKeyValue): the interest, role, session and spent-proof buckets end the start, naming
// the create or raise the server refused, when the server lacks one or holds it at fewer copies
// than the deployment's count; the Legion agent bucket's open logs one error and is retried in the
// background, and so is the known-session bucket's, which raises no bucket it finds. Every other
// listener of this build creates the spent-proof bucket at its start (cmd/listener's
// ensureSpentProofBucket), so a full listener starts before an edge listener. It holds no call of
// the listener state bucket (ListenerState) or of the last-seen bucket (LastSeen), so a listener
// under this grant cannot open either bucket. The rest of Listener's publish list stays as it is:
// the stream's info and stored-message get, its durable's calls, JetStream's account info and
// stream names ($JS.API.STREAM.NAMES), the KV calls of every bucket of bus.ListenerBuckets but its
// stream's create, its update and its direct get, the purges of the interest bucket and of the
// known-session bucket (the edge's known-session store runs the chunk-marker pass too), the session
// consumers' calls, and the session consumers' selection bucket's leader read (KVRecordStore of
// consumernames.SessionBucket), which the fixed naming mode's read of the cutover marker and the
// fresh mode's selection records take, and which holds no direct get. Its writes to that bucket are
// narrowed (edgeSelectionWrites): a session's record, under a key of one token, and its own
// durable's record alone, so it writes neither the sentinel (consumernames.SentinelKey) nor another
// listener's durable record. A shared listener's sweep ends the bucket's replay mode, which
// rewrites the sentinel; an edge listener's sweep does not (cmd/listener's sessionConsumerSweep).
=======
// (bus.OpenKeyValueAtStart): the interest, role, session and spent-proof buckets end the start,
// naming the bucket (bus.ErrBucketMissing), when the server lacks one; the Legion agent bucket's
// open logs one error and is retried in the background, and so is the known-session bucket's. No
// listener makes or changes a bucket. No listener's
// grant makes the spent-proof bucket, or any other: the topology's provisioning makes each of them
// (topology.Declared) before a listener starts. It holds no call of the listener state bucket
// (ListenerState) or of the last-seen bucket (LastSeen), so a listener under this grant cannot open
// either bucket. The rest of Listener's publish list stays as it is: the stream's info and
// stored-message get, its durable's calls, JetStream's account info and stream names
// ($JS.API.STREAM.NAMES), the KV calls of every bucket of bus.ListenerBuckets but its direct get,
// the purges of the interest bucket and of the known-session bucket (the edge's known-session
// store runs the chunk-marker pass too), the session consumers' calls, and the session consumers'
// selection bucket's leader read (KVRecordStore of bus.SessionConsumersBucket), which the fixed
// naming mode's read of the cutover marker and the fresh mode's selection records take, and which
// holds no direct get. Its writes to that bucket are narrowed (edgeSelectionWrites): a session's
// record, under a key of one token, and its own durable's record alone, so it writes neither the
// sentinel (consumernames.SentinelKey) nor another listener's durable record. A shared listener's
// sweep ends the bucket's replay mode, which rewrites the sentinel; an edge listener's sweep does
// not (cmd/listener's sessionConsumerSweep).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// It holds no subject of the Legion task bucket, as Listener holds none.
// Nor does it hold the merge-state bucket's purge: an edge listener mounts no GitHub webhook route,
// so it retires no merge-state record.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Its publish deny is Listener's: Dispatch's lane, GitHub's lane and the CI lane (dispatchLane,
// githubLane, ciLane). An edge listener publishes none of them, and only Dispatch's user and the
// webhook listener's take a lane off. Its publish list names none of them, so the deny refuses
// nothing that list admits today. It keeps each lane refused if the list grows.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Its publish deny is Listener's: Dispatch's lane and GitHub's lane (dispatchLane, githubLane).
// An edge listener publishes neither lane, and only Dispatch's user and the webhook listener's
// take a lane off. Its publish list names neither lane, so the deny refuses nothing that list
// admits today. It keeps both lanes refused if the list grows.
=======
// Its publish deny is Listener's: every grant's (everyGrantDeny), Dispatch's lane, GitHub's lane
// (dispatchLane, githubLane), every store-service lane (bus.StoreServiceLanes), and the CI events
// subjects (topology.CIEventsSubjectPrefix). An edge listener publishes none of them; only
// Dispatch's user and the webhook listener's take their publisher lane off. The deny of the catch-up
// service's durable refuses a delete its session consumers' calls admit; its publish list names
// none of the lanes, so their deny refuses nothing that list admits today.
// It keeps them refused if the list grows.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
// delivers. Its lists name no agent stream subject. nats-server 2.15.4 refuses it a subscription
// to notifications.envoy.deliver.> under the allow entry notifications.envoy.deliver.*: it checks
// a subscription against the allow list as a filter (client.go:3474-3480, Sublist.MatchFilter at
// sublist.go:565-596), and that entry covers a filter of one token past the prefix, not ">"
// (TestTheEdgeGrantsConsumerCallsReachPastItsPublishList).
//
// What the lists do not hold back. TestTheEdgeGrantsConsumerCallsReachPastItsPublishList,
// TestAnEdgePushConsumerDeliveringOnItsAccountsJetStreamAPI,
// TestAPushConsumersHeartbeatAimedAtAStreamDeleteWhileAClientSubscribesIt and
// TestAPullStatusAndAnAckAnswerAimedAtAStreamDelete pin these on the clustered hub's image
// (testnats.HubImage, nats-server 2.15.4); the bucket-stream consumer is read from the server's
// rule, not run:
//   - The session consumers' calls name the consumer by *, since each session's consumer is named
//     for its session (bus.SessionConsumerName). A NATS wildcard matches a whole token and a
//     consumer name is one token, so no permission can hold these calls to the edge's own
//     consumers: the edge can create, update (a create with the update action), delete, read,
//     pull, pause and reset any consumer of the stream, every other listener's durable,
//     Dispatch's and every session's consumer among them, and so take another listener's push
//     deliveries.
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
//     bucket writes (edgeSelectionWrites) write every session's selection record, which names the
//     consumer a session's messages come from in the fresh naming mode, and its repair claims'
//     writes (ConsumerRepairs) write every session's claims: no reach past the consumer calls
//     above, which already create, update and delete any session's consumer.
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
	removed = append(removed, LastSeen()...)
	removed = append(removed, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	publish := []string{contracts.AgentTopicPrefix + ">"}
	for _, project := range projects {
		publish = append(publish, contracts.RoleTopicPrefix+project+".>")
	}
	// Each entry is written for each project in turn, as a hub renders the golden's one project's
	// entries (edge.golden.json), so a multi-project grant lists every role subject, then every
	// report subject.
	for _, project := range projects {
		publish = append(publish, bus.LegionReportSubject(project))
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
	listener := Listener(machineID)
	for _, entry := range listener.Publish {
		switch {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		case slices.Contains(removed, entry), configuresStream(entry):
		case entry == kvSubjects+consumernames.SessionBucket+".>":
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		case slices.Contains(removed, entry):
		case entry == kvSubjects+consumernames.SessionBucket+".>":
=======
		case slices.Contains(removed, entry):
		case entry == kvSubjects+bus.SessionConsumersBucket+".>":
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			publish = append(publish, edgeSelectionWrites(machineID)...)
		default:
			publish = append(publish, entry)
		}
	}
	return Permissions{
		Publish:     publish,
		Subscribe:   []string{EdgeInboxPrefix(machineID) + ".>", bus.DeliverSubjectPrefix + "*", EdgeRelayReplyPrefix(machineID) + ".>"},
		PublishDeny: listener.PublishDeny,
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
		kvSubjects + bus.SessionConsumersBucket + ".*",
		kvSubjects + bus.SessionConsumersBucket + "." + consumernames.DurableKey(bus.ListenerDurable(machineID)),
	}
}

// KVWrite are the calls nats.go's KV makes on one bucket it finds, in the order the grants list
// them: listenerGrant lists them for each of bus.ListenerBuckets, Dispatch for the redelivery
// bucket. They hold no create or update of the bucket's stream, which carries a configuration of
// the caller's choosing: the topology's provisioning makes the bucket at the deployment's copies
// (topology.Declared). No program makes or changes a bucket: a start that finds the bucket missing
// stops naming it (bus.OpenKeyValueAtStart, bus.ErrBucketMissing).
func KVWrite(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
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
// it for the session consumers' selection bucket (Listener), which the topology's provisioning
// makes (topology.Declared), and the held operator's create-bucket besides it: every
// session-consumer call refuses until one of them makes it.
func KVRecordStore(bucket string) []string {
	return []string{
		jsAPI + "STREAM.MSG.GET." + kvStream + bucket,
		kvSubjects + bucket + ".>",
	}
}

// ListenerState is the listener state bucket's part of listenerGrant for machine machineID: the
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// nine subjects that the calls of a listener that opens bus.ListenerStateBucket send, each no
// wider than its call. No listener of this build opens the bucket yet; these are the calls the
// listener that opens it will make. Below, <u> is the
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// nine subjects that the calls of a listener that opens bus.ListenerStateBucket send, each no
// wider than its call. No listener of this build opens the bucket yet; the listener of
// dispatch://INFRA-557 and dispatch://INFRA-6344 will make these calls. Below, <u> is the
=======
// seven subjects that the calls of a listener that opens bus.ListenerStateBucket send, each no
// wider than its call. No listener of this build opens the bucket yet; the listener of
// dispatch://INFRA-557 and dispatch://INFRA-6344 will make these calls. Below, <u> is the
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// machine's durable (bus.ListenerDurable) as the bucket's keys spell it (bus.ListenerLeaseKey):
// each byte other than '-', '/', '_', '=', a letter or a digit, each '.' and the '%' of each of
// the durable's escapes among them, is written as '/' and two upper-case hex digits, so <u> holds
// no '.' and is one subject token: a dotted id's durable listener-host%2Eexample is
// listener-host/252Eexample there. Each call is named by its function: paths are packages/envoy's,
// and nats.go's at v1.55.0 where the text says nats.go. Such a listener opens the bucket with
// bus.OpenKeyValueAtStart, and reads and writes its keys with nats.go's KeyValue calls through the
// handle that open returns. The sessions' last-seen records have a bucket of their own, whose
// calls LastSeen holds.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
//   - $JS.API.STREAM.INFO.KV_envoy_listener: the open's lookups and its read of a found bucket
//     (internal/bus/kv_ensure.go, ensureKeyValue: its lookUpBucket, which awaitBucketApplied
//     takes again, and its js.StreamInfo), the copy and leader waits (internal/bus/start_wait.go,
//     awaitStream, from ensureKeyValue's awaitReplicasCurrent and awaitStreamLeader), the handle's
//     open (internal/bus/kv.go, wrapKeyValue), the read of an age raise, an update's read-back
//     (internal/bus/stream.go, updateStream) and the keeper's read of the bucket it raises
//     (kv_ensure.go, readBucketStream, from internal/bus/keeper.go, bus.Client.keepPass): nats.go's
//     (*js).StreamInfo in jsm.go and jetstream's (*jetStream).Stream in jetstream/jetstream.go.
//   - $JS.API.STREAM.CREATE.KV_envoy_listener: the create of an absent bucket (internal/bus/
//     kv_create.go, createBucketStream, from ensureKeyValue's createBucket): nats.go's AddStream in
//     jsm.go, from (*js).CreateKeyValue in nats.go's kv.go.
//   - $JS.API.STREAM.UPDATE.KV_envoy_listener: the copy raise (ensureKeyValue to raiseStream to
//     updateStream), the age raise, the keeper's raise (keepPass to raiseStream) and nats.go's
//     update of a bucket another pod created first (nats.go's CreateKeyValue): UpdateStream in
//     nats.go's jsm.go.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
//   - $JS.API.STREAM.INFO.KV_envoy_listener: the open's lookups and its read of a found bucket
//     (internal/bus/kv_ensure.go, ensureKeyValue: its lookUpBucket, which awaitBucketApplied
//     takes again, and its js.StreamInfo), the copy and leader waits (internal/bus/start_wait.go,
//     awaitStream, from ensureKeyValue's awaitReplicasCurrent and awaitStreamLeader), the handle's
//     open (internal/bus/kv.go, wrapKeyValue), the read of an age raise, an update's read-back
//     (internal/bus/stream.go, updateStream) and the keeper's read of the bucket it raises
//     (kv_ensure.go, readBucketStream, from internal/bus/keeper.go, bus.Client.keepBuckets): nats.go's
//     (*js).StreamInfo in jsm.go and jetstream's (*jetStream).Stream in jetstream/jetstream.go.
//   - $JS.API.STREAM.CREATE.KV_envoy_listener: the create of an absent bucket (internal/bus/
//     kv_create.go, createBucketStream, from ensureKeyValue's createBucket): nats.go's AddStream in
//     jsm.go, from (*js).CreateKeyValue in nats.go's kv.go.
//   - $JS.API.STREAM.UPDATE.KV_envoy_listener: the copy raise (ensureKeyValue to raiseStream to
//     updateStream), the age raise, the keeper's raise (keepBuckets to raiseStream) and nats.go's
//     update of a bucket another pod created first (nats.go's CreateKeyValue): UpdateStream in
//     nats.go's jsm.go.
=======
//   - $JS.API.STREAM.INFO.KV_envoy_listener: the open's lookup and read of a found bucket
//     (internal/bus/kv_open_start.go, openKeyValueAtStart), its leader wait
//     (internal/bus/start_wait.go, awaitStreamLeader and awaitStream), and the handle's open
//     (internal/bus/kv.go, wrapKeyValue): nats.go's (*js).StreamInfo in jsm.go and jetstream's
//     (*jetStream).Stream in jetstream/jetstream.go.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//   - $JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.<key>, one subject for each key family
//     below: every Get, a direct get of the key's last message with no body, since every bucket
//     nats.go creates allows direct gets (nats.go's CreateKeyValue sets AllowDirect, (*kvs).get
//     reads by it, and (*js).getMsg in jsm.go sends the get), and the read nats.go's (*kvs).Create
//     makes of its key after a write that failed.
//   - $KV.envoy_listener.<key>, one subject for each key family below: every write, a publish to
//     the key's subject - nats.go's (*kvs).Put, Create and Update (both through (*kvs).update) and
//     Delete, in nats.go's kv.go.
//
// The three key families, each the machine's own, and the calls that listener will make on each:
//   - lease.<u> (bus.ListenerLeaseKey), the machine's delivery lease: read by Get, and after a
//     failed Create; written by Create, to take the lease, and by Update, to renew and release it.
//   - handback.<u>.* (bus.ListenerHandBackPrefix), one token after the prefix, the revision a mark
//     vouches for: written by Put, read by Get.
//   - delivery.<u>.*.* (bus.ListenerLedgerPrefix), two tokens after the prefix, the digest and the
//     session token: written by Create and Update (an attempt), Put (a record) and Delete (a
//     clear), read by Get and after a failed Create.
//
// This set holds no other call on the bucket. A listener that keeps to the calls above needs no
// other: bus.KeyValue offers no Watch, WatchAll, History, Keys or ListKeys (its doc,
// internal/bus/kv.go), and none of its GetRevision (a direct get on the stream's bare subject),
// WatchKeys, WatchFilteredKeys and ReadHistory (a consumer create) or GetFromLeader (a
// STREAM.MSG.GET with a request body) is among the calls above. So this set holds none of the
// stream message get, consumer create and delete or flow-control replies KVWrite grants for every
// bucket of bus.ListenerBuckets, and no direct get of a key outside the three families: every
// read it allows is of a key this machine's user may write. It holds no create or update of the
// bucket's stream either: the topology's provisioning makes the bucket (topology.Declared), and
// the open sends neither: one that finds the bucket missing answers bus.ErrBucketMissing and
// creates nothing, and one that finds it changes nothing of it (internal/bus/kv_open_start.go,
// openKeyValueAtStart). The other call the open needs is listenerGrant's own: the reply inboxes
// every answer arrives on.
//
// What this set holds is a subject's reach, and a NATS grant acts on subjects alone, not on a
// message's headers. So a machine's user cannot write another machine's keys by a key write, nor
// request a read of one by a direct get, and cannot change the bucket's limits or any other
// setting, but the bucket is still no machine's own: every listener user of the fleet can purge
// it and read every answer it sends another machine. A write to the user's own key may carry the
// header Nats-Rollup: all, which the bucket's stream takes, since nats.go creates every bucket
// with AllowRollup set and DenyPurge unset (nats.go's CreateKeyValue), and answers by purging
// every key of every machine (nats-server v2.15.1 server/stream.go,
// processJetStreamMsgWithRollup). And the _INBOX.> subscription of listenerGrant receives
// every reply any client gets, another machine's direct-get answer included: the refused direct
// get stops a machine's user asking for another machine's key, not reading the answer. The bucket
// therefore trusts all listener users of the fleet, as that shared _INBOX.> subscription already
// trusts them with every reply.
func ListenerState(machineID string) []string {
	durable := bus.ListenerDurable(machineID)
	return keyedBucketCalls(bus.ListenerStateBucket,
		bus.ListenerLeaseKey(machineID),
		bus.ListenerHandBackPrefix(durable)+"*",
		bus.ListenerLedgerPrefix(durable)+"*.*",
	)
}

// keyedBucketCalls are the subjects ListenerState and LastSeen grant on bucket, for a user that
// opens it and reads and writes its keys by key alone: its stream's info, then a direct get of
// each of keys, then a write of each, in the order keys come. They hold no create or update of
// the bucket's stream.
func keyedBucketCalls(bucket string, keys ...string) []string {
	stream := kvStream + bucket
	calls := []string{jsAPI + "STREAM.INFO." + stream}
	for _, key := range keys {
		calls = append(calls, jsAPI+"DIRECT.GET."+stream+"."+kvSubjects+bucket+"."+key)
	}
	for _, key := range keys {
		calls = append(calls, kvSubjects+bucket+"."+key)
	}
	return calls
}

// LastSeen is the last-seen bucket's part of listenerGrant, the same for every machine: the three
// subjects that the calls of a listener that opens bus.LastSeenBucket send, each no wider than its
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// call. No listener of this build opens the bucket yet; these are the calls the listener that
// opens it will make. Each call is named by its function, as
// ListenerState's are. Such a listener opens the bucket with bus.EnsureKeyValue on its bus
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// call. No listener of this build opens the bucket yet; the listener of dispatch://INFRA-557 and
// dispatch://INFRA-6344 will make these calls. Each call is named by its function, as
// ListenerState's are. Such a listener opens the bucket with bus.EnsureKeyValue on its bus
=======
// call. No listener of this build opens the bucket yet; the listener of dispatch://INFRA-557 and
// dispatch://INFRA-6344 will make these calls. Each call is named by its function, as
// ListenerState's are. Such a listener opens the bucket with bus.OpenKeyValueAtStart on its bus
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// client's connection, and reads and writes its records with nats.go's KeyValue calls through the
// handle that open returns.
//
//   - $JS.API.STREAM.INFO.KV_envoy_last_seen: the open's lookup and its read of a found bucket,
//     its leader wait and the handle's open, as for the listener state bucket.
//   - $JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.* (bus.LastSeenPrefix), one
//     token after the prefix, the session token: read by Get, for every session whichever machine
//     registered it.
//   - $KV.envoy_last_seen.seen.*: written by Put, for every session whichever machine registered
//     it.
//
// This set holds no other call on the bucket: none of the stream message get, consumer create
// and delete or flow-control replies KVWrite grants, no direct get of a key outside seen.*, and no
// create or update of the bucket's stream, which the topology's provisioning makes
// (topology.Declared). Its keys are every session's, not one machine's, because that listener will
// read a session's record on machines other than the one the session registered through
// (bus.LastSeenPrefix). So every listener user of the fleet may write and read all of it, and can
// purge it by a roll-up, as ListenerState says of the listener state bucket, but cannot change its
// configuration.
func LastSeen() []string {
	return keyedBucketCalls(bus.LastSeenBucket, bus.LastSeenPrefix+"*")
}

// DispatchDurables are the fixed durable consumers of the stream that Dispatch's grant lets it
// bind, beside the listener durable of its machine id: the two delivery intakes' and the Legion
// state intake's. Two users holding Dispatch would bind the same ones.
func DispatchDurables() []string {
	return []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable}
}

// Dispatch is the grant of Dispatch's one NATS user, which envoy-dispatch and the envoy-listener
// beside it share: the listener grant (listenerGrant) of the listener's machine id, then what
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
// acknowledgements of each durable Dispatch binds, the KV calls for its webhook-redelivery bucket,
// and every session's agent stream control subject. Subscribe: every session's agent stream
// frames.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Its publish deny is the listener grant's with Dispatch's lane (dispatchLane) and the CI lane
// (ciLane) taken off. It allows Dispatch's lane, since envoy-dispatch's outbox publishes every
// event there as this user. It allows the CI lane, which Dispatch never publishes, because the
// deployment repository's pin mover moves the broker, whose auth service answers Dispatch with
// this grant, only to a release whose Dispatch grant still contains the grant of every Dispatch
// build that may serve, and the Dispatch release in production holds a grant with no deny of the
// CI lane: this grant keeps the lane open until Dispatch's server pin passes this release. No
// session connects as this user, so no session publishes on the CI lane through it. It still
// denies GitHub's lane, which Dispatch never publishes: its redelivery sweep asks GitHub to send a
// missed delivery to the webhook listener again. It also denies the listener's resume lane
// (resumeLane). It holds no subscribe deny: its subscribe reaches no subject of the CI lane, and
// the pin mover's rule above holds the broker at a release before one whose Dispatch grant adds a
// subscribe deny, until Dispatch's server and listener pins pass it, so add one only after they
// have.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Its publish deny is the listener grant's with Dispatch's lane (dispatchLane) taken off, so this
// set still allows that lane: envoy-dispatch's outbox publishes every event there as this user. It
// still denies GitHub's lane, which Dispatch never publishes: its redelivery sweep asks GitHub to
// send a missed delivery to the webhook listener again. It also denies the listener's resume lane
// (resumeLane).
=======
// Its publish deny is the listener grant's with Dispatch's lane (dispatchLane) taken off, so this
// set still allows that lane: envoy-dispatch's outbox publishes every event there as this user. It
// still denies GitHub's lane, which Dispatch never publishes: its redelivery sweep asks GitHub to
// send a missed delivery to the webhook listener again. It also denies every grant's
// (everyGrantDeny), every store-service lane, the CI events subjects (ciEventsLane), and the
// listener's resume lane (resumeLane).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// It keeps the rest of the listener's own lanes, the kept lane (bus.KeptTopicPrefix) and the
// takeover lane (bus.TakeoverSubjectPrefix), and every wake subject (bus.IsLegionWakeSubject),
// since this user publishes them. The outbox keeps a role route's copy on the kept lane
// (internal/dispatch/outbox/role.go). The listener beside envoy-dispatch keeps a role message with
// no holder there and moves the kept lane's drain cursors (cmd/listener/role_keep.go). Its sweep
// also runs the passes of the takeover records, and a pass writes its record again on the takeover
// lane (cmd/listener/role_takeover.go). It also reports role, agent and followed-topic wakes on
// the shared wake subject (bus.LegionWakeTopic) and on each known project's
// (contracts.LegionWakeSubject), and its listener_ready on the shared one alone
// (cmd/listener/wake.go). It keeps every session's agent subject
// too (contracts.LegacyAgentSubject): Dispatch queues a person's targeted message there for a
// session no store of the listener's holds (internal/dispatch/api/message_queue_publish.go).
//
// Dispatch may publish and subscribe on the document-room subjects (bus.RoomSubjectPrefix).
// Replies stay under that prefix, so Dispatch needs neither allow_responses nor publish
// access to _INBOX.>. No other grant in this package reaches the room subjects. A user
// whose permissions a deployment writes itself (the hub components' permissions input)
// has the deployment's grant and is outside this rule.
func Dispatch(machineID string) Permissions {
	listener := publishing(listenerGrant(machineID), dispatchLane, ciLane)
	publish := listener.Publish
	for _, durable := range DispatchDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
			jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
		)
		// The delivery intake's durable has several filter subjects, and the create or update of
		// such a consumer names no filter in its subject (nats.go's and bus's
		// consumerCreateSubject).
		if durable == bus.DispatchDeliveryDurable {
			publish = append(publish, jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable)
		}
		publish = append(publish,
			jsAPI+"CONSUMER.DELETE."+bus.Stream+"."+durable,
			jsAck+bus.Stream+"."+durable+".>",
		)
	}
	publish = append(publish, KVWrite(bus.WebhookRedeliveryBucket)...)
	publish = append(publish, contracts.AgentStreamControlSubject("*"), bus.RoomSubjectPrefix+">")
	return Permissions{
		Publish:     publish,
		Subscribe:   append(listener.Subscribe, contracts.AgentStreamFramesSubject("*"), bus.RoomSubjectPrefix+">"),
		PublishDeny: append(listener.PublishDeny, resumeLane),
	}
}

// session is the grant of the session sessionID names, which SessionPattern fills with * and
// Session with one session's id. Publish: replies (the receipt of each relay frame, the answer to
// the listener's connection probe and to Dispatch's agent stream replay), on the subjects replies
// names, then the session's agent stream frames (contracts.AgentStreamFramesSubject). Subscribe:
// its relay subject (bus.DeliverSubject), the subject the listener that owns the session publishes
// every message of the session's consumer (bus.SessionConsumerName) on, then its agent stream's
// control subject (contracts.AgentStreamControlSubject), and no other subject. Its publish deny is
// every grant's (everyGrantDeny), which refuses nothing its publish list admits.
func session(sessionID, replies string) Permissions {
	return Permissions{
		Publish: []string{replies, contracts.AgentStreamFramesSubject(sessionID)},
		Subscribe: []string{
			bus.DeliverSubject(sessionID),
			contracts.AgentStreamControlSubject(sessionID),
		},
		PublishDeny: everyGrantDeny(),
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
// (notifications.legion.<project>.controller, where a Legion daemon of an earlier release
// publishes its controller notices): it registers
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

// MachineIDToken is SessionToken's rule with the dot allowed: whether id can name the machine a
// grant is built for. A machine id may hold dots, since every name a grant builds from it spells
// each dot out (bus.ListenerSpelling: bus.ListenerDurable, bus.ListenerQueue, EdgeInboxPrefix and
// EdgeRelayReplyPrefix), so each name stays one token. A wildcard, a space or a control character
// is still refused, as SessionToken refuses them. The auth service reads a BROKER_NATS_SERVICES
// entry's machine id by it, within ServiceMachineID (internal/cipher/config), and Edge holds its
// own machine id to it.
func MachineIDToken(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// ServiceMachineID is the part of the rule for a BROKER_NATS_SERVICES entry's machine id that the
// entry's own form makes, the machine id an entry <kind>/<machine id>/<scope>=<account> names:
// an id MachineIDToken takes, holding neither '/' nor '=', at which the entry's form is split, and
// not "-", which an entry writes for no machine id. bus.CheckListenerMachineID is the other part:
// it refuses an id holding '%' or whose durable is over NATS's limit for a consumer name, which
// this takes. The auth service reads each entry's machine id by both (internal/cipher/config).
// envoy-infra holds by this one the machine id of a clustered hub's listener that connects by a
// service token, which the auth service admits by its entry listener/<machine id>, and by the
// other part through its own core.CheckMachineID.
func ServiceMachineID(id string) bool {
	return MachineIDToken(id) && !strings.ContainsAny(id, "/=") && id != "-"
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
//
// It holds no subject of the Legion task bucket. Its publish deny is every grant's
// (everyGrantDeny), which refuses nothing its publish list admits.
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
		PublishDeny: everyGrantDeny(),
	}
}

// Host is the grant of a host's one NATS user, which its listener and every session on the host
// share: in each direction the listener grant (listenerGrant), then each entry of the session's it
// lacks, and in the subscribe direction the plain notifications.> entry this set names itself. It
// holds no session-consumer call (sessionConsumerCalls), so a listener connecting as a host user
// keeps its own durable alone and can give no session a consumer. A listener whose user no session
// shares takes ListenerHost instead, which holds those calls beside the same notifications.>
// subscribe. The publish direction keeps the listener grant's deny too, joined with the session's
// as the allows are, so no session on a host and no listener connecting as a host user may publish
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// directly on Dispatch's lane, GitHub's or the CI lane. A session on a host can still have the
// server store its bytes under Dispatch's lane or GitHub's, through the answer to a direct get of
// its own key whose reply subject is on that lane, which the notification stream stores and the
// Legion daemon checks no header or message id of; the comment on dispatchLane says what closes
// that gap (W1-A6 of INFRA-3663's lane plan v32).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// directly on Dispatch's lane or GitHub's. A session on a host can still have a message stored
// under either lane: this set keeps the stream's update, and a stream update that adds a subject
// transform stores its publish there. The comment on dispatchLane says which grants hold that
// update and what closes the gap.
=======
// directly on Dispatch's lane or GitHub's. It holds no create or update of the stream, so no
// session on a host can add a subject transform or a Sources entry that stores its publish under
// either lane (TestNoServingUserCanChangeTheNotificationStream). The comment on dispatchLane says
// what route onto a lane such a session still has and what closes it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// That subscribe is this set's own, not one it takes from the session's: SessionPattern holds it
// no longer. It is the reach the sessions sharing a host user already have - one user is one
// grant, so each of them may subscribe to every notification topic but the CI lane. No Envoy
// program reads it: the listener holds no core subscription on notifications.> any more, and a
// start that still sets ENVOY_SUBSCRIBE_ALL_TOPICS is warned about by name and otherwise ignored
// (cmd/listener/main.go's warnIgnoredEnv). Dropping it would rewrite every deployed host user, and
// a hub's users are rendered into the VM's cloud-config, which changes only by replacing the VM, so
// it stays until sessions connect through the auth service and take Session instead.
//
// The subscribe deny names the CI lane (ciLane). Without it, notifications.> would hand every
// session on a host each raw workflow_job body, and a session subscribed to the lane could answer
// the webhook listener's CI publish with a forged acknowledgement that the webhook route reads as
// stored. nats-server admits the subscription to notifications.> and withholds from it each
// message under the deny.
//
// It holds no create or update of any stream (configuresStream), though the listener grant holds
// those of the notification stream and of each of its buckets: either carries a whole
// configuration of its sender's choosing, and the server acts on a subject transform or a
// republish in it with no client, so through either a session on a host could have its publish
// stored under Dispatch's lane or GitHub's, or republished into notifications.ci., where the CI
// events stream stores it. So a listener connecting as a host user owns no stream: under
// ENVOY_LISTENER_ROLE=host its start reads the notification stream (cmd/listener's
// connectListenerBus) and opens only buckets it finds at the deployment's copies, and a listener
// whose user no session shares creates and raises them.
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
		Publish:       slices.DeleteFunc(union(listener.Publish, agent.Publish), configuresStream),
		Subscribe:     union(subscribe, outside),
		PublishDeny:   union(listener.PublishDeny, agent.PublishDeny),
		SubscribeDeny: listener.SubscribeDeny,
	}
}

// configuresStream reports whether entry, a publish entry of this package's grants, is the create
// or the update of a stream, each of which carries the stream's whole configuration.
func configuresStream(entry string) bool {
	return strings.HasPrefix(entry, jsAPI+"STREAM.CREATE.") || strings.HasPrefix(entry, jsAPI+"STREAM.UPDATE.")
}

// Measure is the grant of Envoy's measurement job, which the deployment repository deploys as a
// static user of both hubs (envoy-cluster/hub.go, hubMeasurePublish and hubMeasureSubscribe). It
// reads the account's JetStream state, the listener's lease keys in KV_envoy_listener and the
// session consumers' selection records in KV_envoy_session_consumers, and publishes on its own
// cutover inbox, <inbox prefix>.cutover.>, under which a probe sends a numbered sequence and reads
// it back to count what a restart of the hub's servers loses. It makes, changes and removes no
// stream. Its direct get of the lease keys needs nats-server 2.15.3 or newer: on 2.15.1 a direct
// get of a missing key whose reply subject is $JS.API.STREAM.DELETE.<stream> deletes that stream,
// and 2.15.3 refuses that request. Each selection record names one session's current consumer,
// which the job reads before it reads that consumer's filter (the deployment repository's
// envoy-measure/src/reads/streams.ts, selectionReads). The job reads a record with a stream message
// get, which the stream's leader answers, as bus.KeyValue.GetFromLeader reads a key and as
// consumernames.KVStore reads a record (no direct get, no write), and not with a direct get, which
// a copy behind the leader may answer without a record the listener has just written. A stream
// message get names the stream and not a key, so the grant reads every record of that bucket. The
// grant holds no stream create or update, because a create or an update carries a configuration of
// the caller's choosing: a source or a republish in it would read every stream of the account, and
// a grant that held them would write any KV bucket of the account, since a RePublish whose
// destination is a KV subject (Source envoy-measure.>, Destination $KV.envoy_session_consumers.>)
// is accepted: nats-server checks only that the destination does not loop into the stream itself
// (v2.15.1 stream.go:2479-2514, checkStreamCfgLocked; measured on 2.15.1 and 2.10.29), so its
// publishes would become chosen self-keyed records and the bucket's sentinel. Of this package's
// grants, only the held operator's and Topology() create and update ENVOY_MEASURE: the operator
// makes and raises it (envoy-infra streams update), and the topology service makes and updates it
// as its row of topology's table declares it, while streams are not operator-made
// (internal/topology.Apply; Topology). It subscribes only its own inbox prefixes, never _INBOX.>,
// where the listener's and Dispatch's push consumer deliveries and request replies arrive, so no
// subscription of its own receives another client's replies or deliveries; of the messages other
// clients store, it reads only the lease keys and the records of KV_envoy_session_consumers. Its
// inbox prefixes are two while the job moves under ReplyRoot: legacyMeasureInbox, which the
// deployed job sets today, and MeasureInbox, which it sets once it moves; the cutover inbox is
// under each. The legacy one goes when no measurement job sets it.
//
// Its publish deny is every grant's (everyGrantDeny), then the info of the CI events stream
// (topology.CIEventsStream), which its STREAM.INFO.* would otherwise reach: a stream's info names
// its subjects and, asked with a subject filter, how many events each subject holds, and only the
// provisioning step's, the JetStream reader's, the backup's and the held operator's grants read
// that stream (TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream). It keeps its stream
// names and list, which name the stream and read nothing of it, and its consumer names, list and
// info, which find no consumer on that stream: the job lists the consumers of every stream (the
// deployment repository's envoy-measure/src/reads/streams.ts). It holds no direct get and no
// stored-message get of that stream. The deployed static user carries no such deny; the
// deployment gives it the same deny, or moves the job to the auth service, before the stream
// holds an event.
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
			jsAPI + "DIRECT.GET." + kvStream + bus.ListenerStateBucket + "." + kvSubjects + bus.ListenerStateBucket + ".lease.>",
			jsAPI + "STREAM.MSG.GET." + kvStream + bus.SessionConsumersBucket,
			legacyMeasureInbox + ".cutover.>",
			MeasureInbox + ".cutover.>",
		},
		Subscribe:   []string{legacyMeasureInbox + ".>", MeasureInbox + ".>"},
		PublishDeny: everyGrantDeny(jsAPI + "STREAM.INFO." + topology.CIEventsStream),
	}
}

// JSReadInbox is the JetStream reader's inbox prefix (nats.CustomInboxPrefix), the one subscribe
// of its grant (JSRead), as the deployment repository's static user legion-jsread names it. It is
// outside ReplyRoot: the reader only sends requests, and a request's reply needs no export.
const JSReadInbox = "_INBOX_legion_jsread"

// JSRead is the grant of the JetStream reader, a BROKER_NATS_SERVICES entry of kind jsread: a
// Legion pod that reads the account's JetStream state, which the deployment repository deploys
// today as the static user legion-jsread (its envoy-cluster/hub.go, hubJSReadPublish and
// hubJSReadSubscribe, at 21b66a4a3ae3643b4ac420f41d8560908a0cf773), whose lists this grant copies
// entry for entry. Publish: JetStream's account info, the stream names and
// list, any stream's info, and any stream's consumer names, list and infos. A stream's info names
// its subjects and, asked with a subject filter, how many stored messages each subject holds; a
// consumer's info names its filter and its position. It reads no message: it holds no direct get
// (DIRECT.GET), no stored-message get (STREAM.MSG.GET) and no consumer create, which would deliver
// a stream's messages to a subject of the creator's choosing. It holds no create, update, delete
// or purge of a stream or consumer, and publishes nothing outside the JetStream API. As every
// grant that holds a JetStream API request, it can have the server publish a JetStream answer on
// a reply subject of its choosing; operatorReleased's comment says what that reaches. Subscribe:
// its own inbox prefix alone (JSReadInbox), never _INBOX.>, where other clients' replies arrive.
// Its publish deny is every grant's (everyGrantDeny), which refuses nothing its publish list
// admits, and which the deployed static user does not carry. Its lists are written here and not
// shared with Measure, whose first seven publish entries are the same, so a change to either grant
// changes no other's.
func JSRead() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
		},
		Subscribe:   []string{JSReadInbox + ".>"},
		PublishDeny: everyGrantDeny(),
	}
}

// ProofFrontierInbox is the workload's reply prefix (nats.CustomInboxPrefix).
const ProofFrontierInbox = "_INBOX_proof_frontier"

// ProofFrontier grants consumer info, pull, and acknowledgement on ENVOY_NOTIFICATIONS
// for proof-frontier-dispatch-<PROJECT> only. Projects must be nonempty, sorted, unique
// uppercase keys. The grant subscribes only under ProofFrontierInbox. Use it only on
// the patched NATS hub.
func ProofFrontier(projects []string) (Permissions, error) {
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: proof-frontier requires at least one project key")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the proof-frontier projects %q are no list of project keys: %w", projects, err)
	}

	const durablePrefix = bus.Stream + ".proof-frontier-dispatch-"
	publish := make([]string, 0, 3*len(projects))
	for _, project := range projects {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durablePrefix+project,
			jsAPI+"CONSUMER.MSG.NEXT."+durablePrefix+project,
			jsAck+durablePrefix+project+".>",
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{ProofFrontierInbox + ".>"}}, nil
}

// StepDownInbox is the leader step-down service's inbox prefix (nats.CustomInboxPrefix), the one
// subscribe of its grant (StepDown), as the deployment repository's static user envoy-stepdown
// names it. It is outside ReplyRoot: the client only sends requests, and a request's reply needs
// no export.
const StepDownInbox = "_INBOX_envoy_stepdown"

// StepDown is the grant of the leader step-down service, a BROKER_NATS_SERVICES entry of kind
// stepdown, which the deployment repository deploys today as the static user envoy-stepdown (its
// envoy-cluster/hub.go, hubStepDownPublish and hubStepDownSubscribe, at
// f206b8db55546f2ea0ddc46412486932929b3f96), whose lists this grant copies entry for entry. It
// moves the leadership of the notification stream (bus.Stream) off a server that nears its memory
// kill, by a brief leader election rather than the kernel's kill. Publish: the leader step-down of
// the notification stream and the leader step-down of any of its consumers. It reads nothing: it
// holds no stream info, which it refuses on purpose, so a client sends the step-down request
// alone, as the deployment's hub-stepdown command does, and natscli's nats stream cluster
// step-down, which asks the stream's info first, is refused. It reads no message, calls on no
// other stream, and holds no create, update, delete or purge of a stream or consumer. As every
// grant that holds a JetStream API request, it can have the server publish a JetStream answer on a
// reply subject of its choosing; operatorReleased's comment says what that reaches. Subscribe: its
// own inbox prefix alone (StepDownInbox), never _INBOX.>, where other clients' replies arrive. Its
// publish deny is every grant's (everyGrantDeny), which refuses nothing its publish list admits,
// and which the deployed static user does not carry.
func StepDown() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.LEADER.STEPDOWN." + bus.Stream,
			jsAPI + "CONSUMER.LEADER.STEPDOWN." + bus.Stream + ".>",
		},
		Subscribe:   []string{StepDownInbox + ".>"},
		PublishDeny: everyGrantDeny(),
	}
}

// OSSVFindInbox is the OSS Verify find-index runner's inbox prefix (nats.CustomInboxPrefix), the
// one subscribe of its grant (OSSVFind), as the deployment's runner names it. It is outside
// ReplyRoot: the runner only sends requests, its pulls among them, and a request's reply needs no
// export. It is one subject token with no trailing dot, which nats.go's CustomInboxPrefix refuses,
// and a wildcard matches whole tokens, so its subscribe reaches no other prefix that begins with
// the same characters: OSSVFindConsumersInbox's replies do not reach the runner.
const OSSVFindInbox = "_INBOX_ossv_find"

// OSSVFindConsumersInbox is the inbox prefix (nats.CustomInboxPrefix) of the Job that creates or
// updates the OSS Verify find-index runner's durable, the one subscribe of its grant
// (OSSVFindConsumers), as the deployment's Job names it. It is outside ReplyRoot: the Job only
// sends requests, and a request's reply needs no export. It is one subject token of its own, so
// OSSVFindInbox's subscribe does not reach it, and its own subscribe does not reach OSSVFindInbox.
const OSSVFindConsumersInbox = "_INBOX_ossv_find_consumers"

// OSSVFindDurable is the one durable consumer of the notification stream (bus.Stream) that the
// OSS Verify find-index runner reads: OSSVFindConsumers creates and updates it, and OSSVFind
// reads, pulls and acknowledges it. Both grants name it alone, so a holder of either reaches no
// other consumer of the stream. The deployment's test Jobs hold no NATS credential, so the runner
// has no second durable.
const OSSVFindDurable = "ossv-find-builder"

// OSSVFind is the grant of the OSS Verify find-index runner, a BROKER_NATS_SERVICES entry of kind
// ossv-find, which reads the notifications its one durable of the notification stream
// (OSSVFindDurable) admits and acknowledges each. Publish, in order: the durable's info
// (CONSUMER.INFO), its pull (CONSUMER.MSG.NEXT) and its acknowledgements
// ($JS.ACK.<stream>.<durable>.>). Every other grant that reads consumers of the notification
// stream reaches every consumer of it (Daemon, sessionConsumerCalls), and that stream carries
// Slack, Dispatch and agent traffic; this one names its durable whole, so the runner pulls from
// no other consumer. It holds no consumer create: a create carries any filter subject in its body,
// and a push consumer's deliver subject, so a holder could read every message of the stream; the
// runner cannot change what its durable reads, and OSSVFindConsumers, which the deployment runs
// in a Job of its own, makes it. It holds no stream info either, so a client binds the durable by
// its name alone (nats.go's jetstream Consumer, which reads the consumer's info and not the
// stream's). It holds no stored-message get (STREAM.MSG.GET), no direct get (DIRECT.GET), no
// consumer delete, and publishes nothing outside the JetStream API. As every grant that holds a
// JetStream API request, it can have the server publish a JetStream answer on a reply subject of
// its choosing, a pull's messages among them: nats-server v2.15.1 checks a pull's reply subject
// against no permission (server/consumer.go:4604-4622, processNextMsgReq), and 2.15.4, which the
// clustered hub runs, refuses only one under $JS. (Edge's comment). So, as Daemon's can, a pull's
// notifications sent to a reply subject that a stream captures are stored in that stream, under
// their own subjects (operatorReleased's comment). Subscribe: its own inbox prefix alone
// (OSSVFindInbox), never _INBOX.>, where other clients' replies arrive. Its publish deny is every
// grant's (everyGrantDeny), which refuses nothing its publish list admits.
func OSSVFind() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + "." + OSSVFindDurable,
			jsAck + bus.Stream + "." + OSSVFindDurable + ".>",
		},
		Subscribe:   []string{OSSVFindInbox + ".>"},
		PublishDeny: everyGrantDeny(),
	}
}

// OSSVFindConsumers is the grant of the Job that creates or updates the OSS Verify find-index
// runner's one durable of the notification stream (OSSVFindDurable), a BROKER_NATS_SERVICES entry
// of kind ossv-find-consumers. Publish, in order: the durable's create
// ($JS.API.CONSUMER.CREATE.<stream>.<durable>) and its info (CONSUMER.INFO). The create subject
// carries no filter token: it is the one the JetStream API uses for a durable of more than one
// filter subject, whose filters are in the request's body, and it also updates a durable that
// exists. A create carries any filter subject in its body, and a push consumer's deliver subject
// of the creator's choosing, which nats-server checks against no permission: v2.15.1 only that it
// is literal, valid and no cycle with the stream (server/consumer.go:815-825), and 2.15.4, which
// the clustered hub runs, also refuses one under $JS.API. (Edge's comment). NATS authorizes
// subjects alone, so a holder can read every message of the stream that a filter it names admits,
// as the comments on Operator and JSRead say of a create. While the durable is absent, a holder
// can also create it as a push consumer that hands each notification its filters admit to any
// subscriber of a deliver subject it chooses, and, while a client subscribes that subject, have
// any other stream that captures it store the notification: Edge's comment, "What the lists do
// not hold back", says what such a delivery reaches. An existing pull durable
// cannot become a push one (server/consumer.go:2584), but an update can set its inactive
// threshold (server/consumer.go:2669-2676), after which the server deletes it once no client has
// pulled from it for that long (deleteNotActive), so a holder can bring about the absence it
// needs. The deployment runs this kind only in the Job of its apply, and the runner holds
// OSSVFind, which creates nothing. It names its durable whole, so it creates, updates and reads
// no other consumer of the stream. It holds no pull
// (CONSUMER.MSG.NEXT), no acknowledgement, no consumer delete, no stored-message get
// (STREAM.MSG.GET), no direct get (DIRECT.GET), no stream info, and publishes nothing outside the
// JetStream API. As every grant that holds a JetStream API request, it can have the server publish
// a JetStream answer on a reply subject of its choosing; operatorReleased's comment says what that
// reaches. Subscribe: its own inbox prefix alone (OSSVFindConsumersInbox), never _INBOX.>, where
// other clients' replies arrive. Its publish deny is every grant's (everyGrantDeny), which refuses
// nothing its publish list admits.
func OSSVFindConsumers() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
		},
		Subscribe:   []string{OSSVFindConsumersInbox + ".>"},
		PublishDeny: everyGrantDeny(),
	}
}

// ClickHouseCIDurable is the name ClickHouse's durable pull consumer of the CI stream
// (topology.CIEventsStream) will have. No code of this module creates that durable yet. The name
// stays here until the change that declares the durable as a consumer on the stream's row of
// topology's table, which cannot import this package: that change moves it into topology, and this
// package builds its grants from it there. ClickHouse's grant names the durable already: a grant
// may name a durable that does not exist, and a pull of one draws no message.
const ClickHouseCIDurable = "clickhouse-ci"

// clickHouseDurable is one of ClickHouse's durable pull consumers and the stream it reads.
type clickHouseDurable struct{ stream, durable string }

// clickHouseDurables are ClickHouse's two durable pull consumers: the notification stream's
// (bus.ClickHouseDurable) and the CI stream's (ClickHouseCIDurable).
func clickHouseDurables() []clickHouseDurable {
	return []clickHouseDurable{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, ClickHouseCIDurable}}
}

// ClickHouse is the grant of the event store's NATS reader, Redpanda Connect, admitted by
// ClickHouse's own credential (BROKER_NATS_CLICKHOUSE_ISSUER) into the hub account every other
// client sits in (BROKER_NATS_ACCOUNT): each of its nats_jetstream inputs binds an existing durable
// pull consumer by its name (bind: true) and reads it. Publish, for each of its two durables
// (clickHouseDurables), in order: the durable's info (CONSUMER.INFO), which the input reads when it
// binds, its pull (CONSUMER.MSG.NEXT) and its acknowledgements ($JS.ACK.<stream>.<durable>.>). It
// names each durable whole, so it reads no other consumer of either stream, and holds no consumer
// create: a create carries any filter subject in its body, so a holder could read every message of
// the stream. The listener whose user holds the session consumers' calls creates the notification
// stream's durable at its start (bus.Client.EnsureClickHouseDurable); nothing creates the CI
// stream's yet (ClickHouseCIDurable). It holds no stream info, no stored-message get
// (STREAM.MSG.GET), no direct get (DIRECT.GET), no consumer delete, and publishes nothing outside
// the JetStream API.
//
// Subscribe: every reply inbox (_INBOX.>), since the reader takes no inbox prefix of its own
// (Redpanda Connect's nats_jetstream input sets none on nats.go). In an account other clients
// share, that subscription receives every reply any client gets on nats.go's default prefix, as the
// listener's, Dispatch's and the daemon's already do (ReplyRoot's comment): each message the stream
// keeps, the bucket values those clients read, and an agent's transcript Dispatch replays; none of
// them carries a credential, and the reader stores most of the notifications anyway. A client that
// may publish under _INBOX. (a session's host user, SessionPattern) can put a message on the
// reader's reply subject, which the reader would store as one its durable delivered. As every grant
// that holds a JetStream API request, it can have the server publish a JetStream answer on a reply
// subject of its choosing; operatorReleased's comment says what that reaches. It has no deny list.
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
	return Permissions{Publish: publish, Subscribe: []string{inboxes}}
}

// ConsumerAgeInbox is the inbox prefix (nats.CustomInboxPrefix) of the job that measures the age of
// the oldest message each of ClickHouse's durables has not acknowledged, the one subscribe of its
// grant (ConsumerAge). It sits under ReplyRoot.
const ConsumerAgeInbox = ReplyRoot + "._consumer_age"

// ConsumerAge is the grant of that job, a BROKER_NATS_SERVICES entry of kind consumer-age, which
// reads each of ClickHouse's durables' info for its acknowledgement floor and the stored message
// just past it for its time. Publish, for the notification stream and then the CI stream: the
// info of ClickHouse's durable of it (CONSUMER.INFO) and the stream's stored-message get
// (STREAM.MSG.GET), the two requests the job sends. A stored-message get reads any one message of
// the stream, body included, so a holder can read what the stream keeps one message at a time; it
// can create, change, acknowledge or delete nothing, and pulls from no consumer. As every grant
// that holds a JetStream API request, it can have the server publish a JetStream answer on a reply
// subject of its choosing; operatorReleased's comment says what that reaches. Subscribe: its own
// inbox prefix alone (ConsumerAgeInbox), never _INBOX.>, where other clients' replies arrive. It
// has no deny list.
func ConsumerAge() Permissions {
	var publish []string
	for _, d := range clickHouseDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+d.stream+"."+d.durable,
			jsAPI+"STREAM.MSG.GET."+d.stream,
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{ConsumerAgeInbox + ".>"}}
}

// ConsumerDrillInbox is the drill service's inbox prefix (nats.CustomInboxPrefix) under ReplyRoot.
const ConsumerDrillInbox = ReplyRoot + "._consumer_drill"

// ConsumerDrill is the grant for the consumer-drill service. It can create, update, inspect or
// delete clickhouse-drill on the notification stream and read that stream's info and stored
// messages. It has no direct notification publish, pull or ack subjects, and cannot manage other
// consumers. NATS checks request subjects, not bodies: a stored-message get can read message
// bodies, and the drill can create a push consumer that sends copies to another subscriber
// or to a stream that captures its chosen delivery subject (see Edge). Delete lets it
// recreate that consumer at any time. It can also choose where the server sends an API
// reply (see operatorReleased).
func ConsumerDrill() Permissions {
	const durable = bus.Stream + ".clickhouse-drill"
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + durable,
			jsAPI + "CONSUMER.INFO." + durable,
			jsAPI + "CONSUMER.DELETE." + durable,
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
		},
		Subscribe: []string{ConsumerDrillInbox + ".>"},
	}
}

// CaptureReadInbox is the NATS CLI reply prefix (--inbox-prefix) for CaptureRead.
const CaptureReadInbox = ReplyRoot + "._capture_read"

// CaptureRead lets the NATS CLI read the notification stream's info, its stored messages one
// at a time, and the info of ClickHouse's notification durable. It holds no pulls, acknowledgements
// or writes. Like ConsumerAge, it can choose where the server sends a JetStream reply; the grant
// itself subscribes only to replies under CaptureReadInbox.
func CaptureRead() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable,
		},
		Subscribe: []string{CaptureReadInbox + ".>"},
	}
}

// TopologyInbox is the topology service's inbox prefix (nats.CustomInboxPrefix), the one
// subscribe of its grant (Topology), which envoy-infra topology apply and check connect with. It
// sits under ReplyRoot.
const TopologyInbox = ReplyRoot + "._topology"

// Topology is the grant of the topology service, a BROKER_NATS_SERVICES entry of kind topology:
// the provisioning Job that makes and updates the stores topology declares, and checks
// them (internal/topology.Apply and Check, which envoy-infra topology apply and check run). Its
// lists are built from that table (topology.Declared), so a store reaches the grant only through a
// row of it. Publish, in order: JetStream's account info; then, for each declared store, the info,
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// create and update of its stream by the exact name: KV_<bucket> for key-value and OBJ_<bucket>
// for object stores (topology.Store.Name). After each store, it lists the calls of its declared consumers
// (declaredConsumerCalls). It names no wildcard over a stream or a consumer, and nothing of the
// notification stream.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// create and update of its stream by the stream's exact name, a bucket's stream being KV_<bucket>
// (topology.Store.Name); and, after each store, for each of its declared consumers, the durable's
// info and create by its exact name, and the create with a filter token after the name
// ($JS.API.CONSUMER.CREATE.<stream>.<durable>.>), since nats.go v1.55.0 sends the create of a
// consumer of one filter subject other than > on the subject that ends in that filter subject
// (jsm.go:515-525). It names no wildcard over a stream or a consumer, and nothing of the
// notification stream.
=======
// create and update of its stream by the stream's exact name, a bucket's stream being KV_<bucket>
// and an object store's OBJ_<store> (topology.Store.Name), and the restore of that stream with its
// chunks ($JS.API.STREAM.RESTORE.<stream> and $JS.SNAPSHOT.RESTORE.<stream>.*, the subject
// nats-server names for a restore's chunks); and, after each store, for each of its declared
// consumers, the durable's info and create by its exact name, and the create with a filter token
// after the name ($JS.API.CONSUMER.CREATE.<stream>.<durable>.>), since nats.go v1.55.0 sends the
// create of a consumer of one filter subject other than > on the subject that ends in that filter
// subject (jsm.go:515-525). For each row that declares a consumer source
// (topology.Store.ConsumerSource), after its own consumers, the same three calls of its first
// epoch's consumer on the origin, by that consumer's literal name (sourceFirstEpochCalls): Apply
// makes no other epoch's consumer and reads no other. It names no wildcard over a stream or a
// consumer. The table holds the notification stream and its one declared durable, the catch-up
// service's (topology.CatchupRetirementsDurable), so the grant holds the stream's info, create,
// update and restore, and of its consumers that durable's info and create alone.
// Direct `envoy-infra store restore --as rehearsal` does not use this grant: on a hub without an
// auth service or writer hold it uses the synthetic HELD operator, OperatorInbox and the canonical
// operator client name, `envoy-infra hold <build> selection-ttl`. The separate
// `store new-epoch --as topology` mode still uses the synthetic topology user.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// What its names do not hold back. A stream create or update carries a configuration of the
// caller's choosing, and a source or a republish in it can read any stream of the account (the
// comment on Measure). A consumer create carries one too. The provisioner can create a declared
// durable, including an intake route, as a push consumer with a filter and delivery subject of its
// choosing. The same subject can update a durable (see the OSSVFindConsumers comment).
// Edge's comment explains where such a delivery can reach. The grant does not check request bodies.
// Only the provisioning Job's service account holds the kind. Its token reaches no serving process.
// The grant holds no pull (CONSUMER.MSG.NEXT), no acknowledgement, no delete
// of a stream or a consumer, no stored-message get (STREAM.MSG.GET) and no direct get
// (DIRECT.GET), and publishes nothing outside the JetStream API. As every grant that holds a
// JetStream API request, it can have the server publish a JetStream answer on a reply subject of
// its choosing; operatorReleased's comment says what that reaches. Subscribe: its own inbox prefix
// alone (TopologyInbox), never _INBOX.>, where other clients' replies arrive. It has no deny list.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// What its names do not hold back. A stream create or update carries a configuration of the
// caller's choosing, and a source or a republish in it can read any stream of the account (the
// comment on Measure). A consumer create carries one too, so while a declared durable
// (topology.DispatchCIRevisionsDurable) is absent, a holder can create it as a push consumer that
// delivers each message of its stream that a filter the holder names admits to a subject of its
// choosing, and since the create subject also updates a durable that exists, it can bring that
// absence about as OSSVFindConsumers' comment says; Edge's comment, "What the lists do not hold
// back", says what such a delivery reaches. A NATS grant checks no request's body, so the grant
// keeps that reach, and only the provisioning Job's service account holds the kind: its token
// reaches no serving process. It holds no pull (CONSUMER.MSG.NEXT), no acknowledgement, no delete
// of a stream or a consumer, no stored-message get (STREAM.MSG.GET) and no direct get
// (DIRECT.GET), and publishes nothing outside the JetStream API. As every grant that holds a
// JetStream API request, it can have the server publish a JetStream answer on a reply subject of
// its choosing; operatorReleased's comment says what that reaches. Subscribe: its own inbox prefix
// alone (TopologyInbox), never _INBOX.>, where other clients' replies arrive. It has no deny list.
=======
// That is the grant before the cut, while the hub's streams are not operator-made: the topology
// service makes and changes the stores the table declares and no other. Once they are, the auth
// service answers it, as it answers every client but the operator, through ForCallout (its
// BROKER_NATS_STREAMS_OPERATOR_MADE): the identity keeps JetStream's account info, each declared
// store's info and each declared consumer's calls, and holds no stream create, update or restore
// (the subjects of a restore's chunks stay, and carry nothing without the restore it may no longer
// ask for). The held operator alone then changes a stream
// (TestNoGrantButTheHeldOperatorsChangesAStreamOnceStreamsAreOperatorMade). A static topology user,
// on a hub with no auth service, holds the whole grant.
//
// What its names do not hold back. A stream create, update or restore carries a configuration of
// the caller's choosing, and a source or a republish in it can read any stream of the account (the
// comment on Measure). A consumer create carries one too, so while a declared durable
// (topology.DispatchCIRevisionsDurable, topology.CatchupRetirementsDurable, a consumer source's
// first epoch consumer) is absent, a holder
// can create it as a push consumer that delivers each message of its stream that a filter the
// holder names admits to a subject of its choosing, and since the create subject also updates a
// durable that exists, it can bring that absence about as OSSVFindConsumers' comment says; Edge's
// comment, "What the lists do not hold back", says what such a delivery reaches. A NATS grant
// checks no request's body, so the grant keeps that reach, and only the provisioning Job's service
// account holds the kind: its token reaches no serving process. It holds no pull
// (CONSUMER.MSG.NEXT), no acknowledgement, no delete of a stream or a consumer, no stored-message
// get (STREAM.MSG.GET) and no direct get (DIRECT.GET), and publishes nothing outside the JetStream
// API but a restore's chunks. As every grant that holds a JetStream API request, it can have the
// server publish a JetStream answer on a reply subject of its choosing; operatorReleased's comment
// says what that reaches. Subscribe: its own inbox prefix alone (TopologyInbox), never _INBOX.>,
// where other clients' replies arrive. Its publish deny is every grant's (everyGrantDeny), which
// refuses nothing its publish list admits.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func Topology() Permissions {
	return Permissions{Publish: TopologyPublish(topology.Declared()), Subscribe: []string{TopologyInbox + ".>"}, PublishDeny: everyGrantDeny()}
}

// TopologyPublish is Topology's publish list built from stores in place of topology.Declared():
// Topology passes the table, and a test passes its own rows beside it.
func TopologyPublish(stores []topology.Store) []string {
	publish := []string{jsAPI + "INFO"}
	for _, store := range stores {
		stream := store.Name()
		publish = append(publish,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		publish = append(publish, declaredConsumerCalls(store)...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		for _, consumer := range store.Consumers {
			durable := stream + "." + consumer.Config.Durable
			publish = append(publish,
				jsAPI+"CONSUMER.INFO."+durable,
				jsAPI+"CONSUMER.CREATE."+durable,
				jsAPI+"CONSUMER.CREATE."+durable+".>",
			)
		}
=======
		for _, consumer := range store.Consumers {
			publish = append(publish, durableCalls(stream, consumer.Config.Durable)...)
		}
		publish = append(publish, sourceFirstEpochCalls(store)...)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	return publish
}

// durableCalls are the info and the creates of the durable on stream by its exact name: the
// create with no filter token and the one with a filter token after the name, as nats.go v1.55.0
// sends a create of one filter subject other than > (jsm.go:515-525).
func durableCalls(stream, durable string) []string {
	return []string{
		jsAPI + "CONSUMER.INFO." + stream + "." + durable,
		jsAPI + "CONSUMER.CREATE." + stream + "." + durable,
		jsAPI + "CONSUMER.CREATE." + stream + "." + durable + ".>",
	}
}

// sourceFirstEpochCalls are, for a row that declares a consumer source, the calls of its first
// epoch's consumer on the origin, by that consumer's literal name (durableCalls,
// topology.ConsumerSource.ConsumerName of epoch 1), and none for a row that declares none: Apply
// makes the first epoch's consumer at sequence 1 where the row's stream holds no source and reads
// it where the source names it, and no other epoch's. A later epoch's consumer the held operator
// makes and reads (sourceHeldCalls).
func sourceFirstEpochCalls(store topology.Store) []string {
	if store.ConsumerSource == nil {
		return nil
	}
	return durableCalls(store.ConsumerSource.Origin, store.ConsumerSource.ConsumerName(1))
}

// BackupInbox is the backup service's inbox prefix (nats.CustomInboxPrefix), the one subscribe of
// its grant (Backup), which envoy-infra store backup connects with. It sits under ReplyRoot.
const BackupInbox = ReplyRoot + "._backup"

// Backup is the grant of the backup service, a BROKER_NATS_SERVICES entry of kind backup: the
// scheduled Job that snapshots every store the table marks for backup (envoy-infra store backup,
// topology.Store.BackedUp) and writes each archive to Cloud Storage. Its lists are built from that
// table, so a store reaches the grant only through a row marked for backup. Publish, in order:
// JetStream's account info; then, for each row marked for backup, by its stream's exact name
// (topology.Store.Name), the stream's info, its snapshot, and the flow-control answers a snapshot's
// chunks ask for ($JS.SNAPSHOT.ACK.<stream>.>, the reply nats-server puts on each chunk). It holds
// no create, update, delete, purge or restore of any stream, no consumer call, no stored-message
// get (STREAM.MSG.GET), no direct get (DIRECT.GET) and no key write, and publishes nothing outside
// those subjects, so it changes no stream and reads no message but through a snapshot of a row
// marked for backup.
//
// What its names do not hold back. A snapshot sends every chunk of the stream to the deliver
// subject its request names, which nats-server checks for its syntax alone (jetstream_api.go,
// jsStreamSnapshotRequest), so a holder can have a backed-up stream's whole content published on a
// subject of its choosing, as operatorReleased's comment says of the held operator's snapshots:
// only the backup Job's service account holds the kind, and its token reaches no serving process.
// As every grant that holds a JetStream API request, it can have the server publish a JetStream
// answer on a reply subject of its choosing; operatorReleased's comment says what that reaches.
// Subscribe: its own inbox prefix alone (BackupInbox), never _INBOX.>, where other clients'
// replies arrive. Its publish deny is every grant's (everyGrantDeny), which refuses nothing its
// publish list admits.
func Backup() Permissions {
	publish := []string{jsAPI + "INFO"}
	for _, store := range topology.Declared() {
		if !store.BackedUp {
			continue
		}
		stream := store.Name()
		publish = append(publish,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{BackupInbox + ".>"}, PublishDeny: everyGrantDeny()}
}

// declaredConsumerCalls are the calls that read and make each consumer store declares, by its
// exact name: the durable's info and create, and the create with a filter token after the name
// ($JS.API.CONSUMER.CREATE.<stream>.<durable>.>), since nats.go v1.55.0 sends the create of a
// consumer of one filter subject other than > on the subject that ends in that filter subject
// (jsm.go:515-525). Topology and the webhook listener's grants (webhookListener) take them.
func declaredConsumerCalls(store topology.Store) []string {
	var calls []string
	for _, consumer := range store.Consumers {
		durable := store.Name() + "." + consumer.Config.Durable
		calls = append(calls,
			jsAPI+"CONSUMER.INFO."+durable,
			jsAPI+"CONSUMER.CREATE."+durable,
			jsAPI+"CONSUMER.CREATE."+durable+".>",
		)
	}
	return calls
}

// ReplyRoot is the subject token Envoy's reply prefixes move under, so that a render that moves
// JetStream into an account of its own exports one reply root to the clients' account rather than
// a prefix for each client: a push or ordered consumer's deliveries and a stream's republish are
// published inside JetStream's account and reach a client only through a subject that account
// exports. A request's reply needs no export, since it comes back through the service import's
// response mapping. The operator's prefix (OperatorInbox) and the measurement job's moved one
// (MeasureInbox) are under it. The listener, Dispatch and the Legion daemon still use nats.go's
// _INBOX. (Listener, ListenerHost, Host, Dispatch and Daemon subscribe _INBOX.>), and the edge
// listener its own machine's prefix, _INBOX_envoy_edge_<machine id> (EdgeInboxPrefix), the
// machine id in the listener's spelling (bus.ListenerSpelling): a dotted id is one token, each dot
// as %2E. Until each moves under the root, such a render exports those prefixes as well: _INBOX.>
// once, and EdgeInboxPrefix's prefix and .> once per edge machine, so
// _INBOX_envoy_edge_host%2Eexample.> for the machine host.example. That prefix shares the root's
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// streamConfigurationCalls are the JetStream API calls that make a stream, change its
// configuration or remove it: a create, an update, a delete, and a restore, which makes the stream
// a snapshot carries with that snapshot's configuration.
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
// nats-server applies after the allow list. internal/cipher/natscallout answers every connection
// but the operator's through it once the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is true, and
// infra/core renders every static user beside a callout through it once the hub's
// streamsOperatorMade input is true (core.Authorization.StreamsOperatorMade), so no client but the
// operator can make, change or remove a stream: a create or an update carries a configuration of
// the caller's choosing, and a source or a republish in it reads every stream of the account, since
// nats-server checks a republish destination only against the stream's own subjects. Every stream
// is made at deploy time by the operator instead (envoy-infra streams), and a start beside the auth
// service reads its streams and makes none (bus.StreamsOperatorMadeEnvVar).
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

// streamConfigurationCallTokens are streamConfigurationCalls split into their tokens, in the same
// order, once for every ForCallout: the auth service answers every connection but the operator's
// through it while its BROKER_NATS_STREAMS_OPERATOR_MADE is true, so each entry of a grant is split
// once and weighed against these.
var streamConfigurationCallTokens = func() [][]string {
	tokens := make([][]string, len(streamConfigurationCalls))
	for index, call := range streamConfigurationCalls {
		tokens[index] = strings.Split(call, ".")
	}
	return tokens
}()

=======
// streamConfigurationCalls are the JetStream API calls that make a stream, change its
// configuration or remove it: a create, an update, a delete, and a restore, which makes the stream
// a snapshot carries with that snapshot's configuration.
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
// nats-server applies after the allow list. internal/cipher/natscallout answers every connection
// but the operator's through it once the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is true, and
// infra/core renders every static user beside a callout through it once the hub's
// streamsOperatorMade input is true (core.Authorization.StreamsOperatorMade), so no client but the
// operator can make, change or remove a stream: a create or an update carries a configuration of
// the caller's choosing, and a source or a republish in it reads every stream of the account, since
// nats-server checks a republish destination only against the stream's own subjects. Every stream
// is made at deploy time by the operator instead (envoy-infra streams), and a start beside the auth
// service reads its streams and makes none (bus.StreamsOperatorMadeEnvVar).
//
// Of the grants it answers, only Topology holds one of the calls: it loses the creates, updates
// and restores of the declared stores and keeps their infos and its declared consumers' calls.
// Every other grant of this package but the operator's, a bucket's writer (KVWrite) and the
// listener's grant among them, holds none of the calls, so it answers each as it is. No grant of
// this package holds a wildcard that reaches one of the calls, so none of them is answered with a
// deny. A hub that runs no auth service, or one beside an auth service whose streamsOperatorMade
// input is unset, renders the static sets whole, and a static topology user there makes and
// changes the declared stores; an auth service whose BROKER_NATS_STREAMS_OPERATOR_MADE is false
// answers each grant whole too.
func ForCallout(p Permissions) Permissions {
	var publish []string
	if p.Publish != nil {
		publish = make([]string, 0, len(p.Publish))
	}
	deny := slices.Clone(p.PublishDeny)
	for _, entry := range p.Publish {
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

// streamConfigurationCallTokens are streamConfigurationCalls split into their tokens, in the same
// order, once for every ForCallout: the auth service answers every connection but the operator's
// through it while its BROKER_NATS_STREAMS_OPERATOR_MADE is true, so each entry of a grant is split
// once and weighed against these.
var streamConfigurationCallTokens = func() [][]string {
	tokens := make([][]string, len(streamConfigurationCalls))
	for index, call := range streamConfigurationCalls {
		tokens[index] = strings.Split(call, ".")
	}
	return tokens
}()

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// OperatorPhase is the phase of the hold row in the broker's Postgres (public.nats_hold), which
// decides the operator's grant (Operator). The row holds one of the three phases below, and the
// auth service answers the operator with OperatorPhaseReleased's grant whenever it cannot read the
// row, so an unknown phase never widens the grant. The writer hold's commands (envoy-infra hold)
// use this type for the row's phase, since the infra module cannot be imported here.
type OperatorPhase string

// The hold row's three phases: no hold, a hold being prepared while every client is still
// admitted, and a hold set, under which every client but the operator is refused.
const (
	OperatorPhaseReleased OperatorPhase = "released"
	OperatorPhasePrepare  OperatorPhase = "prepare"
	OperatorPhaseHeld     OperatorPhase = "held"
)

// OperatorInbox is the inbox prefix of every operator connection (nats.CustomInboxPrefix), the
// one subscribe of every phase's grant, so the operator reads no other client's replies. It sits
// under ReplyRoot.
const OperatorInbox = ReplyRoot + "._operator"

// HoldBarrierStream is the hold's barrier stream, which the held operator creates, lists until it
// is present, and deletes: a stream rather than a consumer of the notification stream, because at
// a full consumer cap an unnamed consumer's create is refused. Its name is literal, so the held
// grant names it exactly; envoy-infra's streams census and its hold take it from here.
const HoldBarrierStream = "ENVOY_HOLD_BARRIER"

// measureStream is the measurement job's stream, the one stream no client depends on, which the
// operator creates only inside a hold (envoy-infra streams update): a create carries a
// configuration of the caller's choosing, whose republish or source can write any subject.
const measureStream = topology.MeasureStream

// copiedBuckets are the buckets envoy-infra buckets copies: their infos are read outside a hold,
// and their streams are snapshotted, made, changed, removed and restored only inside one, since a
// snapshot delivers its chunks to a subject its requester chooses.
func copiedBuckets() []string {
	return []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.CIStateBucket}
}

// otherProtectedBuckets are the protected buckets that are neither copied buckets nor the session
// consumers' records. The prepare operator reads their infos, and the held operator makes, changes
// and restores them.
func otherProtectedBuckets() []string {
	return []string{kvStream + bus.LegionAgentBucket, kvStream + bus.DPoPProofBucket, kvStream + bus.WebhookRedeliveryBucket}
}

// otherDeclaredStreams are the protected streams that are not copied buckets and not the session
// consumers' records: the notification stream and the other protected buckets. The held operator
// makes, changes and restores them.
func otherDeclaredStreams() []string {
	return append([]string{bus.Stream}, otherProtectedBuckets()...)
}

// operatorReleased is the operator's publish list outside a hold: JetStream's account info; the
// infos of the notification stream, the session consumers' records and each copied bucket;
// consumer-names status's reads, the records read message by message with STREAM.MSG.GET and the
// notification stream's consumer names and infos; and the info of ENVOY_MEASURE. It names no
// subject that writes. Its one backup is that walk of the session consumers' records
// (internal/bus/kvrecords): a records-only copy, each message's sequence, subject, headers, time
// and data, which a restore writes again, so it cannot reproduce the stream's last_seq. A snapshot
// (STREAM.SNAPSHOT) and a stream create are held's: nats-server checks a snapshot's deliver subject
// for its syntax alone (jetstream_api.go, jsStreamSnapshotRequest) and sends every chunk to it from
// the stream's own sender, and a create carries a republish or a source of the caller's choosing,
// so either writes any subject, a protected bucket's key among them.
//
// Naming no write subject does not keep the grant from writing. The boundary is one bus, a grant
// per connection, and every client in $G: any grant that holds a JetStream API request can have the
// server store a JetStream answer on any subject a stream in $G captures, the subject it names as
// the request's reply. The principals that can choose the stored bytes, by writing a KV key and
// then DIRECT.GETting it with that reply, are the writers of a bucket by design (today Listener,
// ListenerHost, Dispatch, and Host, which retires), through a key of a bucket they write. Measure
// can copy a listener lease message, with its headers, onto any captured subject, and Daemon can
// have a notification it may pull stored, under the notification's own subject, in any stream that
// captures the pull's reply subject. OSSVFind can the same with a notification its durable admits
// (OSSVFind's comment), and ClickHouse with a notification or CI event either of its durables
// admits, its grant having OSSVFind's shape (ClickHouse's comment). OSSVFindConsumers, while its
// durable is absent, can create it as a push
// consumer that hands each notification the durable's filters admit to a deliver subject it
// chooses (OSSVFindConsumers' comment; Edge's comment, "What the lists do not hold back", says
// which deliver subjects each nats-server version takes and what such a delivery reaches).
// ConsumerDrill can delete and recreate its own notification durable as a push consumer
// at any time. Edge holds no DIRECT.GET of the buckets it writes, but can publish a notification
// and have it stored elsewhere through its pull of any consumer, as Daemon can, and hand a record
// or a notification on through a push consumer it creates (Edge's comment). A push consumer delivers
// only while some client subscribes its deliver subject (Operator's comment). Topology can set
// a republish or source on the streams it creates or updates (Topology's comment).
// This released operator grant can store only a server JSON document; Operator(held) writes
// keys by design. Session grants hold no $JS.API. publish. So no record the hold trusts for
// completion is in NATS (the broker's cutover record in Postgres decides), and
// every reader of a bucket value decodes strictly and fails closed on a value that is not an exact
// record of its key's kind.
func operatorReleased() []string {
	publish := []string{
		jsAPI + "INFO",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.INFO." + kvStream + bus.SessionConsumersBucket,
	}
	for _, bucket := range copiedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+kvStream+bucket)
	}
	return append(publish,
		jsAPI+"STREAM.MSG.GET."+kvStream+bus.SessionConsumersBucket,
		jsAPI+"CONSUMER.NAMES."+bus.Stream,
		jsAPI+"CONSUMER.INFO."+bus.Stream+".*",
		jsAPI+"STREAM.INFO."+measureStream,
	)
}

// operatorPrepare is released's list, then the consumer update the hold's threshold raise sends on
// the notification stream, the infos of every other protected bucket, which the hold's preflight
// reads before the row turns held, and the infos of the revisions stream and the listener state
// bucket (topology.CIRevisionsStream, topology.ListenerStateBucket), by exact name. It holds no
// stream create or update. nats-server has one subject for a consumer's create and its update, so
// this admits a named consumer's create too: consumer-names prepare sends only updates, which the
// server refuses for a consumer that does not exist, and the hold's approval states the residual.
func operatorPrepare() []string {
	publish := append(operatorReleased(), jsAPI+"CONSUMER.CREATE."+bus.Stream+".*")
	for _, stream := range otherProtectedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream)
	}
	return append(publish, jsAPI+"STREAM.INFO."+topology.CIRevisionsStream, jsAPI+"STREAM.INFO."+kvStream+topology.ListenerStateBucket)
}

// declaredStoreCalls are the info, create and update of every store of stores, the table's rows
// (topology.Declared()), by its exact backing stream (topology.Store.Name: a stream's name,
// KV_<bucket> for a bucket, and OBJ_<store> for an object store, topology.ObjectStoreStream), in
// the table's order. None is a wildcard: a create or an update carries a configuration of the
// caller's choosing.
func declaredStoreCalls(stores []topology.Store) []string {
	var calls []string
	for _, store := range stores {
		stream := store.Name()
		calls = append(calls, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.CREATE."+stream, jsAPI+"STREAM.UPDATE."+stream)
	}
	return calls
}

// backedUpRecoveryCalls are, for every row of stores, the table's rows, that is marked for backup
// (topology.Store.BackedUp), by its exact backing stream and in the table's order, the calls a
// recovery of that row from an archive the backup took sends (envoy-infra store restore): the
// stream's snapshot with the flow-control answers its chunks ask for
// ($JS.SNAPSHOT.ACK.<stream>.>), which the recovery takes of the stream it restored to compare it
// with the archive, and the restore with the restore's chunks ($JS.SNAPSHOT.RESTORE.<stream>.*).
// nats-server puts $JS.SNAPSHOT.ACK.<stream>.<id>.<length>.<index> on each chunk of a snapshot
// (jetstream_api.go), so the acknowledgement's entry ends in >: one that ends in * reaches no
// chunk's answer. None names a wildcard stream, since a snapshot's requester chooses where its
// chunks go.
func backedUpRecoveryCalls(stores []topology.Store) []string {
	var calls []string
	for _, store := range stores {
		if store.BackedUp {
			stream := store.Name()
			calls = append(calls,
				jsAPI+"STREAM.SNAPSHOT."+stream,
				"$JS.SNAPSHOT.ACK."+stream+".>",
				jsAPI+"STREAM.RESTORE."+stream,
				"$JS.SNAPSHOT.RESTORE."+stream+".*",
			)
		}
	}
	return calls
}

// sourceHeldCalls are, for each row of stores that declares a consumer source, the legacy durable
// create and the info of the origin's consumers. Each origin bucket marked HeldSourceRestore adds
// exactly four payload entries, only when ValidateSources accepts stores:
//
//	$JS.API.STREAM.MSG.GET.<origin stream>
//	$JS.API.STREAM.MSG.GET.<destination stream>
//	$KV.<origin bucket>.h.*.*
//	$KV.<origin bucket>.h.sync
//
// Invalid declarations grant none of those payload reads or publishes. No other consumer create
// form or stream gains a consumer call. NATS matches * only as a whole token, and a consumer's name
// holds no dot, so no entry can narrow the name to the source's consumer prefix: each admits any
// durable name on the origin stream, delivering where its configuration says. The writer hold's
// census refuses a push consumer that delivers onto a protected subject, and the streams census
// removes every consumer of the origin that is no epoch's consumer of a declared source and
// matches no declared shape.
func sourceHeldCalls(stores []topology.Store) []string {
	var calls []string
	marked := false
	for i := range stores {
		store := &stores[i]
		marked = marked || store.HeldSourceRestore
		if store.ConsumerSource == nil {
			continue
		}
		origin := store.ConsumerSource.Origin
		calls = append(calls, jsAPI+"CONSUMER.DURABLE.CREATE."+origin+".*", jsAPI+"CONSUMER.INFO."+origin+".*")
	}
	if !marked || topology.ValidateSources(stores) != nil {
		return calls
	}
	for i := range stores {
		origin := &stores[i]
		if !origin.HeldSourceRestore {
			continue
		}
		for j := range stores {
			destination := &stores[j]
			if source := destination.ConsumerSource; source != nil && source.Origin == origin.Name() {
				calls = append(calls,
					jsAPI+"STREAM.MSG.GET."+origin.Name(), jsAPI+"STREAM.MSG.GET."+destination.Name(),
					kvSubjects+origin.Bucket.Bucket+".h.*.*", kvSubjects+origin.Bucket.Bucket+".h.sync",
				)
			}
		}
	}
	return calls
}

// operatorHeld is prepare's list, then the writes the hold makes while every other client is
// refused: the barrier stream's create and delete; the stream and consumer lists the writer census
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// reads; the retired consumer names' delete; the create of ENVOY_MEASURE (envoy-infra streams
// update); the session consumers' records, their bucket's create, snapshot and restore; each copied
// bucket's create, update, delete, snapshot and restore with its chunks, and its per-bucket barrier
// key; envoy-infra streams update's creates and updates of every protected stream; the census's
// removals of every undeclared stream and consumer; and the snapshot and restore of every other
// protected stream. Every snapshot is here, since its requester chooses where its chunks go.
func operatorHeld() []string {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// reads; the retired consumer names' delete; the create of ENVOY_MEASURE (envoy-infra streams
// update); the info, create and update of the Legion task bucket (legiontasks.Bucket), a declared
// stream that envoy-infra streams update makes and raises and the hold does not protect; the
// session consumers' records, their bucket's create, snapshot and restore; each copied bucket's
// create, update, delete, snapshot and restore with its chunks, its barrier key and the read of
// that key back (STREAM.MSG.GET, which writes nothing and reads no more than its snapshot does);
// the purge of the session consumers' bucket and of each copied bucket, which hold release and
// hold abort send, filtered to the barrier key, to remove that key before the row leaves held (a
// purge removes records alone, and held already holds the delete of every stream);
// envoy-infra streams update's creates and updates of every protected stream; the census's
// removals of every undeclared stream and consumer; and the snapshot and restore of every other
// protected stream. Every snapshot is here, since its requester chooses where its chunks go.
func operatorHeld() []string {
=======
// reads; the retired consumer names' delete; the session consumers' records, their bucket's
// create, snapshot and restore; each copied bucket's create, update, delete, snapshot and restore
// with its chunks, its barrier key and the read of that key back (STREAM.MSG.GET, which writes
// nothing and reads no more than its snapshot does); the purge of the session consumers' bucket
// and of each copied bucket, which hold release and hold abort send, filtered to the barrier key,
// to remove that key before the row leaves held (a purge removes records alone, and held already
// holds the delete of every stream); envoy-infra streams update's creates and updates of every
// protected stream; the info, create and update of every store of stores, the table's rows, by
// exact name, each call an earlier entry does not hold already (declaredStoreCalls, in the table's
// order); the census's removals of every undeclared stream and consumer; the snapshot and restore
// of every other protected stream; the snapshot with its chunks' acknowledgements and the restore
// with its chunks of every row the table marks for backup, each call an earlier entry does not
// hold already (backedUpRecoveryCalls), the CI events stream's (topology.CIEventsStream) among
// them, whose snapshot a store restore takes to check the stream it restored; the durable create
// and the info of the origin's consumers of each declared consumer source; and the exact payload
// reads and head/sync publishes of marked origin pairs (sourceHeldCalls). Every snapshot is here,
// since its requester chooses where its chunks go. The stores of internal/bus's lists are named
// here by their internal/bus names for their snapshot, restore and delete calls, which the table
// does not give.
func operatorHeld(stores []topology.Store) []string {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	publish := append(operatorPrepare(),
		jsAPI+"STREAM.CREATE."+HoldBarrierStream,
		jsAPI+"STREAM.DELETE."+HoldBarrierStream,
		jsAPI+"STREAM.LIST",
		jsAPI+"STREAM.NAMES",
		jsAPI+"CONSUMER.LIST.*",
		jsAPI+"CONSUMER.DELETE."+bus.Stream+".*",
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		jsAPI+"STREAM.CREATE."+measureStream,
		kvSubjects+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.CREATE."+kvStream+consumernames.SessionBucket,
		jsAPI+"STREAM.SNAPSHOT."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.ACK."+kvStream+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.RESTORE."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.RESTORE."+kvStream+consumernames.SessionBucket+".*",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		jsAPI+"STREAM.CREATE."+MeasureStream,
		jsAPI+"STREAM.INFO."+kvStream+legiontasks.Bucket,
		jsAPI+"STREAM.CREATE."+kvStream+legiontasks.Bucket,
		kvSubjects+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.CREATE."+kvStream+consumernames.SessionBucket,
		jsAPI+"STREAM.SNAPSHOT."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.ACK."+kvStream+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.RESTORE."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.RESTORE."+kvStream+consumernames.SessionBucket+".*",
		jsAPI+"STREAM.PURGE."+kvStream+consumernames.SessionBucket,
=======
		kvSubjects+bus.SessionConsumersBucket+".>",
		jsAPI+"STREAM.CREATE."+kvStream+bus.SessionConsumersBucket,
		jsAPI+"STREAM.SNAPSHOT."+kvStream+bus.SessionConsumersBucket,
		"$JS.SNAPSHOT.ACK."+kvStream+bus.SessionConsumersBucket+".>",
		jsAPI+"STREAM.RESTORE."+kvStream+bus.SessionConsumersBucket,
		"$JS.SNAPSHOT.RESTORE."+kvStream+bus.SessionConsumersBucket+".*",
		jsAPI+"STREAM.PURGE."+kvStream+bus.SessionConsumersBucket,
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// ENVOY_MEASURE's and the Legion task bucket's updates, which envoy-infra streams update sends
	// to raise their copies: no grant outside a hold holds a stream update, whose republish could
	// write any subject.
	publish = append(publish, jsAPI+"STREAM.UPDATE."+MeasureStream, jsAPI+"STREAM.UPDATE."+kvStream+legiontasks.Bucket)
=======
	// Every declared store's info, create and update by exact name: no grant outside a hold holds a
	// stream create or update, whose republish could write any subject.
	publish = union(publish, declaredStoreCalls(stores))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	publish = append(publish, jsAPI+"STREAM.DELETE.*", jsAPI+"CONSUMER.DELETE.*.*")
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
	}
	return union(union(publish, backedUpRecoveryCalls(stores)), sourceHeldCalls(stores))
}

// Operator is the grant of the deployment's one operator identity (the BROKER_NATS_SERVICES entry
// of kind operator), one function of the hold row's phase: OperatorPhaseReleased's outside a hold,
// OperatorPhasePrepare's while a hold is prepared, and OperatorPhaseHeld's, the full list, while a
// hold is set. Each phase's list holds the one before it. A phase outside the three is answered
// with released's, the least. Every phase subscribes the operator's own inbox prefix
// (OperatorInbox) alone, and names only $JS. and OperatorInbox subjects, the session
// consumers' records' $KV. keys and the copied buckets' $KV. barrier keys, so NamesSystemSubject
// is false for each. The server installs a connection's permissions at its authorization, so a
// process that changes the phase reconnects to be given the new phase's grant.
//
// Every phase's publish deny is every grant's (everyGrantDeny): the delete of the catch-up
// service's durable, which held's census removals ($JS.API.CONSUMER.DELETE.*.*) would otherwise
// reach, so the operator keeps that durable in every phase as every other identity does, and a
// census that finds it in another shape than its row's fails at its delete rather than remove it.
//
// Two residuals of prepare's consumer create on the notification stream, which held keeps. A push
// consumer whose deliver subject is a protected bucket's key subject stores a foreign message in
// that bucket's stream only while some client holds a subscription on exactly that subject: the
// server activates a push consumer only on such a subscription (nats-server v2.15.1
// server/sublist.go:186-193), and delivers its messages under their own subjects to every matching
// subscriber, the bucket's stream among them (server/stream.go:8620-8621). No
// grant here subscribes a $KV. subject (TestNoGrantSubscribesAKeySubject); a hub's static admin
// user with > would, which is the admin's trust. And the prepare operator can read every
// notification through a push consumer delivering to its own inbox, which held already allows the
// same identity by a snapshot.
func Operator(phase OperatorPhase) Permissions {
	// Only the held phase reads the table (OperatorPublish), so the others build none.
	var stores []topology.Store
	if phase == OperatorPhaseHeld {
		stores = topology.Declared()
	}
	return Permissions{Publish: OperatorPublish(phase, stores), Subscribe: []string{OperatorInbox + ".>"}, PublishDeny: everyGrantDeny()}
}

// OperatorPublish is the publish list of Operator(phase) built from stores in place of
// topology.Declared(): Operator passes the table, and a test passes its own rows beside it. Only
// the held phase reads stores; released and prepare name their streams by internal/bus's names.
func OperatorPublish(phase OperatorPhase, stores []topology.Store) []string {
	switch phase {
	case OperatorPhasePrepare:
		return operatorPrepare()
	case OperatorPhaseHeld:
		return operatorHeld(stores)
	default:
		return operatorReleased()
	}
}

// holdProbeSubject is the hold probe's one subject, which nothing else uses.
const holdProbeSubject = "_ENVOY_HOLD_PROBE.none"

// HoldProbe is the grant of the writer hold's probe (the BROKER_NATS_SERVICES entry of kind probe):
// publish and subscribe of one subject nothing else uses. The probe only shows whether the hub
// admits a connection; both directions are non-empty because the auth service refuses an empty
// direction as open (OpenDirection). Its publish deny is every grant's (everyGrantDeny), which
// refuses nothing its publish list admits.
func HoldProbe() Permissions {
	return Permissions{Publish: []string{holdProbeSubject}, Subscribe: []string{holdProbeSubject}, PublishDeny: everyGrantDeny()}
}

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
