package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// The three lanes of notifications.> that only their own publishers publish. listenerGrant's
// publish deny names all three. The grant of a lane's own publisher takes that lane off its deny
// (publishing), and Dispatch's grant keeps GitHub's lane and the CI lane open too (Dispatch's
// comment says why):
//   - Dispatch's lane: Dispatch's user (Dispatch). envoy-dispatch's outbox publishes every issue,
//     document and project event there. The Legion daemon trusts an event there as Dispatch's.
//   - GitHub's lane: the user of the listener that receives GitHub's webhook (WebhookListener,
//     WebhookListenerHost). That listener's webhook route and its CI summary loop publish every
//     GitHub event. The Legion daemon applies a merge and a deciding review from an event there.
//     Dispatch's user publishes there too: its CI repair messages, on each repository's repair
//     subject (contracts.GithubCIRepairSubject).
//   - The CI lane (contracts.CITopicPrefix): the webhook listener's user. That listener's webhook
//     route publishes each workflow_job and workflow_run delivery there, and the CI events stream
//     (topology.CIEventsStream) stores it.
//
// No other program publishes any of the three. A listener without GitHub's webhook publishes
// neither GitHub's lane nor the CI lane, and the webhook listener's redelivery sweep asks GitHub to
// send a missed delivery again rather than publish it itself. So the deny refuses a direct publish
// on each lane by a session on a host. A caller of a listener's /v1/messages/publish publishes
// with the listener's user, so the deny covers that caller too, except on the listener whose user
// publishes that lane: the one beside envoy-dispatch, which shares Dispatch's user, and the
// webhook listener. No grant can refuse that caller there, so the publish route refuses a topic
// under each lane by name on every listener, and publishes nothing (cmd/listener/api.go,
// publisherLanes).
// The deny is in PublishDeny, so a hub's static user (packages/envoy/infra/core renders it) and a
// connection the auth service admits (internal/cipher/natscallout encodes it) both carry it.
//
// The deny alone does not stop a user that may create or update a stream from putting a message on
// a lane. Either call carries the stream's whole configuration, and the server acts on it with no
// client, so no publish permission refuses what follows: a subject transform, or a Sources entry
// with transforms, stores a publish the deny allows under Dispatch's lane or GitHub's, where the
// Legion daemon trusts it, and a republish whose destination is under notifications.ci. has the CI
// events stream (topology.CIEventsStream) store what the stream stores. listenerGrant allows the
// create and the update of the notification stream and of each of its buckets, since a listener
// owns the notification stream and raises the buckets it opens (cmd/listener's
// connectListenerBus, bus.ConnectOwningStream, bus.EnsureKeyValue). Listener, ListenerHost,
// WebhookListener, WebhookListenerHost and Dispatch keep them, and no session shares their users:
// the webhook listener's user and Dispatch's may publish on the CI lane anyway, and a listener's
// own user, which can still republish onto it, is held by that listener alone. Edge takes them off,
// and so does Host (configuresStream), the grant of the user a host's listener and every session on
// the host share, so that listener owns no stream. SessionPattern and Session hold no stream call.
// So no session can configure a stream, whether it connects as a host's shared user, as a hub's
// shared session user or through the auth service.
//
// A session on a host can still have the server store its bytes under Dispatch's lane or GitHub's,
// with no stream call: the answer to a JetStream request of its own, a direct get of its own key,
// with its reply subject on that lane, which the notification stream captures and stores (route 3
// of the CI lane's plan), and the Legion daemon applies no header or message-id check to it. That
// gap stays open until every reader of the notification stream on those lanes applies the CI
// lane's reader rules (2) to (4) through one shared rule (W1-A6 of INFRA-3663's lane plan v32).
const (
	dispatchLane = bus.DispatchTopicPrefix + ">"
	githubLane   = contracts.GithubTopicPrefix + ">"
	ciLane       = contracts.CITopicPrefix + ">"
)

// WebhookListener is the grant of the listener that receives GitHub's webhook (its ENVOY_WEBHOOKS
// names github), as machine machineID: Listener as webhookListener changes it for the stores
// topology declares. That listener's webhook route and CI summary loop publish every GitHub event,
// and its webhook route each workflow_job and workflow_run delivery on the CI lane; no other
// listener may. Its redelivery sweep keeps its records in the webhook redelivery bucket, which no
// other listener's grant reaches. The set still denies Dispatch's lane. The auth service answers a
// service of the kind webhook-listener with it (internal/cipher/natscallout).
func WebhookListener(machineID string) Permissions {
	return webhookListener(Listener(machineID), topology.Declared())
}

// WebhookListenerHost is the grant of the user of the listener that receives GitHub's webhook, as
// machine machineID, when that user is the listener's own static user, one no session shares:
// ListenerHost as webhookListener changes it for the stores topology declares. The set still
// denies Dispatch's lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it
// (packages/envoy/infra/core, WebhookListenerHostPermissions).
func WebhookListenerHost(machineID string) Permissions {
	return webhookListener(ListenerHost(machineID), topology.Declared())
}

// webhookListener is grant, a listener's, as the listener that receives GitHub's webhook holds it
// for the stores of table: GitHub's lane and the CI lane (githubLane, ciLane) taken off its
// publish deny, then the KV calls of the webhook redelivery bucket (KVWrite of
// bus.WebhookRedeliveryBucket), and last in its publish the CI events stream's info and create
// ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS, $JS.API.STREAM.CREATE.ENVOY_CI_EVENTS) and the calls of
// each durable table's row of that stream declares (declaredConsumerCalls): for the table
// topology.Declared() gives, ClickHouse's durable topology.ClickHouseCIDurable's info, its create
// and its create with a filter subject.
//
// The redelivery sweep opens the bucket and raises its copies to the deployment's replica count
// (bus.EnsureKeyValue), reads and writes its records, its cursor and its index entries by key, and
// reads a window of index entries through one watch over several key patterns (internal/redeliver,
// bus.KeyValue.WatchFilteredKeys). KVWrite names the bucket's keys and its consumers whole, so a
// new key family or a watch over more patterns needs nothing added here. No other listener's grant,
// the edge listener's included, holds a subject of the bucket. Dispatch's grant holds the same
// calls for the broker's release order alone (Dispatch says why).
//
// The listener's start reads the CI events stream's info and creates the stream when it is
// absent, and reads and creates each declared durable, so the CI lane has a stream before the
// provisioning Job applies the table. It holds no update of that stream, so it changes nothing of
// a stream the provisioning Job made, and no stored-message get of it. A durable's update goes on
// its create subject, so the grant cannot refuse it; the listener sends none
// (internal/topology.CreateOnly). A create carries a configuration of the caller's choosing, so
// these calls reach what Topology's comment, "What its names do not hold back", says the same
// calls reach. A CI publish that draws "no responders" reads ENVOY_CI_EVENTS's info, which this
// grant adds, and the stream names ($JS.API.STREAM.NAMES), which listenerGrant holds.
func webhookListener(grant Permissions, table []topology.Store) Permissions {
	grant = publishing(grant, githubLane, ciLane)
	grant.Publish = append(grant.Publish, KVWrite(bus.WebhookRedeliveryBucket)...)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"STREAM.CREATE."+topology.CIEventsStream)
	for _, store := range table {
		if store.Name() == topology.CIEventsStream {
			grant.Publish = append(grant.Publish, declaredConsumerCalls(store)...)
		}
	}
	return grant
}

// publishing is grant with lanes taken off its publish deny: the grant of those lanes' one
// publisher. listenerGrant builds the deny afresh at each call, so this changes no other grant.
func publishing(grant Permissions, lanes ...string) Permissions {
	grant.PublishDeny = slices.DeleteFunc(grant.PublishDeny, func(entry string) bool { return slices.Contains(lanes, entry) })
	return grant
}
