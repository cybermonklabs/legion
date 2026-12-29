//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7349
package delivery

import (
	"context"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"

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
		return d.nats.JS().StreamInfo(bus.Stream, natsgo.Context(call))
	})
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return streamEnds{}, false
	}
	return streamEnds{first: stream.State.FirstSeq, last: stream.State.LastSeq, created: stream.Created}, true
}

// startPlan is where a take-over starts its durable. pastEnd is the start the durable would have
// had, set when the plan moved it: that start lay past the stream's end, or the stream began again.
// movedTo says where the take-over starts in its place: movedToFirst, or movedToStart when a later
// read of the stream reached the start after all (pastEnd is then 0). keep says the
// take-over keeps the durable it found instead of creating it again. beganAgain says a read showed
// that the stream began again since the durable last delivered (streamBeganAgain).
type startPlan struct {
	start, pastEnd uint64
	movedTo        string
	keep           bool
	beganAgain     bool
}

const (
	movedToFirst = "first"
	movedToStart = "start"
)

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
// delivered nothing. When the read shows that the stream began again since the durable last
// delivered (streamBeganAgain), it starts at the first message the stream holds and keeps nothing.
// For a durable that has delivered nothing, only a stream created after it shows that: its start,
// the stream's next sequence, never lies past the read's end. Otherwise a floor past the stream's
// end moves to the first message the stream holds (withinStream, movedToFirst), as a start recorded
// for a durable that is gone does (createStart). The take-over then reads the stream's ends again
// (rereadPastEnd), and keeps the start only when a later read reaches it and no read showed that
// the stream began again.
func takeOverStart(deployed *natsgo.ConsumerInfo, ends streamEnds) startPlan {
	if startsAtTheTip(deployed) {
		next := ends.last + 1
		if streamBeganAgain(deployed, ends, next) {
			return fromTheFirstMessage(next, ends)
		}
		return startPlan{start: next}
	}
	floor := bus.AckFloor(consumerPosition(deployed))
	if streamBeganAgain(deployed, ends, floor+1) {
		return fromTheFirstMessage(floor+1, ends)
	}
	plan := withinStream(floor+1, ends)
	delivered := deployed.Delivered.Stream
	plan.keep = plan.pastEnd == 0 && delivered > floor+intakeMaxAckPending && delivered <= ends.last
	return plan
}

// streamBeganAgain says whether one read of the stream's ends shows that the stream began again
// since the durable last delivered: its sequences began again from 1, or it was deleted and created
// again. start is where the durable would start: after its ack floor, or the stream's next sequence
// for a durable that has delivered nothing. A read shows it when one of these holds, and only then:
//
//   - The stream was created after the durable (StreamInfo.Created after ConsumerInfo.Created),
//     whatever the start, on each read and also for a durable that delivered nothing. A stream's
//     consumers are deleted with it, so this durable was read before the stream was created again
//     and delivered none of the messages the new stream holds, also when the new stream already
//     holds the sequence after its floor. The server that creates a stream or a consumer sets its
//     time (nats-server v2.15.4 server/stream.go:1058, consumer.go:1264; in a cluster the
//     JetStream meta leader, server/jetstream_cluster.go:11646, :13241).
//   - The start lies past the read's end and the stream holds sequence 1 (ends.first <= 1): its
//     sequences began again, and the durable delivered none of the messages it holds.
//
// A start past the end of a stream that no longer holds sequence 1 shows neither: the stream may
// have lost its tail, or begun again and lost its first new messages. The take-over then starts at
// the first message the stream holds (takeOverStart), not after the stream's last message (the
// tip): a start at the tip takes each message the stream holds as handled, and no read can show
// that. A tip move that trusted the durable's time of its last delivery
// (ConsumerInfo.Delivered.Last) was dropped for that reason: nats-server also sets that time on a
// progress acknowledgement and on a NAK with a delay (server/consumer.go:2942-2949 progressUpdate,
// :3372-3427 processNak; both call updateDelivered, which sets it at :3199, reported at
// :3779-3781), so an acknowledgement of a message delivered before a reset can move it past
// messages stored after the reset that the durable never delivered. A start at the first message
// hands again messages that were applied before: a push whose delivery was handed to the importer
// before is not handed over again (handlePushEnvelope, effectPushHandOff), so its replay makes no
// GitHub call.
//
// What it misses: Created is the wall clock of the server that created the stream or the consumer,
// in a cluster the meta leader of that time. When the replacement stream's leader's clock runs
// behind the clock that set the durable's Created, the replacement can report an earlier Created,
// no read shows that the stream began again, and a floor within the new stream is kept, which
// skips the new stream's messages at or below the floor.
func streamBeganAgain(deployed *natsgo.ConsumerInfo, ends streamEnds, start uint64) bool {
	if ends.created.After(deployed.Created) {
		return true
	}
	return start > ends.last+1 && ends.first <= 1
}

// fromTheFirstMessage is the plan of a take-over whose read of the stream showed that the stream
// began again (streamBeganAgain): it starts at the first message the stream holds in place of
// start, and keeps no durable.
func fromTheFirstMessage(start uint64, ends streamEnds) startPlan {
	return startPlan{start: firstMessage(ends), pastEnd: start, movedTo: movedToFirst, beganAgain: true}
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
// the stream's first message: what the stream no longer holds there is the caller's gap to record.
// A start past the end moves to the first message the stream holds (movedToFirst).
func withinStream(start uint64, ends streamEnds) startPlan {
	if start <= ends.last+1 {
		return startPlan{start: start}
	}
	return startPlan{start: firstMessage(ends), pastEnd: start, movedTo: movedToFirst}
}

// The bound and the waits of the reads that follow a start past the stream's end are those of the
// session consumers (bus.SessionConsumers.pastStreamEnd).
const (
	pastEndRereadWithin = time.Second
	pastEndRereadFirst  = 50 * time.Millisecond
	pastEndRereadMost   = 200 * time.Millisecond
)

const startReachedByALaterRead = "dispatch delivery: a later read of the stream reached the NATS consumer's start"

// rereadPastEnd is the plan choose makes from the read ends, and when that plan's start lay past
// the end of the read, from the reads of the stream's ends that follow it. One read can trail what
// the stream holds (a slow or new stream leader), and a durable's floor then lies past the last
// sequence that read reports. So it reads again for up to pastEndRereadWithin on the hold's clock,
// waiting pastEndRereadFirst before the first read and doubling the wait to pastEndRereadMost. The
// bound covers the reads too: no read starts once it is spent, each read gets what is left of it,
// and an answer that comes after it is not taken, also one whose context has not yet shown its
// deadline. A read that fails does not end the reads.
//
// Once one read that answered shows that the stream began again (startPlan.beganAgain), the
// answer stays for the reads that follow: the plan starts at the first message of the last read
// that answered (fromTheFirstMessage), also when a later read reaches the start, since the stream
// that later read names is not the one the durable's floor counts. Otherwise a read that reaches
// the start gives the plan choose makes from that read, labeled movedToStart, so a take-over can
// still keep the durable it found; and once the bound is spent with the start still past the end,
// the plan is the one choose made from the last read that answered, which starts at the first
// message that read names (movedToFirst). When ctx ends, it returns ctx's error and no plan, so the
// caller starts nothing.
func (d *heldDurable) rereadPastEnd(ctx context.Context, ends streamEnds, choose func(streamEnds) startPlan, readEnds func(context.Context) (streamEnds, bool)) (startPlan, error) {
	plan := choose(ends)
	start := plan.pastEnd
	if start <= ends.last+1 {
		return plan, nil
	}
	beganAgain, latest := plan.beganAgain, ends
	decided := func(chosen startPlan) startPlan {
		if beganAgain {
			return fromTheFirstMessage(start, latest)
		}
		return chosen
	}
	end := d.holdClock.Now().Add(pastEndRereadWithin)
	pause := pastEndRereadFirst
	for {
		left := end.Sub(d.holdClock.Now())
		if left <= 0 {
			return decided(plan), nil
		}
		if err := d.holdClock.Sleep(ctx, min(pause, left)); err != nil {
			return startPlan{}, err
		}
		if !d.holdClock.Now().Before(end) {
			return decided(plan), nil
		}
		pause = min(2*pause, pastEndRereadMost)
		read, cancel := d.holdClock.WithDeadline(ctx, end)
		later, answered := readEnds(read)
		late := read.Err() != nil || d.holdClock.Now().After(end)
		cancel()
		if err := ctx.Err(); err != nil {
			return startPlan{}, err
		}
		if !answered || late {
			continue
		}
		next := choose(later)
		beganAgain, latest = beganAgain || next.beganAgain, later
		if start <= later.last+1 {
			if beganAgain {
				return decided(next), nil
			}
			d.tuning.log.Info(startReachedByALaterRead, "name", d.name, "start_seq", start, "stream_last_seq", later.last)
			next.movedTo = movedToStart
			return next, nil
		}
		plan = next
	}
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
