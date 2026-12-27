package delivery

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/envoybus"
)

type streamEnds struct {
	first, last uint64
}

func (d *heldDurable) readStreamEnds(ctx context.Context) (streamEnds, bool) {
	first, last, err := d.consumer.StreamBoundsWhileHeld(ctx)
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return streamEnds{}, false
	}
	return streamEnds{first: first, last: last}, true
}

type startPlan struct {
	start, pastEnd uint64
	keep           bool
}

func takeOverConfig(deployed *envoybus.ConsumerInfo, wanted envoybus.ConsumerConfig, start uint64) envoybus.ConsumerConfig {
	config := wanted
	if envoybus.MetadataGeneration(deployed.Config.Metadata, consumerGenerationKey) > consumerConfigGeneration {
		config = deployed.Config
		config.DeliverSubject = wanted.DeliverSubject
		config.OptStartTime = nil
		config.Metadata = envoybus.OwnMetadata(deployed.Config.Metadata, 0)
	}
	return startingAt(config, start)
}

func keptConfig(deployed *envoybus.ConsumerInfo, wanted envoybus.ConsumerConfig) (envoybus.ConsumerConfig, bool) {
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

func filterOf(config envoybus.ConsumerConfig) string {
	if len(config.FilterSubjects) == 0 {
		return config.FilterSubject
	}
	return strings.Join(config.FilterSubjects, ",")
}

func takeOverStart(deployed *envoybus.ConsumerInfo, ends streamEnds) startPlan {
	if startsAtTheTip(deployed) {
		return startPlan{start: ends.last + 1}
	}
	floor := deployed.AcknowledgedThrough()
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

func startsAtTheTip(deployed *envoybus.ConsumerInfo) bool {
	return deployed.Config.DeliverPolicy == envoybus.DeliverAllPolicy && deployed.Config.OptStartSeq == 0 &&
		deliveredNothing(deployed)
}

func deliveredNothing(info *envoybus.ConsumerInfo) bool {
	return info.Delivered.Consumer == 0 && info.AckFloor.Consumer == 0
}


func startingAt(config envoybus.ConsumerConfig, start uint64) envoybus.ConsumerConfig {
	config.DeliverPolicy = envoybus.DeliverByStartSequencePolicy
	config.OptStartSeq = start
	return config
}
