package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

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

func (c *CIIntake) watch(ctx context.Context, messages ...bus.CIMessage) (ciStreamReading, error) {
	defer c.tuning.runAfterWatch()
	return c.recordPosition(ctx, func(ctx context.Context, stored ciPosition) (reading ciStreamReading, consumer bus.CIConsumerState, err error) {
		bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		defer cancel()
		if c.stream == bus.Stream && c.durable == ciIntakeDurable {
			reading, consumer, err = readCIStream(bounded, c.nats, c.durable, c.open.quiet)
		} else {
			reading, consumer, err = c.readDedicatedCIStream(bounded, messages)
		}
		if err != nil || c.stream != bus.Stream || !stored.stored || stored.epoch < reading.epoch {
			return reading, consumer, err
		}
		_, reading.wentBack, err = c.settleEnd(bounded, stored, reading.answer)
		if reading.oldEnd = errors.Is(err, bus.ErrOldStreamEnd); !reading.oldEnd {
			return reading, consumer, err
		}
		return reading, consumer, nil
	})
}

func (c *CIIntake) recordPosition(ctx context.Context,
	read func(context.Context, ciPosition) (ciStreamReading, bus.CIConsumerState, error),
) (ciStreamReading, error) {
	var consumer bus.CIConsumerState
	var checked ciStreamReading
	var was ciPosition
	finding, recorded, err := watchCIPosition(ctx, c.pool, c.positionKey, func(ctx context.Context, stored ciPosition) (ciStreamReading, error) {
		was = stored
		var err error
		checked, consumer, err = read(ctx, stored)
		return checked, err
	}, time.Now())
	if errors.Is(err, errCIDurableGone) {
		c.gone.Store(true)
		return ciStreamReading{}, err
	}
	if err != nil {
		return ciStreamReading{}, fmt.Errorf("watch the position: %w", err)
	}
	c.epoch.Store(finding.position.epoch)
	checked.newIdentity = finding.first || finding.recreated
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
		return checked, nil
	}
	if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
		cievents.LogCIReceiptWindowIncomplete(c.tuning.log, checked.epoch, finding.recoveryFirstSeq, checked.firstSeq-1)
	} else if finding.recoveryUnknown != "" {
		c.tuning.log.Warn("dispatch ci loss recovery: unknown", "reason", finding.recoveryUnknown,
			"durable", c.durable, "stream_epoch", checked.epoch, "first_retained_seq", checked.firstSeq)
	}
	if len(finding.gaps) > 0 && consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		c.open.forgetLostHandbacks()
	}
	for _, gap := range recorded {
		c.metrics.gapMessages.Add(int64(gap.count))
		c.tuning.log.Error(ciGapsLost, "durable", c.durable, "stream_epoch", gap.epoch, "reason", gap.reason,
			"first_seq", gap.firstSeq, "last_seq", gap.lastSeq, "messages", gap.count,
			"gap_from", gap.from, "gap_to", gap.to, "start_seq", finding.position.fetchedSeq+1)
		if gap.epoch == checked.epoch && gap.lastSeq >= checked.firstSeq {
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
	return checked, nil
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

func (c *CIIntake) readDedicatedCIStream(ctx context.Context, messages []bus.CIMessage) (ciStreamReading, bus.CIConsumerState, error) {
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
	if c.stream == cievidence.ReceiptsStream && !consumer.IsReceiptConsumer() {
		return ciStreamReading{}, consumer, errCIReceiptConsumer
	}
	after, err := c.dedicatedStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the stream's clock: %w", err)
	}
	if after.Epoch != stream.Epoch {
		return ciStreamReading{}, consumer, fmt.Errorf("stream %s changed during its position watch", c.stream)
	}
	reading := ciStreamReading{
		firstSeq: stream.FirstSeq, lastSeq: after.LastSeq, firstTime: stream.FirstTime, lastTime: after.LastTime,
		epoch: stream.Epoch, consumerCreated: consumer.Created, ackFloor: consumer.AckFloorStreamSeq,
		now: stream.Now, ruleNow: after.Now, maxAge: stream.MaxAge, metadataOnly: true, answer: after,
		sameLeader: stream.Leader.Is(after.Leader) && after.LastSeq >= stream.LastSeq,
		quiet:      consumer.NumPending == 0 && consumer.NumAckPending == 0 && c.open.quiet(),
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
	return reading, consumer, nil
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
	_, err := c.recordPosition(ctx, func(_ context.Context, stored ciPosition) (ciStreamReading, bus.CIConsumerState, error) {
		if stored != position {
			return ciStreamReading{}, bus.CIConsumerState{}, fmt.Errorf("the position is %d, and the start %d was chosen for %d", stored.fetchedSeq, start, position.fetchedSeq)
		}
		return ciStreamReading{
			firstSeq: stream.FirstSeq, lastSeq: stream.LastSeq, epoch: stream.Epoch, now: stream.Now,
			metadataOnly: true, ackFloor: start - 1, wentBack: true,
		}, bus.CIConsumerState{}, nil
	})
	return err
}
