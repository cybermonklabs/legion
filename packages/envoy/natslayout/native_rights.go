package natslayout

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// AtNative is what a login of kind may do on the servers of StepNative, where grant is what it may do elsewhere.
// Dispatch and the listeners, the one beside Dispatch among them, lose there what only the old way of delivery
// needs: its stores, the list of the log's readers and what paused, reset or acknowledged a session's one, each
// change of a store, and what a listener does for the role service beside the calls that it makes to it. The
// listener beside Dispatch alone answers what Dispatch asks at its endpoints, so Dispatch's own login does not.
// They write no wake there, which fan-out and the role service do, and nothing on the lanes that a listener kept
// for itself. A daemon and Dispatch report their use of GitHub there on subjects of two parts alone. The leader-move
// login also reaches the stores that move with the log. Each other kind keeps its grant; the operator's right there
// is OperatorAtNative.
func AtNative(kind string, grant natsgrant.Permissions) natsgrant.Permissions {
	if kind == natsgrant.KindStepDown {
		grant.Publish = slices.Clone(grant.Publish)
		for _, stream := range nativeStepDownStreams {
			grant.Publish = append(grant.Publish, jsAPI+"STREAM.LEADER.STEPDOWN."+stream)
		}
		for _, stream := range []string{topology.CICopiesStream, topology.CIReceiptsStream, topology.CIEventsStream} {
			grant.Publish = append(grant.Publish, jsAPI+"CONSUMER.LEADER.STEPDOWN."+stream+".>")
		}
		return grant
	}
	if kind == natsgrant.KindDaemon {
		grant.Publish = slices.Clone(grant.Publish)
		for i, entry := range grant.Publish {
			if entry == githubReadings {
				grant.Publish[i] = githubReadingsOfTwoParts
			}
		}
		return grant
	}
	if !slices.Contains([]string{natsgrant.KindDispatch, natsgrant.KindDispatchListener, natsgrant.KindListener, natsgrant.KindWebhookListener}, kind) {
		return grant
	}
	passed := natsgrant.RolePassListener()
	old := slices.Concat(passed.Publish, natsgrant.RoleListenerReads())
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool {
		return ofTheOldWay(entry) || slices.Contains(old, entry) || (kind == natsgrant.KindDispatch && ofTheListenerBeside(entry))
	})
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), func(entry string) bool {
		return slices.Contains(passed.Subscribe, entry) || (kind == natsgrant.KindDispatch && strings.HasSuffix(entry, " "+bus.DispatchEndpointsQueue))
	})
	grant.PublishDeny = append(slices.Clone(grant.PublishDeny), lanesWithoutAClient...)
	return grant
}

const (
	githubReadings           = contracts.GithubRateTopicPrefix + ">"
	githubReadingsOfTwoParts = contracts.GithubRateTopicPrefix + "*.*"
)

var nativeStepDownStreams = []string{
	topology.CICopiesStream, topology.CIReceiptsStream, topology.CIEventsStream,
	kvStream + native.PresenceBucket, kvStream + native.TransfersBucket, kvStream + bus.RoleGroupsBucket, kvStream + bus.RoleGroupsCopyBucket,
	kvStream + bus.ListenerStateBucket, kvStream + topology.WebhookHandledBucket, kvStream + bus.CIStateBucket, kvStream + bus.MergeStateBucket,
	kvStream + bus.PrivateProjectsBucket, kvStream + bus.WebhookRedeliveryBucket, kvStream + bus.LegionAgentBucket, kvStream + bus.DPoPProofBucket,
}

var lanesWithoutAClient = []string{
	bus.LegionWakeTopic, contracts.LegionWakeSubject("*"), bus.PrivateLegionWakeSubjects(),
	bus.KeptTopicPrefix + ">", bus.SessionResumeSubjectPrefix + ">", bus.TakeoverSubjectPrefix + ">",
	contracts.GithubRateTopicPrefix + "*", githubReadingsOfTwoParts + ".>",
}

var listenersStores = []string{kvStream + bus.LegionAgentBucket, kvStream + bus.DPoPProofBucket, kvStream + bus.ListenerStateBucket}

func ofTheListenerBeside(entry string) bool {
	return slices.Contains(listenersStores, calledStream(entry)) || strings.HasPrefix(entry, natsgrant.ReplyRoot+".dispatch.")
}

func ofTheOldWay(entry string) bool {
	stream, consumer := jsNames(entry)
	switch {
	case ended(calledStream(entry)):
		return true
	case strings.HasPrefix(entry, jsAPI+"STREAM.CREATE."), strings.HasPrefix(entry, jsAPI+"STREAM.UPDATE."):
		return true
	case strings.HasPrefix(entry, kvKeys+native.PresenceBucket+"."):
		return true
	case stream == topology.CIEventsStream:
		return strings.HasPrefix(entry, jsAPI+"CONSUMER.CREATE.")
	case stream != bus.Stream:
		return false
	case strings.HasPrefix(consumer, bus.ListenerDurable("")) && consumer != bus.ListenerCIRepairsDurable:
		return true
	case consumer == "*":
		return strings.HasPrefix(entry, jsAck) || strings.HasPrefix(entry, jsAPI+"CONSUMER.PAUSE.") || strings.HasPrefix(entry, jsAPI+"CONSUMER.RESET.")
	}
	return strings.HasPrefix(entry, jsAPI+"CONSUMER.LIST.") || strings.HasPrefix(entry, jsAPI+"CONSUMER.NAMES.")
}
