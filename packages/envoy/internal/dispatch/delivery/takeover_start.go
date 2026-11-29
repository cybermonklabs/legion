package delivery

import (
	"context"
	"slices"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// A take-over's start: where an intake creates its durable, or whether it keeps it instead, the
// rules that decide it (takeOverStart for a durable that exists, createStart for one that does not,
// withinStream for both), the config a durable it keeps is updated to (keptConfig) and the one read
// of the stream they need (readStreamEnds). The rules are pure functions of what the server
// reported, so TestATakeOverStartsAtTheFloorRuleOrTheTip holds each row of the starts without a
// server, TestATakeOverAfterAFirstDeliveryLeftUnsettledDeliversAtMostTheInFlightWindowAgain holds
// the keep on one, and the read is the one place a take-over learns the stream's ends, so
// TestATakeOverOfADurableThatDeliveredNothingStartsAfterTheStreamsLastMessage fails when that read
// answers nothing.

// streamEnds is the stream's first and last sequence, as one read of it answered (readStreamEnds).
// A stream that has stored nothing reports 0 for both.
type streamEnds struct {
	first, last uint64
}

// readStreamEnds reads the stream's ends for one take-over, and answers false, having logged why,
// when the read failed: the take-over then stops, and the next attempt makes it again. A read lost
// with its connection is sent again at once, as the take-over's read of the durable is (readHeld).
// It is read after the durable's own state (takeOver), so a sequence the durable reports is never
// past the stream's end because this read came too early: one that lies past the end does so
// because the stream was cut or created again (withinStream). That is why one read is enough here,
// where the session consumers read the stream a second time when a start lies past the end of a
// read they joined before the consumer's (bus.SessionConsumers' pastStreamEnd).
func (d *heldDurable) readStreamEnds(ctx context.Context) (streamEnds, bool) {
	stream, err := readHeld(ctx, d, "NATS stream read", func(call context.Context) (*natsgo.StreamInfo, error) {
		return d.nats.JS().StreamInfo(bus.Stream, natsgo.Context(call))
	})
	if err != nil {
		d.tuning.log.Error("dispatch delivery: read the stream's ends to take NATS consumer over", "name", d.name, "error", err)
		return streamEnds{}, false
	}
	return streamEnds{first: stream.State.FirstSeq, last: stream.State.LastSeq}, true
}

// startPlan is the stream sequence a take-over creates the durable at, and pastEnd the start the
// rules first read when that one lay past the stream's end and was moved back (withinStream), 0
// when none was. finishTakeOver logs that move at ERROR once the create has succeeded. keep asks
// for the durable to be kept rather than created again (takeOverStart), which the take-over does
// where it can keep it: no subscriber is bound to it and an update can move its config (takeOver,
// keptConfig). start is then still the sequence after the durable's ack floor: where a take-over
// that cannot keep it creates it again, and where a kept durable is created again if it is lost.
type startPlan struct {
	start, pastEnd uint64
	keep           bool
}

// takeOverConfig is the config a take-over recreates the durable deployed describes with: the
// deployed config when a newer build stamped it with a higher generation, this build's (wanted)
// otherwise, on a fresh deliver subject, starting at start (takeOverStart). The take-over records
// that start in its hold's token before it deletes the durable, and finishTakeOver says what a
// create that fails after the delete leaves behind. The deployed metadata keeps its own keys and
// drops the ones nats-server sets itself (the `_nats.` prefix), which the server sets again on
// create.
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

// keptConfig is the config a take-over that keeps the durable deployed (takeOverStart) updates it
// to: takeOverConfig's choice between the deployed config, when a newer build stamped it with a
// higher generation, and this build's (wanted), on a fresh deliver subject, with the deployed
// durable's own DeliverPolicy, OptStartSeq and OptStartTime, which nats-server refuses to change in
// an update (checkNewConsumerConfig, server/consumer.go v2.15.1). ok is false unless deployed is a
// push durable and the config agrees with it on every other field an update cannot change --
// AckPolicy, ReplayPolicy, Heartbeat, FlowControl, MaxWaiting, MemoryStorage -- and on the ones
// that change what the durable delivers: DeliverGroup, FilterSubject and FilterSubjects. A durable
// for which it is false is created again at its floor (takeOver).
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

// takeOverStart is where a take-over starts the durable deployed, ends being the stream's, and
// whether it keeps the durable rather than creating it again there (keep). With createStart, for a
// durable that does not exist, it is where the intakes' start rules are written.
//
// The bound it keeps on the messages a take-over delivers to the new holder again, of those the
// durable had delivered to the holder before it, is per durable. A durable created again at its
// floor delivers again every message it was delivered past that floor, and this rule creates it
// again there only where it was delivered at most intakeMaxAckPending stream sequences past its
// floor, so at most that many stream sequences' worth. A durable this rule keeps delivers again
// at most its own MaxAckPending of the messages it had not had acknowledged:
// intakeMaxAckPending (4) for the events durable (deliveryConsumerConfig), jobMaxAckPending (64)
// for the jobs durable (jobConsumerConfig) and stateMaxAckPending (256) for the Legion state
// durable (legion's consumerConfig). It does not hold where the take-over cannot keep a durable
// this rule keeps -- one whose config an update cannot move is created again at its floor
// (takeOver, keptConfig) -- nor where the stream was cut or created again below what the durable
// was delivered (below). Nor does it hold for a network split, which repeats every message above
// the floor. A take-over of a holder cut off rather than stopped or killed, whose connection the
// server still holds, finds the durable still bound to that holder's subject, which nats-server
// refuses to move (takeOver), so it creates the durable again at the floor plus one. It delivers
// again every message above the floor, however far past the floor the holder had been delivered,
// and none at or below it, and it replaces the holder within intakeHoldTTL plus one
// durableBindInterval of the holder's last renewal, the bound held_durable.go states for a holder
// that dies (TestATakeOverOfACutOffHolderDeliversAgainOnlyWhatLiesAboveItsFloor).
//
// A durable with an ack floor starts right after it, the floor the session consumers read
// (bus.AckFloor, over consumerPosition): created again there, the durable redelivers at once every
// message the durable had not acknowledged -- what a dead holder had been handed, what a stopped
// one handed back, what a handler handed back with a delay (intakeDelivery.handBackOwn) -- and
// skips nothing (TestAnAbandonedHoldersMessagesReachTheStandbyWithinTheHoldsLapse, and
// TestATakeOverWhoseCreateFailsCreatesTheDurableAtItsFloorOnTheNextAttempt for a create retried).
// The ack floor stays below the oldest message not acknowledged, since the server moves it only in
// delivery order, so a durable created again at it also delivers again every message after that
// one that the durable had acknowledged: what it was delivered past its floor, at most
// intakeMaxAckPending where this rule is kept. One message left unsettled holds the floor for as
// long as it is -- a message a handler still works on, and one handed back with a delay, for a
// bounded time: an envelope whose head row was not stored for headWriteMaxDeliveries deliveries,
// and a Legion state message that holds its project's owed read for the time legion's
// stateMaxHolds bounds, past which that bound names one case -- while the durable goes on
// delivering the messages after it, up to its MaxAckPending at a time, and having them
// acknowledged.
// That rule reads the floor the server reports as it is, even below the durable's own start after
// a one-copy stream lost data, so the messages the stream stores after the loss are delivered.
// And it reads nats-server v2.10.29's fresh consumer, which reports both ack floors as 0 until its
// first ack, as acked up to the sequence before its start
// (docs/solutions/envoy/a-fresh-jetstream-consumer-reports-ack-floor-0-so-create-it-at-a-start-sequence-INFRA-594.md):
// read as it is, that floor would restart the durable at the stream's first message and hand the
// new holder the whole retained stream. That is why every create here names an explicit start
// (takeOver, startingAt) rather than leaving DeliverNew to the server: a durable with no start
// sequence has no start for the rule to read. nats-server v2.15.1 reports a fresh consumer's
// delivered stream sequence and ack floor as the sequence before its start (server/consumer.go
// v2.15.1, lines 3594 and 6478), so a test on it sees no difference from that term.
//
// A durable that delivers from the stream's first message (DeliverAll), records no start of its
// own and, by its own consumer counts, was delivered nothing and acknowledged nothing
// (startsAtTheTip) starts after the stream's last message, as a first create does. That is a
// durable a build before this one created with no start sequence -- the events durable of
// generation 1 above all -- which no process bound: every message the stream holds reached it with
// nobody reading, and the floor rule would hand the new holder all of them. Its stream counts
// cannot say so, since a DeliverAll consumer starts at the stream's first sequence (line 6383) and
// reports the sequence before it as delivered: 0 on a stream whose first message is 1, and more
// once the first messages have aged out. A DeliverNew durable with no start of its own -- the jobs
// durable as main and the build before holds create it when it is absent -- starts at the
// stream's next message when it is created, and the server reports the sequence before that as
// delivered, so the floor rule starts it there again, and the job events stored since its create,
// which those builds deliver, are delivered.
//
// A durable delivered more than intakeMaxAckPending stream sequences past its floor is kept: the
// take-over updates it to keptConfig's config on a fresh deliver subject, and it keeps its
// acknowledgement state (takeOver, keptConfig). The server then delivers again only what the
// durable still owes, the messages it delivered and has not had acknowledged -- at most its
// MaxAckPending, and never more than a create at its floor would deliver again, since each lies
// past the floor -- and nothing it had acknowledged
// (TestATakeOverAfterAFirstDeliveryLeftUnsettledDeliversAtMostTheInFlightWindowAgain).
// start is still the sequence after its floor: where the durable is created again if it is lost
// (heldDurable.resumeAt). A durable that starts at the tip is never kept, nor one whose start lies
// past the stream's end, nor one whose delivered stream sequence lies past the stream's last, which
// a stream cut or created again below it leaves where the server has not reconciled the durable
// with it: kept, it would deliver nothing the stream stores until the stream passed that sequence,
// as one created past the end would (withinStream), where one created again at its floor, moved
// back to the stream's first message when the floor lies past the end too, is delivered what the
// stream holds.
//
// A start past the stream's end is moved back to the first message the stream holds
// (withinStream).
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

// createStart is where a take-over creates a durable that does not exist, recorded being the start
// the hold's token records (intakeHoldToken) and ends the stream's: after the stream's last message
// when the token records none, as a first create does, and otherwise at that start, which a take-over
// that did not create the durable again or a check that found it lost (check) recorded, moved back
// to the first message the stream holds when it lies past the stream's end (withinStream).
func createStart(recorded uint64, ends streamEnds) startPlan {
	if recorded == 0 {
		return startPlan{start: ends.last + 1}
	}
	return withinStream(recorded, ends)
}

// withinStream is start, or, when start lies past the sequence after the stream's last, the first
// message the stream holds, as the session consumers move a start (bus.SessionConsumers'
// pastStreamEnd and firstStart): the stream's sequence fell below the start, because the stream
// was cut or created again, and a durable created past the end would deliver nothing until the
// stream passed its start, since nats-server moves a start back from past the end only when none is
// named. A stream that has stored nothing reports a first sequence of 0, which no consumer starts
// at, so the start is then 1.
func withinStream(start uint64, ends streamEnds) startPlan {
	if start <= ends.last+1 {
		return startPlan{start: start}
	}
	return startPlan{start: min(max(ends.first, 1), ends.last+1), pastEnd: start}
}

// startsAtTheTip reports whether a take-over starts deployed after the stream's last message
// (takeOverStart): it delivers from the stream's first message (DeliverAll), records no start
// sequence, and deliveredNothing holds of it.
func startsAtTheTip(deployed *natsgo.ConsumerInfo) bool {
	return deployed.Config.DeliverPolicy == natsgo.DeliverAllPolicy && deployed.Config.OptStartSeq == 0 &&
		deliveredNothing(deployed)
}

// deliveredNothing reports whether, by the durable's own consumer counts, which start at 0 at
// every create, it has been delivered nothing and acknowledged nothing. Its stream sequences cannot
// say so: the server reports the sequence before its start for both (takeOverStart).
func deliveredNothing(info *natsgo.ConsumerInfo) bool {
	return info.Delivered.Consumer == 0 && info.AckFloor.Consumer == 0
}

// consumerPosition is what bus.AckFloor reads of info.
func consumerPosition(info *natsgo.ConsumerInfo) bus.ConsumerPosition {
	return bus.ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	}
}

// startingAt is config delivering from stream sequence start on.
func startingAt(config natsgo.ConsumerConfig, start uint64) natsgo.ConsumerConfig {
	config.DeliverPolicy = natsgo.DeliverByStartSequencePolicy
	config.OptStartSeq = start
	return config
}
