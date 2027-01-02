package delivery

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (c *CIIntake) recordReceiptFetch(ctx context.Context, observed ciStreamReading, sentAt time.Time, empty, applied bool, messages []bus.CIMessage) {
	if observed.epoch <= 0 || observed.consumerCreated <= 0 || observed.lastSeq > math.MaxInt64 {
		return
	}
	covered := applied && observed.coversReceipts(empty, messages)
	_, err := c.pool.Exec(ctx, `with recorded as (
		update ci_event_positions set last_receipt_fetch_at = $5,
			covered_through_seq = case when $6 and covered_through_seq <= $4 then $4 else covered_through_seq end,
			covered_at = case when $6 and covered_through_seq <= $4 then $5 else covered_at end
		where durable = $1 and worker = 0 and stream_epoch = $2 and consumer_created = $3
			and (last_receipt_fetch_at is null or last_receipt_fetch_at < $5)
		returning stream_epoch, consumer_created, covered_through_seq, covered_at, last_receipt_fetch_at)
		select pg_notify($7, row_to_json(recorded)::text) from recorded`, c.positionKey, observed.epoch, observed.consumerCreated,
		int64(observed.lastSeq), sentAt, covered, cievents.ReceiptCoverageChannel)
	if err != nil && ctx.Err() == nil {
		c.tuning.log.Error("dispatch ci intake: record receipt fetch coverage", "error", err)
	}
}

func (r ciStreamReading) coversReceipts(empty bool, applied []bus.CIMessage) bool {
	if !r.sameLeader || r.newIdentity || r.ackFloor > r.lastSeq {
		return false
	}
	sequences := make([]uint64, 0, len(applied))
	for _, message := range applied {
		if message.StreamSeq > r.lastSeq {
			return false
		}
		empty = empty || message.NumPending == 0
		sequences = append(sequences, message.StreamSeq)
	}
	if !empty {
		return false
	}
	through := r.ackFloor
	slices.Sort(sequences)
	for _, seq := range sequences {
		if seq > through && seq-through == 1 {
			through = seq
		}
	}
	return through >= r.lastSeq
}
