//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapsLost = cievents.CIIntakeGapAlertMessage

type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	ackFloor            uint64
	metadataOnly        bool
	consumerCreated     int64
	now                 time.Time
	ruleNow             time.Time
	maxAge              time.Duration
	quiet               bool
	oldest              time.Time
	oldestFound         bool
}

type ciGapFinding struct {
	position         deliverydata.CIPosition
	first            bool
	recreated        bool
	gaps             []deliverydata.CIGap
	recoveryUnknown  string
	recoveryFirstSeq uint64
}

func findCIGaps(stored deliverydata.CIPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	if !reading.now.IsZero() {
		now = reading.now
	}
	if !stored.Stored {
		start := ciPositionStart(reading)
		return ciGapFinding{first: true, position: deliverydata.CIPosition{
			Stored: true, Epoch: reading.epoch, FetchedSeq: start, LastAppliedSeq: start,
			LastAppliedPublishedAt: now, ConsumerCreated: reading.consumerCreated, BehindSince: now,
		}}
	}
	if stored.Epoch != reading.epoch || reading.lastSeq < stored.FetchedSeq {
		start := reading.lastSeq
		if reading.metadataOnly {
			start = ciPositionStart(reading)
		}
		return ciGapFinding{
			recreated: true,
			gaps: []deliverydata.CIGap{{Epoch: stored.Epoch, FirstSeq: stored.FetchedSeq + 1, LastSeq: stored.FetchedSeq + 1,
				Count: 1, From: stored.LastAppliedPublishedAt, To: now, Reason: deliverydata.CIGapStreamRecreated}},
			position: deliverydata.CIPosition{Stored: true, Epoch: reading.epoch, FetchedSeq: start,
				LastAppliedSeq: start, LastAppliedPublishedAt: now, ConsumerCreated: reading.consumerCreated, BehindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	ruleNow := now
	if !reading.ruleNow.IsZero() {
		ruleNow = reading.ruleNow
	}
	createdChanged := stored.ConsumerCreated != 0 && stored.ConsumerCreated != reading.consumerCreated
	tooOld := reading.maxAge > 0 && !stored.BehindSince.IsZero() && ruleNow.Sub(stored.BehindSince) >= reading.maxAge
	if reading.metadataOnly && reading.lastSeq <= stored.LastAppliedSeq {
		tooOld = false
	}
	if !createdChanged && reading.metadataOnly && reading.firstSeq > stored.LastAppliedSeq+1 {
		finding.gaps = append(finding.gaps, deliverydata.CIGap{
			Epoch: stored.Epoch, FirstSeq: stored.LastAppliedSeq + 1, LastSeq: reading.firstSeq - 1,
			Count: 1, From: stored.LastAppliedPublishedAt, To: now, Reason: deliverydata.CIGapRetentionPrefix,
		})
	} else if createdChanged || tooOld {
		seq := stored.FetchedSeq + 1
		from, to := stored.BehindSince, ruleNow.Add(-reading.maxAge)
		reason := deliverydata.CIGapOldestUncommitted
		if createdChanged {
			reason = deliverydata.CIGapConsumerRecreated
			from, to = stored.LastAppliedPublishedAt, now
			if !stored.BehindSince.IsZero() && stored.BehindSince.Before(from) {
				from = stored.BehindSince
			}
		}
		finding.gaps = append(finding.gaps, deliverydata.CIGap{Epoch: stored.Epoch, FirstSeq: seq, LastSeq: seq,
			Count: 1, From: from, To: to, Reason: reason})
	}
	finding.position.ConsumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.BehindSince = now
	} else if reading.oldestFound {
		finding.position.BehindSince = reading.oldest
	}
	return finding
}

func ciPositionStart(reading ciStreamReading) uint64 {
	if reading.metadataOnly {
		// Delivered includes unacknowledged messages from the previous holder. The ACK floor
		// does not advance past an earlier unacknowledged delivery.
		return reading.ackFloor
	}
	if reading.firstSeq > 0 {
		return max(reading.delivered, reading.firstSeq-1)
	}
	return reading.delivered
}

var errCIDurableGone = errors.New("the durable is no longer on the hub")

func watchCIPosition(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []deliverydata.CIGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := deliverystore.ReadCIPosition(ctx, tx, positionKey, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	finding := findCIGaps(stored, reading, now)
	watchLoss := positionKey == bus.DispatchCIDurable || positionKey == bus.DispatchCICopiesPosition
	if !watchLoss {
		finding.gaps = nil
	}
	ackAdvance := !watchLoss && reading.ackFloor > finding.position.LastAppliedSeq
	if ackAdvance {
		finding.position.LastAppliedSeq = reading.ackFloor
		finding.position.FetchedSeq = max(finding.position.FetchedSeq, reading.ackFloor)
		finding.position.LastAppliedPublishedAt = reading.now
	}
	if watchLoss && stored.Stored {
		finding.recoveryUnknown, err = cievents.CaptureCILoss(ctx, tx, bus.DispatchCIDurable, stored.Epoch,
			stored.LastAppliedSeq, stored.LastAppliedPublishedAt, bus.NotificationStreamState{
				Epoch: reading.epoch, FirstSeq: reading.firstSeq, LastSeq: reading.lastSeq, Now: reading.now,
			})
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
			finding.recoveryFirstSeq = stored.LastAppliedSeq + 1
		}
	}
	var counted []deliverydata.CIGap
	// Count and close only the dedicated copy stream's gaps, including its replaced epoch.
	var gapEpochs []int64
	if positionKey == bus.DispatchCICopiesPosition {
		gapEpochs = []int64{reading.epoch}
		if finding.recreated && stored.Epoch != reading.epoch {
			gapEpochs = append(gapEpochs, stored.Epoch)
		}
	}
	if watchLoss {
		inserted, gaps, changed, err := deliverystore.StoreCIGaps(ctx, tx, finding.gaps)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if changed {
			if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		rows, err := deliverystore.CountCIGaps(ctx, tx, now, inserted, gapEpochs)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		counted = append(gaps, rows...)
	}
	if watchLoss && reading.quiet {
		closedAt := reading.now
		if closedAt.IsZero() {
			closedAt = now
		}
		prefixResolved := !reading.metadataOnly || reading.firstSeq <= finding.position.LastAppliedSeq+1
		if err := deliverystore.CloseCIGaps(ctx, tx, closedAt, reading.epoch, prefixResolved, gapEpochs); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if finding.first {
		err = deliverystore.InsertCIPosition(ctx, tx, positionKey, finding.position)
	} else if finding.position != stored {
		err = deliverystore.UpdateCIPosition(ctx, tx, positionKey, finding.position, finding.recreated, ackAdvance)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, counted, tx.Commit(ctx)
}
