package delivery

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type ciStreamReads interface {
	NotificationStreamInfo(ctx context.Context) (bus.NotificationStreamState, error)
	CIConsumerInfo(ctx context.Context, durable string) (bus.CIConsumerState, error)
	FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (time.Time, bool, error)
}

func readCIStream(ctx context.Context, hub ciStreamReads, durable string, quiet func() bool) (ciStreamReading, bus.CIConsumerState, error) {
	stream, err := hub.NotificationStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, bus.CIConsumerState{}, fmt.Errorf("read the stream: %w", err)
	}
	consumer, err := hub.CIConsumerInfo(ctx, durable)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the durable: %w", err)
	}
	if !consumer.Exists {
		return ciStreamReading{}, consumer, errCIDurableGone
	}
	isQuiet := consumer.NumPending == 0 && consumer.NumAckPending == 0 && quiet()
	var oldest time.Time
	var found bool
	if !isQuiet {
		oldest, found, err = hub.FirstStoredAfter(ctx, consumer.AckFloorStreamSeq, contracts.DispatchCIFilterSubjects())
		if err != nil {
			return ciStreamReading{}, consumer, fmt.Errorf("read oldest pending message: %w", err)
		}
	}
	after, err := hub.NotificationStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the stream's clock: %w", err)
	}
	if after.Epoch != 0 && after.Epoch != stream.Epoch {
		return ciStreamReading{}, consumer, fmt.Errorf("the notification stream changed during its position watch")
	}
	return ciStreamReading{
		firstSeq: stream.FirstSeq, lastSeq: stream.LastSeq, firstTime: stream.FirstTime, lastTime: stream.LastTime,
		epoch: stream.Epoch, delivered: consumer.DeliveredStreamSeq, consumerCreated: consumer.Created,
		now: stream.Now, ruleNow: after.Now, maxAge: stream.MaxAge, quiet: isQuiet, oldest: oldest, oldestFound: found,
		answer: stream,
	}, consumer, nil
}

// watch judges messages only as the delivery of the consumer that from, the read before their
// fetch, named.
func (c *CIIntake) watch(ctx context.Context, from ciConsumerRead, messages ...bus.CIMessage) error {
	defer c.tuning.runAfterWatch()
	read := func(ctx context.Context, stored ciPosition) (reading ciStreamReading, consumer bus.CIConsumerState, err error) {
		bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		defer cancel()
		if c.stream == bus.Stream && c.durable == ciIntakeDurable {
			reading, consumer, err = readCIStream(bounded, c.nats, c.durable, c.open.quiet)
		} else {
			reading, consumer, err = c.readDedicatedCIStream(bounded, from, messages)
			if err == nil && c.positionKey == bus.DispatchCICopiesPosition {
				reading.confirmedAbsent, err = c.readCopyGapAbsence(bounded, reading)
			}
		}
		if err != nil || c.stream != bus.Stream || !stored.stored || stored.epoch < reading.epoch {
			return reading, consumer, err
		}
		_, reading.wentBack, err = c.settleEnd(bounded, stored, reading.answer)
		if reading.oldEnd = errors.Is(err, bus.ErrOldStreamEnd); !reading.oldEnd {
			return reading, consumer, err
		}
		return reading, consumer, nil
	}
	if c.positionKey == bus.DispatchCICopiesPosition {
		// Read and check the broker before taking the lane lock. The transaction judges the
		// deliveries again against the position it locks and uses only the confirmed sequences.
		reading, consumer, err := read(ctx, ciPosition{})
		read = func(context.Context, ciPosition) (ciStreamReading, bus.CIConsumerState, error) {
			return reading, consumer, err
		}
	}
	err := c.recordPosition(ctx, read)
	if err != nil && !errors.Is(err, errCIDurableGone) {
		c.keepUnjudged(from, messages)
	}
	return err
}

func (c *CIIntake) recordPosition(ctx context.Context,
	read func(context.Context, ciPosition) (ciStreamReading, bus.CIConsumerState, error),
) error {
	var consumer bus.CIConsumerState
	var checked ciStreamReading
	var was ciPosition
	memory := ciLaneMemory{frontier: c.frontier, carry: c.unsaved, held: c.jumps}
	finding, recorded, err := watchCIPositionAs(ctx, c.pool, c.positionKey, c.ciLaneWriter(), memory, func(ctx context.Context, stored ciPosition) (ciStreamReading, error) {
		was = stored
		var err error
		checked, consumer, err = read(ctx, stored)
		return checked, err
	}, time.Now())
	if errors.Is(err, errCIDurableGone) {
		c.gone.Store(true)
		return err
	}
	if err != nil {
		if proved := ciProvedGaps(finding.gaps); len(proved) > 0 {
			c.unsaved = proved
		}
		return fmt.Errorf("watch the position: %w", err)
	}
	c.unsaved, c.unjudged, c.unjudgedOf, c.jumps = nil, nil, ciDeliveryFrontier{}, finding.held
	c.epoch.Store(finding.position.epoch)
	c.frontier = finding.frontier
	if checked.wentBack {
		c.oldEnd.Forget()
	}
	if finding.recreated {
		c.open.clear()
		if c.stream == bus.Stream && len(recorded) == 0 {
			c.tuning.log.Error("dispatch ci intake: the stream lost messages that the intake fetched or was created again; the intake goes on at start_seq",
				"durable", c.durable, "fetched_seq", was.fetchedSeq, "stream_epoch", checked.epoch, "stream_last_seq", checked.lastSeq,
				"start_seq", finding.position.fetchedSeq+1)
		}
	}
	if c.replayer == nil {
		return nil
	}
	for _, window := range finding.incomplete {
		cievents.LogCIReceiptWindowIncomplete(c.tuning.log, window.epoch, window.first, window.last)
	}
	if finding.recoveryUnknown != "" {
		c.tuning.log.Warn("dispatch ci loss recovery: unknown", "reason", finding.recoveryUnknown,
			"durable", c.durable, "stream_epoch", checked.epoch, "first_retained_seq", checked.firstSeq)
	}
	if finding.unattributed > 0 {
		c.metrics.gapUnproved.Add(int64(finding.unattributed), [2]string{"durable", c.durable}, [2]string{"reason", finding.unattributedReason})
		c.metrics.unprovedOpen.mark(c.durable, finding.unattributedReason)
		c.tuning.log.Error(ciJumpUnproved, "durable", c.durable, "stream_epoch", checked.epoch, "reason", finding.unattributedReason,
			"jumps", finding.unattributed, "delivered_seq", finding.frontier.seq, "delivered_consumer_seq", finding.frontier.consumerSeq)
	}
	c.forgetSettledHandbacks(finding, consumer)
	for _, gap := range recorded {
		c.metrics.gapCopies.Add(int64(gap.count))
		if gap.unknownExtent {
			c.metrics.gapUnknown.Add(1)
		}
		c.tuning.log.Error(ciGapsLost, "durable", c.durable, "stream_epoch", gap.epoch, "reason", gap.reason,
			"first_seq", gap.firstSeq, "last_seq", gap.lastSeq, "copies", gap.count, "unknown_extent", gap.unknownExtent,
			"proved", gap.proved, "gap_from", gap.from, "gap_to", gap.to, "start_seq", finding.position.fetchedSeq+1)
		if !gap.proved && gap.epoch == checked.epoch && gap.lastSeq >= checked.firstSeq {
			c.tuning.log.Warn("dispatch ci loss recovery: unknown", "reason", "interior_gap_unproved",
				"stream_epoch", checked.epoch, "first_seq", gap.firstSeq, "last_seq", gap.lastSeq)
		}
	}
	c.metrics.lag.Set(int64(consumer.NumPending))
	oldest := int64(0)
	if !checked.quiet && !finding.position.behindSince.IsZero() {
		oldest = max(0, int64(checked.now.Sub(finding.position.behindSince)/time.Second))
	}
	c.metrics.oldestPending.Set(oldest)
	return nil
}

// forgetSettledHandbacks forgets the copies this lane handed back that a committed watch settled.
// On the copy lane, a copy still listed as handed back starts the next quiet tail, so the lane
// forgets only the copies a measured row of the epoch it read names: a row of another span, a held
// jump that came due or a proof elsewhere, leaves the copy to start the tail once the stream passes
// it. The other lanes forget every one once a row is recorded while the broker holds nothing for
// any reader, as before.
func (c *CIIntake) forgetSettledHandbacks(finding ciGapFinding, consumer bus.CIConsumerState) {
	if c.stream != cievidence.CopiesStream {
		if len(finding.gaps) > 0 && consumer.NumPending == 0 && consumer.NumAckPending == 0 {
			c.open.forgetLostHandbacks()
		}
		return
	}
	var spans [][2]uint64
	for _, gap := range finding.gaps {
		if gap.epoch == finding.position.epoch && gap.measured() && gap.firstSeq <= gap.lastSeq {
			spans = append(spans, [2]uint64{gap.firstSeq, gap.lastSeq})
		}
	}
	c.open.forgetHandbacksNamed(spans)
}

func (c *CIIntake) dedicatedStreamInfo(ctx context.Context) (bus.NotificationStreamState, error) {
	stream, err := c.nats.CIStreamInfo(ctx, c.stream)
	if err == nil && !stream.FromLeader && c.stream != bus.Stream {
		err = bus.ErrNotFromLeader
	}
	if err != nil {
		return bus.NotificationStreamState{}, fmt.Errorf("read stream %s: %w", c.stream, err)
	}
	return stream, nil
}

func (c *CIIntake) readDedicatedCIStream(ctx context.Context, from ciConsumerRead, messages []bus.CIMessage) (ciStreamReading, bus.CIConsumerState, error) {
	c.tuning.runBeforeRead(len(messages))
	stream, err := c.dedicatedStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, bus.CIConsumerState{}, err
	}
	consumer, err := c.nats.CIConsumerInfoOn(ctx, c.stream, c.durable)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the durable: %w", err)
	}
	if !consumer.Exists {
		return ciStreamReading{}, consumer, errCIDurableGone
	}
	covers := ciConsumerCoversStream(consumer.Config, stream.Subjects)
	// Kept even when a later read fails: the next fetch comes from this consumer.
	c.seen = ciConsumerRead{of: ciDeliveryFrontier{epoch: stream.Epoch, created: consumer.Created},
		covers: c.stream == cievidence.CopiesStream && covers}
	var after bus.NotificationStreamState
	err = c.tuning.runBeforeClock(consumer.Created)
	if err == nil {
		after, err = c.dedicatedStreamInfo(ctx)
	}
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the stream's clock: %w", err)
	}
	if after.Epoch != stream.Epoch {
		return ciStreamReading{}, consumer, fmt.Errorf("stream %s changed during its position watch", c.stream)
	}
	var corroboratedFirst uint64
	if c.stream == cievidence.CopiesStream && validCopyStreamPosition(stream) && validCopyStreamPosition(after) {
		corroboratedFirst = min(stream.FirstSeq, after.FirstSeq)
	}
	stream.FirstSeq = c.tuning.readStreamFirst(stream.FirstSeq)
	reading := ciStreamReading{
		firstSeq: stream.FirstSeq, lastSeq: after.LastSeq, firstTime: stream.FirstTime, lastTime: after.LastTime,
		epoch: stream.Epoch, consumerCreated: consumer.Created, ackFloor: consumer.AckFloorStreamSeq,
		delivered: consumer.DeliveredStreamSeq,
		now:       stream.Now, ruleNow: after.Now, maxAge: stream.MaxAge, metadataOnly: true,
		corroboratedFirst: corroboratedFirst,
		answer:            after,
		proveLoss:         c.stream == cievidence.CopiesStream,
		filterCovers:      covers,
		startsAtFirst:     consumer.Config.DeliverPolicy == natsgo.DeliverAllPolicy,
		// Counted after the consumer read: an acknowledgement since then only makes this larger.
		othersPending: uint64(consumer.NumAckPending) > uint64(len(messages)+c.open.unacknowledged()),
	}
	// With nothing held for any reader, a copy this lane still lists as handed back for a retry
	// was applied by another reader or left the stream: the list does not keep the durable from
	// being quiet, and the first such copy starts a tail the stream has passed. The earliest
	// publish time of those copies bounds the tail from below (lostFromPublished).
	if consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		reading.quiet, reading.lostFrom, reading.lostFromPublished = c.open.quietButHandedBack()
	}
	// A replacement keeps the durable's name, so the batch is this consumer's delivery only if
	// the read before its fetch named the same consumer. A filter that changed between the two
	// reads leaves the batch that consumer's, but judged as a narrowed one: its jumps prove
	// nothing, and are held and recorded as such.
	if from.of == c.seen.of {
		reading.deliveries = ciDeliveriesOf(messages)
		reading.filterCovers = reading.filterCovers && from.covers
	}
	if c.stream == cievidence.CopiesStream && !reading.quiet {
		next := consumer.AckFloorStreamSeq + 1
		reading.oldest = c.open.publishedAt(next)
		if reading.oldest.IsZero() {
			for _, msg := range messages {
				if msg.StreamSeq == next {
					reading.oldest = msg.Published
					break
				}
			}
		}
		if reading.oldest.IsZero() && stream.FirstSeq == next {
			reading.oldest = stream.FirstTime
		}
		reading.oldestFound = !reading.oldest.IsZero()
	}
	return c.withUnjudged(reading), consumer, nil
}

func validCopyStreamPosition(stream bus.NotificationStreamState) bool {
	return stream.Epoch > 0 && stream.FirstSeq > 0 && stream.FirstSeq <= math.MaxInt64 &&
		stream.LastSeq >= stream.FirstSeq-1 && stream.LastSeq <= math.MaxInt64 && !stream.Now.IsZero()
}

// ciConsumerCoversStream reports whether the consumer delivers every message the stream stores:
// its filters are the stream's whole subject set, and its delivery policy starts somewhere and
// then passes nothing over. A consumer that covers less jumps over copies the stream still holds,
// so no jump of it proves a loss.
func ciConsumerCoversStream(consumer natsgo.ConsumerConfig, subjects []string) bool {
	switch consumer.DeliverPolicy {
	case natsgo.DeliverAllPolicy, natsgo.DeliverNewPolicy, natsgo.DeliverByStartSequencePolicy, natsgo.DeliverByStartTimePolicy:
	default:
		return false
	}
	filters := slices.Clone(consumer.FilterSubjects)
	if consumer.FilterSubject != "" {
		filters = append(filters, consumer.FilterSubject)
	}
	if len(filters) == 0 || len(subjects) == 0 {
		return false
	}
	slices.Sort(filters)
	return slices.Equal(slices.Compact(filters), slices.Sorted(slices.Values(subjects)))
}

// ciProvedGaps are the losses the durable's own deliveries proved. A watch whose commit failed
// keeps them: the deliveries that proved them are gone, so a later watch cannot find them again.
func ciProvedGaps(gaps []ciGap) []ciGap {
	var proved []ciGap
	for _, gap := range gaps {
		if gap.proved {
			proved = append(proved, gap)
		}
	}
	return proved
}

// ciConsumerRead is the stream and the consumer one read of the broker named, and whether that
// consumer's deliveries can prove a loss: on the copy lane, with the whole stream's subjects.
type ciConsumerRead struct {
	of     ciDeliveryFrontier
	covers bool
}

// attributed reports whether the batch fetched after from is the delivery of the consumer the last
// read named. The copy lane hands an unnamed batch back, as it does one from a recreated stream:
// the consumer that holds the name now delivers what the stream still holds, and its first
// delivery proves the rest lost from its own start.
func (c *CIIntake) attributed(from ciConsumerRead) bool {
	return c.stream != cievidence.CopiesStream || c.seen.of == from.of
}

// keepUnjudged holds the deliveries of a watch that failed before it could judge them. The broker
// redelivers them under new consumer sequences, which prove nothing, so the next watch of the same
// stream and consumer judges these records again. The records are the batch fetched after from,
// the read before the fetch, held under the consumer from names, and only while that consumer
// covers the whole stream: a delivery seen under a narrower consumer proves nothing, then or
// later. A later read that names another consumer leaves the batch without a known consumer, so
// the lane keeps nothing and no later delivery is judged against it.
func (c *CIIntake) keepUnjudged(from ciConsumerRead, messages []bus.CIMessage) {
	if c.seen != from {
		c.unjudged, c.unjudgedOf = nil, ciDeliveryFrontier{}
		return
	}
	if from.of.epoch == 0 || !from.covers {
		return
	}
	if c.unjudgedOf != from.of {
		c.unjudged = nil
	}
	for _, delivery := range ciDeliveriesOf(messages) {
		if !slices.Contains(c.unjudged, delivery) {
			c.unjudged = append(c.unjudged, delivery)
		}
	}
	c.unjudgedOf = from.of
}

// ciDeliveriesOf is what the durable reported about each message of one fetch.
func ciDeliveriesOf(messages []bus.CIMessage) []ciDelivery {
	deliveries := make([]ciDelivery, 0, len(messages))
	for _, msg := range messages {
		deliveries = append(deliveries, ciDelivery{seq: msg.StreamSeq, consumerSeq: msg.ConsumerSeq,
			published: msg.Published, redelivered: msg.NumDelivered > 1})
	}
	return deliveries
}

// withUnjudged adds the deliveries an earlier watch of this stream and consumer could not judge.
func (c *CIIntake) withUnjudged(reading ciStreamReading) ciStreamReading {
	if c.unjudgedOf != (ciDeliveryFrontier{epoch: reading.epoch, created: reading.consumerCreated}) {
		return reading
	}
	held := slices.Clone(c.unjudged)
	for _, delivery := range reading.deliveries {
		if !slices.Contains(held, delivery) {
			held = append(held, delivery)
		}
	}
	reading.deliveries = held
	return reading
}

func (c *CIIntake) settleEnd(ctx context.Context, position ciPosition, stream bus.NotificationStreamState) (start uint64, wentBack bool, err error) {
	place := bus.StreamPlace{Start: position.fetchedSeq + 1, Handed: position.fetchedSeq, Epoch: position.epoch}
	start, wentBack, err = c.oldEnd.StartAt(ctx, place, stream, c.nats.MessageStoredAt)
	if errors.Is(err, bus.ErrOldStreamEnd) && c.oldEnd.due(c.tuning.now()) {
		c.tuning.log.Error("dispatch ci intake: NATS names an end of the stream before what the intake fetched; the intake changes no position and asks again",
			"durable", c.durable, "fetched_seq", position.fetchedSeq, "stream_last_seq", stream.LastSeq, "answered_at", stream.Now, "error", err)
	}
	return start, wentBack, err
}

func (c *CIIntake) recordWentBack(ctx context.Context, position ciPosition, start uint64, stream bus.NotificationStreamState) error {
	return c.recordPosition(ctx, func(_ context.Context, stored ciPosition) (ciStreamReading, bus.CIConsumerState, error) {
		if stored != position {
			return ciStreamReading{}, bus.CIConsumerState{}, fmt.Errorf("the position is %d, and the start %d was chosen for %d", stored.fetchedSeq, start, position.fetchedSeq)
		}
		return ciStreamReading{
			firstSeq: stream.FirstSeq, lastSeq: stream.LastSeq, epoch: stream.Epoch, now: stream.Now,
			metadataOnly: true, ackFloor: start - 1, wentBack: true,
		}, bus.CIConsumerState{}, nil
	})
}
