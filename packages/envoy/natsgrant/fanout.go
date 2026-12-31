package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// FanoutInbox is the inbox prefix (nats.CustomInboxPrefix) of fan-out's storing login.
const FanoutInbox = ReplyRoot + "._fanout"

// FanoutAsk is the subject of the question who follows a topic, which Dispatch asks.
const FanoutAsk = "envoy.fanout.ask"

// FanoutDispatchAnswers is the reply prefix under which fan-out's answering login answers Dispatch.
const FanoutDispatchAnswers = ReplyRoot + "._dispatch.fanout"

// SessionRecordsBucket is the bucket of the session records, which fan-out reads.
const SessionRecordsBucket = "envoy_session_records"

// Fanout is the grant of fan-out's storing login. It holds no direct get, since a server that is behind
// can answer one, and no right on a reply prefix, so it answers nobody.
func Fanout() Permissions {
	fanout, liveness := kvStream+native.FanoutBucket, kvStream+topology.FanoutLivenessBucket
	publish := []string{native.SessionMailboxPrefix + ">"}
	for _, key := range []string{"newest.*.*", "behind.*.*", "place.*", "owner.*", "sign.*",
		"loss." + native.FanoutLossStoreLog, "loss." + native.FanoutLossStoreMailboxes} {
		publish = append(publish, kvSubjects+native.FanoutBucket+"."+key)
	}
	publish = append(publish,
		kvSubjects+topology.FanoutLivenessBucket+".*",
		bus.LegionWakeTopic,
		contracts.LegionWakeSubject("*"),
		PrivateRoleWakes,
	)
	for _, stream := range []string{bus.Stream, native.MailboxStream, fanout, liveness,
		kvStream + bus.PrivateProjectsBucket, kvStream + SessionRecordsBucket, kvStream + native.PresenceBucket} {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"STREAM.MSG.GET."+stream)
	}
	for _, reader := range fanoutReaders() {
		consumer := reader.Stream + "." + reader.Consumer.Config.Durable
		publish = append(publish, jsAPI+"CONSUMER.RESET."+consumer, jsAPI+"CONSUMER.MSG.NEXT."+consumer)
	}
	publish = append(publish, LoginSubject)
	return built(Permissions{Publish: publish, Subscribe: []string{FanoutInbox + ".>"}})
}

// FanoutAnswer is the grant of fan-out's answering login. It reaches no store.
func FanoutAnswer() Permissions {
	return built(Permissions{Publish: []string{FanoutDispatchAnswers + ".>"}, Subscribe: []string{FanoutAsk}})
}

func fanoutReaders() []topology.FixedReader {
	return slices.DeleteFunc(topology.FixedReaders(), func(reader topology.FixedReader) bool { return !topology.FanoutReads(reader) })
}
