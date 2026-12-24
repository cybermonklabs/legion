package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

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

// CICopyAdvisories are the CI copy stream's create and delete advisories, which the webhook
// listener's grants, WebhookListener and WebhookListenerHost, subscribe and the server publishes in
// the account that holds the stream.
func CICopyAdvisories() []string {
	return []string{
		"$JS.EVENT.ADVISORY.STREAM.CREATED." + topology.CICopiesStream,
		"$JS.EVENT.ADVISORY.STREAM.DELETED." + topology.CICopiesStream,
	}
}

func webhookListener(grant Permissions, table []topology.Store) Permissions {
	grant = publishing(grant, githubLane, ciLane)
	grant.Publish = append(grant.Publish, topology.CICopiesSubjects, topology.CIReceiptsSubjects)
	grant.Publish = append(grant.Publish, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES")
	grant.Subscribe = append(grant.Subscribe, CICopyAdvisories()...)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"STREAM.CREATE."+topology.CIEventsStream)
	for _, store := range table {
		if store.Name() == topology.CIEventsStream {
			grant.Publish = append(grant.Publish, declaredConsumerCalls(store)...)
		}
	}
	grant.Publish = append(grant.Publish,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.ListenerCIRepairsDurable,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+bus.ListenerCIRepairsDurable,
		jsAPI+"CONSUMER.MSG.NEXT."+bus.Stream+"."+bus.ListenerCIRepairsDurable,
		jsAck+bus.Stream+"."+bus.ListenerCIRepairsDurable+".>",
	)
	return built(grant)
}

func publishing(grant Permissions, lanes ...string) Permissions {
	grant.PublishDeny = slices.DeleteFunc(grant.PublishDeny, func(entry string) bool { return slices.Contains(lanes, entry) })
	return grant
}
