//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7349
package delivery

import (
	"context"
	"slices"
	"strings"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type streamEnds struct {
	first, last uint64
}

func (d *heldDurable) readStreamEnds(ctx context.Context) (streamEnds, bool) {
	stream, err := readHeld(ctx, d, func(call context.Context) (*natsgo.StreamInfo, error) {
		return d.nats.JS().StreamInfo(bus.Stream, natsgo.Context(call))
	})
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return streamEnds{}, false
	}
	return streamEnds{first: stream.State.FirstSeq, last: stream.State.LastSeq}, true
}

type startPlan struct {
	start, pastEnd uint64
	keep           bool
}

const startMovedBackLine = "dispatch delivery: a NATS consumer's start lay past the stream's end; it was created at created_at instead"

// savedStartMovedBackLine is the ERROR line of a start the fresh take-over's protocol moved back
// from past the stream's end to the first message the stream holds (startWithin), written once its
// record saves the moved start, before any create of the operation, each of which is sent at that
// start (startMoved), with the durable's name, the start the protocol read (start_seq) and the
// start the record saves (saved_start). It is written where the move is saved, so a generation
// another holder adopts, or one whose create's answer was lost, has it too, and it does not say the
// consumer was created, since a take-over that fails before its create, or whose create the server
// refuses, creates nothing.
const savedStartMovedBackLine = "dispatch delivery: a NATS consumer's start lay past the stream's end; the take-over saved its start at the first message the stream holds, and creates the generation there"

func takeOverConfig(deployed *natsgo.ConsumerInfo, wanted natsgo.ConsumerConfig, start uint64) natsgo.ConsumerConfig {
	return startingAt(newestConfig(deployed, wanted), start)
}

// newestConfig is wanted, or deployed's config when a newer build stamped it with a higher
// configuration generation than this build's, on a fresh deliver subject and with no start time.
// The deployed metadata keeps its own keys and drops the ones nats-server sets itself (the `_nats.`
// prefix), which the server sets again on create. It is the one rule by which both modes keep a
// newer build's config: the fixed take-over's (takeOverConfig) and the fresh take-over's create of
// a candidate from its predecessor (createConfig).
func newestConfig(deployed *natsgo.ConsumerInfo, wanted natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	if bus.MetadataGeneration(deployed.Config.Metadata, consumerGenerationKey) <= consumerConfigGeneration {
		return wanted
	}
	config := deployed.Config
	config.DeliverSubject = natsgo.NewInbox()
	config.OptStartTime = nil
	config.Metadata = bus.OwnMetadata(deployed.Config.Metadata, 0)
	return config
}

func keptConfig(deployed *natsgo.ConsumerInfo, wanted natsgo.ConsumerConfig) (natsgo.ConsumerConfig, bool) {
	was := deployed.Config
	config := takeOverConfig(deployed, wanted, 0)
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = was.DeliverPolicy, was.OptStartSeq, was.OptStartTime
	return config, was.DeliverSubject != "" &&
		config.AckPolicy == was.AckPolicy && config.ReplayPolicy == was.ReplayPolicy &&
		config.Heartbeat == was.Heartbeat && config.FlowControl == was.FlowControl &&
		config.MaxWaiting == was.MaxWaiting && config.MemoryStorage == was.MemoryStorage &&
		config.DeliverGroup == was.DeliverGroup && config.FilterSubject == was.FilterSubject &&
		slices.Equal(config.FilterSubjects, was.FilterSubjects)
}

func filterOf(config natsgo.ConsumerConfig) string {
	if len(config.FilterSubjects) == 0 {
		return config.FilterSubject
	}
	return strings.Join(config.FilterSubjects, ",")
}

func takeOverStart(deployed *natsgo.ConsumerInfo, ends streamEnds) startPlan {
	if startsAtTheTip(deployed) {
		return startPlan{start: ends.last + 1}
	}
	floor := bus.AckFloor(consumerPosition(deployed))
	plan := withinStream(floor+1, ends)
	delivered := deployed.Delivered.Stream
	plan.keep = plan.pastEnd == 0 && delivered > floor+intakeMaxAckPending && delivered <= ends.last
	return plan
}

func createStart(recorded uint64, ends streamEnds) startPlan {
	if recorded == 0 {
		return startPlan{start: ends.last + 1}
	}
	return withinStream(recorded, ends)
}

func withinStream(start uint64, ends streamEnds) startPlan {
	if start <= ends.last+1 {
		return startPlan{start: start}
	}
	return startPlan{start: min(max(ends.first, 1), ends.last+1), pastEnd: start}
}

func startsAtTheTip(deployed *natsgo.ConsumerInfo) bool {
	return deployed.Config.DeliverPolicy == natsgo.DeliverAllPolicy && deployed.Config.OptStartSeq == 0 &&
		deliveredNothing(deployed)
}

func deliveredNothing(info *natsgo.ConsumerInfo) bool {
	return info.Delivered.Consumer == 0 && info.AckFloor.Consumer == 0
}

func consumerPosition(info *natsgo.ConsumerInfo) bus.ConsumerPosition {
	return bus.ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	}
}

func startingAt(config natsgo.ConsumerConfig, start uint64) natsgo.ConsumerConfig {
	config.DeliverPolicy = natsgo.DeliverByStartSequencePolicy
	config.OptStartSeq = start
	return config
}
