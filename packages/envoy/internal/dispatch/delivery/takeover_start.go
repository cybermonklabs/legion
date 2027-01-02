package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func (d *heldDurable) readStreamEnds(ctx context.Context) (bus.NotificationStreamState, bool) {
	stream, err := readHeld(ctx, d, d.nats.NotificationStreamInfo)
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return bus.NotificationStreamState{}, false
	}
	return stream, true
}

func (d *heldDurable) messageStoredAt(ctx context.Context, seq uint64) (time.Time, error) {
	return readHeld(ctx, d, func(call context.Context) (time.Time, error) { return d.nats.MessageStoredAt(call, seq) })
}

func (d *heldDurable) settleStart(ctx context.Context, plan startPlan, stream bus.NotificationStreamState) (start uint64, wentBack, settled bool) {
	start, wentBack, err := d.oldEnd.StartAt(ctx, bus.StreamPlace{Start: plan.start, Handed: plan.handed}, stream, d.messageStoredAt)
	place := []any{"name", d.name, "start_seq", plan.start, "stream_last_seq", stream.LastSeq, "answered_at", stream.Now}
	switch {
	case errors.Is(err, bus.ErrOldStreamEnd):
		if d.oldEnd.due(d.holdClock.Now()) {
			d.tuning.log.Error("dispatch delivery: NATS names an end of the stream before what a NATS consumer was handed; the take-over changes nothing and asks again",
				append(place, "error", err)...)
		}
	case err != nil:
		d.tuning.log.Error("dispatch delivery: read when the stream stored a message to take NATS consumer over", append(place, "error", err)...)
	case wentBack:
		d.tuning.log.Error("dispatch delivery: the stream lost messages that a NATS consumer was handed; the take-over creates it at created_at",
			append(place, "handed_seq", plan.handed, "created_at", start)...)
		if start != plan.start {
			d.tuning.metrics.startedPastEnd(d.name)
		}
	}
	return start, wentBack, err == nil
}

type startPlan struct {
	start, handed uint64
	keep          bool
}

func takeOverConfig(deployed *jetstream.ConsumerInfo, wanted jetstream.ConsumerConfig, start uint64) jetstream.ConsumerConfig {
	config := wanted
	if bus.MetadataGeneration(deployed.Config.Metadata, consumerGenerationKey) > consumerConfigGeneration {
		config = deployed.Config
		config.DeliverSubject = natsgo.NewInbox()
		config.OptStartTime = nil
		config.Metadata = bus.OwnMetadata(deployed.Config.Metadata, 0)
	}
	return startingAt(config, start)
}

func keptConfig(deployed *jetstream.ConsumerInfo, wanted jetstream.ConsumerConfig) (jetstream.ConsumerConfig, bool) {
	was := deployed.Config
	config := takeOverConfig(deployed, wanted, 0)
	config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = was.DeliverPolicy, was.OptStartSeq, was.OptStartTime
	return config, was.DeliverSubject != "" &&
		config.AckPolicy == was.AckPolicy && config.ReplayPolicy == was.ReplayPolicy &&
		config.IdleHeartbeat == was.IdleHeartbeat && config.FlowControl == was.FlowControl &&
		config.MaxWaiting == was.MaxWaiting && config.MemoryStorage == was.MemoryStorage &&
		config.DeliverGroup == was.DeliverGroup && config.FilterSubject == was.FilterSubject &&
		slices.Equal(config.FilterSubjects, was.FilterSubjects)
}

func filterOf(config jetstream.ConsumerConfig) string {
	if len(config.FilterSubjects) == 0 {
		return config.FilterSubject
	}
	return strings.Join(config.FilterSubjects, ",")
}

func takeOverStart(deployed *jetstream.ConsumerInfo, recorded, last uint64) startPlan {
	if recorded != 0 && recorded < deployed.Config.OptStartSeq {
		return createStart(recorded, last)
	}
	if startsAtTheTip(deployed) {
		return startPlan{start: last + 1, handed: last}
	}
	start, delivered := bus.AckFloor(consumerPosition(deployed))+1, deployed.Delivered.Stream
	if deliveredNothing(deployed) {
		start = max(start, deployed.Config.OptStartSeq)
	}
	return startPlan{start: start, handed: max(start-1, delivered), keep: delivered >= start+intakeMaxAckPending}
}

func createStart(recorded, last uint64) startPlan {
	start := recorded
	if recorded == 0 {
		start = last + 1
	}
	return startPlan{start: start, handed: start - 1}
}

func startsAtTheTip(deployed *jetstream.ConsumerInfo) bool {
	return deployed.Config.DeliverPolicy == jetstream.DeliverAllPolicy && deployed.Config.OptStartSeq == 0 &&
		deliveredNothing(deployed)
}

func deliveredNothing(info *jetstream.ConsumerInfo) bool {
	return info.Delivered.Consumer == 0 && info.AckFloor.Consumer == 0
}

func consumerPosition(info *jetstream.ConsumerInfo) bus.ConsumerPosition {
	return bus.ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	}
}

func startingAt(config jetstream.ConsumerConfig, start uint64) jetstream.ConsumerConfig {
	config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
	config.OptStartSeq = start
	return config
}
