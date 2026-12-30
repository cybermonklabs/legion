//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7349
package delivery

import (
	"context"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

// streamEnds is what one read of the stream's state names: its first and last sequences and the
// time the stream was created.
type streamEnds struct {
	first, last uint64
	created     time.Time
}

func (d *heldDurable) readStreamEnds(ctx context.Context) (streamEnds, bool) {
	stream, err := readHeld(ctx, d, func(call context.Context) (*natsgo.StreamInfo, error) {
		info, err := d.nats.JS().StreamInfo(bus.Stream, natsgo.Context(call))
		eventline.APIError("heldDurable.readStreamEnds", "STREAM.INFO", err)
		return info, err
	})
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return streamEnds{}, false
	}
	return streamEnds{first: stream.State.FirstSeq, last: stream.State.LastSeq, created: stream.Created}, true
}

// startPlan is where a take-over starts its durable. pastEnd is the start the durable would have
// had, set when the plan moved it to the first message the stream holds: that start lay past the
// stream's end, or the stream was created after the durable (streamCreatedAfter) and holds its
// first message below that start. keep says the take-over keeps the durable it found instead of
// creating it again.
type startPlan struct {
	start, pastEnd uint64
	keep           bool
}

func takeOverConfig(deployed *natsgo.ConsumerInfo, wanted natsgo.ConsumerConfig, start uint64) natsgo.ConsumerConfig {
	config := wanted
	if bus.MetadataGeneration(deployed.Config.Metadata, consumerGenerationKey) > consumerConfigGeneration {
		config = deployed.Config
		config.DeliverSubject = natsgo.NewInbox()
		config.OptStartTime = nil
		config.Metadata = bus.OwnMetadata(deployed.Config.Metadata, 0)
	}
	return startingAt(config, start)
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

// takeOverStart is where a take-over starts a durable that exists on the stream, from one read of
// the stream's ends: after its ack floor, or after the stream's last message for one that has
// delivered nothing. A floor past the read's end moves to the first message the stream holds
// (withinStream), as a start recorded for a durable that is gone does (createStart). When the read
// shows that the stream was created after the durable (streamCreatedAfter), the take-over starts
// at the first message the stream holds where that lies below the start the floor rule gives, and
// keeps nothing (createdAfterStart).
//
// The rule: for the same read, the start is never later than the floor rule alone gives it
// (withinStream after the floor, or the stream's next sequence for a durable that delivered
// nothing). A stream created after the durable only moves the start down. So when the stream is
// created again between the read and the create, the take-over delivers each message that stream
// holds from that start up, as it does under the floor rule alone.
//
// A start below the first message of a stream created after the durable is kept, as withinStream
// keeps one: the take-over records it in the hold's token (intakeHoldToken) and creates the durable
// there, and JetStream delivers from the first message the stream holds at or after it. It names
// no moved start (pastEnd), so it logs and counts nothing, since the floor rule alone gives that
// start. It records no gap either: the old stream's messages after the floor, which no durable
// delivered, were deleted with that stream, and no start can deliver them. The merge window's
// repair records the stream's creation again as a gap, from the stream's identity
// (WindowReconcile.startWindowEvents).
//
// What it misses: the read of the durable, the read of the stream's ends and the create are
// separate requests by the stream's name. A stream created again between the read of its ends and
// the create loses its messages below the start that read gave, as it would under the floor rule
// alone.
//
// The take-over decides from that one read and reads the stream's ends no more. A later read can
// describe a stream other than the one the durable's floor counts: one created again, or one whose
// sequences began again (a storage cut keeps the stream's creation time), which a later read then
// shows past the floor. A floor of 20 past a stream that holds 2 to 4 is reached once that stream
// stores 30, and a start at 21 then skips 2 to 20, which the stream holds and no durable delivered.
// So a start past the read's end moves to the first message that read names, also when the read
// trails what the stream holds.
//
// A start at the first message hands again messages that were applied before. A push whose
// hand-off an earlier delivery claimed (handlePushEnvelope, effectPushHandOff) is not handed over
// again, so its replay makes no GitHub call; a push handed over by a build that wrote no claim is
// handed over again, and one acknowledged with no hand-off committed, once its deliveries allowed
// were spent, is handed over at the replay.
func takeOverStart(deployed *natsgo.ConsumerInfo, ends streamEnds) startPlan {
	if startsAtTheTip(deployed) {
		next := ends.last + 1
		if streamCreatedAfter(deployed, ends) {
			return createdAfterStart(next, ends)
		}
		return startPlan{start: next}
	}
	floor := bus.AckFloor(consumerPosition(deployed))
	if streamCreatedAfter(deployed, ends) {
		return createdAfterStart(floor+1, ends)
	}
	plan := withinStream(floor+1, ends)
	delivered := deployed.Delivered.Stream
	plan.keep = plan.pastEnd == 0 && delivered > floor+intakeMaxAckPending && delivered <= ends.last
	return plan
}

// createdAfterStart is where a take-over starts a durable whose stream one read shows created
// after it, from the start the floor rule names (from: after the floor, or the stream's next
// sequence): at the floor rule's start for that read (withinStream), or at the first message the
// stream holds where that lies below it. pastEnd is from when the start differs from it, and the
// plan keeps nothing.
func createdAfterStart(from uint64, ends streamEnds) startPlan {
	start := min(withinStream(from, ends).start, firstMessage(ends))
	if start == from {
		return startPlan{start: start}
	}
	return startPlan{start: start, pastEnd: from}
}

// streamCreatedAfter says whether a read of the stream shows that the stream was created after
// the durable (StreamInfo.Created after ConsumerInfo.Created). A stream's consumers are deleted
// with it, so the durable was read before the stream was created again, and it delivered none of
// the messages the new stream holds: also when the new stream already holds the sequence after
// its floor, and also when it delivered nothing. The server that creates a stream or a consumer
// sets its time (nats-server v2.15.4 server/stream.go:1058, consumer.go:1264; in a cluster the
// JetStream meta leader, server/jetstream_cluster.go:11646, :13241).
//
// What it misses: Created is the wall clock of the server that created the stream or the consumer,
// in a cluster the meta leader of that time. When the replacement stream's leader's clock runs
// behind the clock that set the durable's Created, the replacement can report an earlier Created,
// and a floor within the new stream is kept, which skips the new stream's messages at or below the
// floor. A stream whose sequences began again and that kept its Created (a storage cut) shows
// nothing here either: a floor within it is kept, and a floor past its end moves to its first
// message (withinStream).
func streamCreatedAfter(deployed *natsgo.ConsumerInfo, ends streamEnds) bool {
	return ends.created.After(deployed.Created)
}

// firstMessage is the first message the stream holds, or its next sequence when it holds none.
func firstMessage(ends streamEnds) uint64 {
	return min(max(ends.first, 1), ends.last+1)
}

// createStart is where a take-over creates a durable that is gone: at the start the hold recorded,
// or after the stream's last message when it recorded none. With the durable gone, nothing shows
// that the stream was not deleted and created again since the start was recorded, so a recorded
// start past the stream's end moves to the stream's first message whatever that sequence is
// (withinStream): each message the stream holds may be one no durable handled, and to hand a
// message again does less harm than to skip it.
func createStart(recorded uint64, ends streamEnds) startPlan {
	if recorded == 0 {
		return startPlan{start: ends.last + 1}
	}
	return withinStream(recorded, ends)
}

// withinStream keeps a start at or below the stream's next sequence (ends.last+1), also one below
// the stream's first message: JetStream starts there at the first message the stream holds, and
// the take-over records no gap for what the stream no longer holds below it. A start past the end
// moves to the first message the stream holds.
func withinStream(start uint64, ends streamEnds) startPlan {
	if start <= ends.last+1 {
		return startPlan{start: start}
	}
	return startPlan{start: firstMessage(ends), pastEnd: start}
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
