package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	dispatchLane = bus.DispatchTopicPrefix + ">"
	githubLane   = contracts.GithubTopicPrefix + ">"
	ciLane       = contracts.CITopicPrefix + ">"
)

// DaemonEngineSubjects are the subjects of Dispatch's lane that the Legion daemons' shared login may
// hear, beside what Daemon grants, on a hub with private projects.
const DaemonEngineSubjects = bus.DispatchTopicPrefix + "engine.>"

// WebhookListener is the static part of the grant of a listener that receives GitHub's webhook: Listener's
// without the denies of GitHub's lane and the CI lane, and what the intake of that webhook keeps. Of the CI
// copies it reads the stream's info alone, whose creation time each receipt names: the read service gives a
// session the copy itself. ListenerEntry adds the rest, as it does for Listener.
func WebhookListener(machineID string, storeWords []string) Permissions {
	return webhookListener(Listener(machineID, storeWords), topology.Declared())
}

// CICopyAdvisories are the CI copy stream's create and delete advisories, which the webhook
// listener's grant, WebhookListener, subscribes and the server publishes in the account that holds the
// stream.
func CICopyAdvisories() []string {
	return []string{
		"$JS.EVENT.ADVISORY.STREAM.CREATED." + topology.CICopiesStream,
		"$JS.EVENT.ADVISORY.STREAM.DELETED." + topology.CICopiesStream,
	}
}

func webhookListener(grant Permissions, table []topology.Store) Permissions {
	grant = publishing(grant, githubLane, ciLane)
	grant.Publish = append(grant.Publish, topology.CICopiesSubjects, topology.CIReceiptsSubjects)
	grant.Subscribe = append(grant.Subscribe, CICopyAdvisories()...)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+topology.CICopiesStream,
		jsAPI+"STREAM.INFO."+topology.CIEventsStream, jsAPI+"STREAM.CREATE."+topology.CIEventsStream)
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
	grant.Publish = append(grant.Publish, WebhookHandledCalls()...)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.CREATE."+kvStream+topology.WebhookHandledBucket, jsAPI+"STREAM.UPDATE."+kvStream+topology.WebhookHandledBucket)
	return built(grant)
}

// WebhookHandledCalls lets a webhook handler claim and confirm an event ID.
func WebhookHandledCalls() []string {
	bucket := topology.WebhookHandledBucket
	return append(KVRead(bucket), kvSubjects+bucket+".>")
}

func publishing(grant Permissions, lanes ...string) Permissions {
	grant.PublishDeny = slices.DeleteFunc(grant.PublishDeny, func(entry string) bool { return slices.Contains(lanes, entry) })
	return grant
}

func dispatchLaneButSessionCopies() []string {
	denies := []string{
		bus.DispatchTopicPrefix + "*",
		bus.DispatchTopicPrefix + "*.*",
		bus.DispatchTopicPrefix + "*.*.*.>",
		DaemonEngineSubjects,
	}
	for _, family := range contracts.SubjectProjectFamilies() {
		if strings.HasPrefix(family, bus.DispatchTopicPrefix) && family != native.DispatchAgentPrefix+">" {
			denies = append(denies, family)
		}
	}
	return denies
}
