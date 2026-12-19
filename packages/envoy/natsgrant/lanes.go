package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// The three lanes of notifications.> that one user alone publishes. listenerGrant's publish deny
// names all three. The grant of a lane's own publisher takes that lane off its deny (publishing),
// and Dispatch's grant keeps the CI lane open too (Dispatch's comment says why):
//   - Dispatch's lane: Dispatch's user (Dispatch). envoy-dispatch's outbox publishes every issue,
//     document and project event there. The Legion daemon trusts an event there as Dispatch's.
//   - GitHub's lane: the user of the listener that receives GitHub's webhook (WebhookListener,
//     WebhookListenerHost). That listener's webhook route and its CI summary loop publish every
//     GitHub event. The Legion daemon applies a merge and a deciding review from an event there.
//   - The CI lane (contracts.CITopicPrefix): the same user. That listener's webhook route
//     publishes each workflow_job and workflow_run delivery there, and the CI events stream
//     (topology.CIEventsStream) stores it.
//
// No other program publishes any of the three. A listener without GitHub's webhook publishes
// neither GitHub's lane nor the CI lane, and Dispatch asks GitHub to send a missed delivery again
// rather than publish it itself. So the deny refuses a direct publish on each lane by a session on
// a host. A caller of a listener's /v1/messages/publish publishes with the listener's user, so the
// deny covers that caller too, except on the listener whose user publishes that lane: the one
// beside envoy-dispatch, which shares Dispatch's user, and the webhook listener. No grant can
// refuse that caller there, so the publish route refuses a topic under each lane by name on every
// listener, and publishes nothing (cmd/listener/api.go, publisherLanes).
// The deny is in PublishDeny, so a hub's static user (packages/envoy/infra/core renders it) and a
// connection the auth service admits (internal/cipher/natscallout encodes it) both carry it.
//
// The deny alone does not stop a session on a shared host user from posing as Dispatch, as GitHub
// or as the CI lane's publisher. listenerGrant allows the notification stream's create and update
// ($JS.API.STREAM.CREATE and STREAM.UPDATE on ENVOY_NOTIFICATIONS), so every grant built on it but
// Edge holds both: Listener, ListenerHost, WebhookListener, WebhookListenerHost, Dispatch and Host.
// Edge takes both off its list. No session shares the user of the first five. Host is the grant of
// the user that a host's listener and every session on the host share. Such a session can update
// the stream to add a subject transform, or a Sources entry with transforms, and then publish on a
// subject the deny allows: the stream stores that message under Dispatch's lane or GitHub's, and
// the Legion daemon trusts it there. It can instead add a republish whose destination is under
// notifications.ci.: the CI events stream captures the republished message and stores it as the
// CI lane's. No other session can: SessionPattern and Session hold no stream call, so neither a
// session of a hub's shared session user nor a session the auth service admits can change the
// stream. The gap stays open until each session of a host connects through the auth service with
// its own broker token, holding Session in place of the host user it shares with the listener.
const (
	dispatchLane = bus.DispatchTopicPrefix + ">"
	githubLane   = contracts.GithubTopicPrefix + ">"
	ciLane       = contracts.CITopicPrefix + ">"
)

// WebhookListener is the grant of the listener that receives GitHub's webhook (its ENVOY_WEBHOOKS
// names github), as machine machineID: Listener as webhookListener changes it for the stores
// topology declares. That listener's webhook route and CI summary loop publish every GitHub event,
// and its webhook route each workflow_job and workflow_run delivery on the CI lane; no other
// listener may. The set still denies Dispatch's lane. The auth service answers a service of the
// kind webhook-listener with it (internal/cipher/natscallout).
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
// publish deny, then, last in its publish, the CI events stream's info, create and update
// ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS, $JS.API.STREAM.CREATE.ENVOY_CI_EVENTS,
// $JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS) and the calls of each durable table's row of that stream
// declares (declaredConsumerCalls): for the table topology.Declared() gives, ClickHouse's durable
// topology.ClickHouseCIDurable's and Dispatch's durable topology.DispatchCIDurable's info, create
// and create with a filter subject. The listener's start reads the stream's info and creates the
// stream when it is absent, reads and creates each declared durable, so the CI lane has a stream
// before the provisioning Job applies the table, and raises a held stream's byte limit to its
// row's. The update is that raise alone: the listener sends no other
// (internal/topology.RaiseByteLimit sends the hub's own configuration with max_bytes alone set,
// and never a limit lower than the one it read). A grant cannot hold an update to one key, since
// an update carries a whole configuration, so the update is the listener's code's to narrow, as the
// update of each listener bucket is. The grant holds no stored-message get, delete or purge of the
// stream. A durable's update goes on its create subject, so the grant cannot refuse it; the
// listener sends none (internal/topology.CreateOnly). A create or an update carries a configuration
// of the caller's choosing, so these calls reach what Topology's comment, "What its names do not
// hold back", says the same calls reach. A CI publish that draws "no responders" reads
// ENVOY_CI_EVENTS's info, which this grant adds, and the stream names ($JS.API.STREAM.NAMES),
// which listenerGrant holds.
func webhookListener(grant Permissions, table []topology.Store) Permissions {
	grant = publishing(grant, githubLane, ciLane)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"STREAM.CREATE."+topology.CIEventsStream,
		jsAPI+"STREAM.UPDATE."+topology.CIEventsStream)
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
