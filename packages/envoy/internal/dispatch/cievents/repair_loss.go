package cievents

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	lossReceiptScanLimit = 128
	lossRangesPerPass    = 8
)

// CIIntakeGapAlertMessage is the ERROR message matched by dispatch-ci-intake-gap.
const CIIntakeGapAlertMessage = "dispatch ci intake: messages left the stream before Dispatch read them"

const CIReceiptWindowIncomplete = "receipt_window_incomplete"

// LogCIReceiptWindowIncomplete reports a proven prefix whose receipt coverage
// is unknown. Call only after the durable cursor first records that outcome.
func LogCIReceiptWindowIncomplete(log *slog.Logger, epoch int64, first, last uint64) {
	log.Error(CIIntakeGapAlertMessage, "durable", bus.DispatchCIDurable, "reason", CIReceiptWindowIncomplete,
		"stream_epoch", epoch, "first_seq", first, "last_seq", last)
}

// The two copy consumers use the same broker durable name on different streams,
// but their database positions must not share a row during the cutover.
func copyPositionKey(stream string) string {
	if stream == bus.Stream {
		return bus.DispatchCIDurable
	}
	return bus.DispatchCICopiesPosition
}

// CaptureCILoss runs under the intake's position lock, before the intake can
// advance that checkpoint. Only retained, unapplied receipts can name recovery
// work in the lost raw sequence range.
func CaptureCILoss(ctx context.Context, tx pgx.Tx, durable string, epoch int64, applied uint64, appliedAt time.Time,
	stream bus.NotificationStreamState) (unknown string, err error) {
	if durable != bus.DispatchCIDurable || epoch == 0 {
		return "", nil
	}
	if stream.Epoch != epoch {
		return "stream_identity_changed", nil
	}
	if applied >= math.MaxInt64 {
		return "stream_position_unreadable", nil
	}
	if stream.FirstSeq <= applied+1 {
		return "", nil
	}
	if stream.FirstSeq > math.MaxInt64 || stream.LastSeq > math.MaxInt64 || stream.LastSeq < stream.FirstSeq-1 {
		return "stream_position_unreadable", nil
	}
	phase := "waiting"
	if appliedAt.IsZero() || stream.Now.IsZero() || appliedAt.After(stream.Now) ||
		!appliedAt.After(stream.Now.Add(-contracts.GitHubCIReceiptTTL)) {
		phase, unknown = "unknown", CIReceiptWindowIncomplete
	}
	tag, err := tx.Exec(ctx, `with previous as materialized (
		select id from ci_loss_recovery
		where $7 = 'unknown' and stream_epoch=$1 and first_seq=$2 and phase=$7 and unknown_reason=$8
		order by last_seq desc limit 1
	), extended as (
		update ci_loss_recovery set last_seq=$3, retained_through=greatest(retained_through,$4)
		where id=(select id from previous) and last_seq < $3
			and not exists (select 1 from ci_loss_recovery where (stream_epoch,first_seq,last_seq)=($1,$2,$3))
	)
	insert into ci_loss_recovery
		(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
	select $1,$2,$3,$4,$5,$6,$7,$8 where not exists (select 1 from previous)
	on conflict (stream_epoch, first_seq, last_seq) do nothing`,
		epoch, int64(applied+1), int64(stream.FirstSeq-1), int64(stream.LastSeq), appliedAt, stream.Now, phase, unknown)
	if err != nil || tag.RowsAffected() == 0 {
		return "", err
	}
	return unknown, nil
}

type lossCursor struct {
	id, epoch, first, last, watermark  int64
	earliest, observed, receiptThrough time.Time
	receiptEpoch                       int64
	after                              lossPosition
}

type lossPosition struct {
	raw, receipt int64
	guid         string
}

type lossReceipt struct {
	receiptDebt
	skippable bool
}

const pendingLossRanges = `select id, stream_epoch, first_seq, last_seq, retained_through,
	earliest_at, observed_at, after_raw, after_receipt, after_guid,
	coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch from ci_loss_recovery
	where phase in ('waiting', 'ready') order by checked_at, id limit $1`

type lossReceiptPass struct {
	processed, started int
}

// The operator records a gap before issuing the purge. Only use a recorded
// range after the copy stream confirms the entire range has left its prefix.
// This also finds purges committed before this intake created its checkpoint.
const uncapturedPurgeGaps = `from ci_event_gaps g
	where g.operator_purge and g.first_seq > 0 and g.last_seq >= g.first_seq
	and not exists (select 1 from ci_loss_recovery l where
		(l.stream_epoch,l.first_seq,l.last_seq) = (g.stream_epoch,g.first_seq,g.last_seq))`

func (s *RepairStep) captureRecordedPurges(ctx context.Context, stream bus.NotificationStreamState) error {
	if stream.FirstSeq <= 1 || stream.FirstSeq > math.MaxInt64 || stream.LastSeq > math.MaxInt64 ||
		stream.LastSeq < stream.FirstSeq-1 || stream.Now.IsZero() {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		select g.stream_epoch,g.first_seq,g.last_seq,$3,g.gap_from,g.gap_to,'waiting'
		`+uncapturedPurgeGaps+` and g.stream_epoch=$1 and g.last_seq < $2
		order by g.id limit $4 on conflict (stream_epoch,first_seq,last_seq) do nothing`,
		stream.Epoch, int64(stream.FirstSeq), int64(stream.LastSeq), lossRangesPerPass)
	return err
}

const rangeReceipts = `with page as materialized (
	select r.* from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $8
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
	order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7
)
select p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt, p.stream_epoch, p.raw_seq, p.delivery_guid,
	coalesce(p.receipt_seq,0), not exists (select 1 from ci_receipt_uncovered u where
		(u.repo,u.head_sha,u.kind,u.object_id,u.context,u.attempt,u.stream_epoch,u.delivery_guid) =
		(p.repo,p.head_sha,p.kind,p.object_id,p.context,p.attempt,p.stream_epoch,p.delivery_guid))
	or exists (select 1 from ci_event_parked x where x.delivery = p.delivery_guid and x.kind = p.kind and x.reason in ('no_handler', 'lock_conflict'))
	or exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch=p.stream_epoch and prior.raw_stream=p.raw_stream and prior.repo=p.repo and prior.kind=p.kind
			and (p.kind <> 'status' or prior.head_sha=p.head_sha) and prior.object_id=p.object_id
			and prior.context=p.context and prior.attempt=p.attempt
			and prior.claimed_through > 0 and prior.claimed_through >= p.raw_seq)
from page p order by p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

func (s *RepairStep) receiptPage(ctx context.Context, epoch, first, last int64, after lossPosition, limit int) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, func(r *lossReceipt) []any {
		return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
			&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.skippable}
	}, epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream())
}

func (s *RepairStep) recoverLoss(ctx context.Context) error {
	copyStream := s.Publisher.CopyStream()
	var purge bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 `+uncapturedPurgeGaps+`
		and g.stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0))`,
		copyPositionKey(copyStream)).Scan(&purge); err != nil {
		return err
	}
	var stream bus.NotificationStreamState
	if purge {
		var err error
		stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
		if err != nil {
			return err
		}
		if err := s.captureRecordedPurges(ctx, stream); err != nil {
			return err
		}
	}
	cursors, err := collect(ctx, s.Pool, pendingLossRanges, func(c *lossCursor) []any {
		return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed,
			&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
	}, lossRangesPerPass)
	if err != nil || len(cursors) == 0 {
		return err
	}
	if stream.Epoch <= 0 {
		stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
		if err != nil {
			return err
		}
	}
	return s.recoverPrefixes(ctx, cursors, stream)
}

func (s *RepairStep) recoverPrefixes(ctx context.Context, cursors []lossCursor, stream bus.NotificationStreamState) error {
	scanLeft, requestsLeft := lossReceiptScanLimit, s.readsPerPass()
	seen := make(map[lanerepair.Object]bool)
	var receipts receiptCoverage
	var readCoverage bool
	for _, c := range cursors {
		if ctx.Err() != nil || scanLeft == 0 || requestsLeft == 0 {
			break
		}
		if stream.Epoch != c.epoch {
			if err := s.unknownLoss(ctx, c, "stream_identity_changed"); err != nil {
				return err
			}
			continue
		}
		if stream.FirstSeq <= uint64(c.last) || stream.LastSeq < uint64(c.watermark) {
			continue
		}
		if !readCoverage {
			var err error
			receipts, err = s.readReceiptCoverage(ctx)
			if err != nil {
				return err
			}
			readCoverage = true
		}
		ready, err := s.dedicatedReceiptsReady(ctx, c, receipts)
		if err != nil {
			return err
		}
		if !ready {
			continue
		}
		page, err := s.receiptPage(ctx, c.epoch, c.first, c.last, c.after, scanLeft)
		if err != nil {
			return err
		}
		end := len(page) < scanLeft
		scanLeft -= len(page)
		pass, err := s.processLossReceipts(ctx, page, requestsLeft, seen)
		if err != nil {
			return err
		}
		requestsLeft -= pass.started
		next := c.after
		finished := false
		if end && pass.processed == len(page) {
			next = lossPosition{}
			finished = len(page) == 0 && c.after == (lossPosition{}) &&
				!receipts.coveredAt.Before(c.observed.Add(contracts.GitHubCIReceiptTTL))
		} else if pass.processed != 0 {
			r := page[pass.processed-1]
			next = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
		}
		if _, err := s.Pool.Exec(ctx, `update ci_loss_recovery set after_raw=$2, after_receipt=$3, after_guid=$4,
			checked_at=now(), phase=case when $5 then 'finished' else 'ready' end
			where id=$1 and phase='ready' and (after_raw,after_receipt,after_guid)=($6,$7,$8)`,
			c.id, next.raw, next.receipt, next.guid, finished, c.after.raw, c.after.receipt, c.after.guid); err != nil {
			return err
		}
		s.log().Info("dispatch ci loss recovery: scan", "first_seq", c.first, "last_seq", c.last,
			"scanned", len(page), "processed", pass.processed, "finished", finished)
	}
	return ctx.Err()
}

func (s *RepairStep) processLossReceipts(ctx context.Context, page []lossReceipt, requests int,
	seen map[lanerepair.Object]bool) (pass lossReceiptPass, err error) {
	for _, r := range page {
		if ctx.Err() != nil || pass.started == requests {
			break
		}
		if r.skippable {
			if err := s.skipLossReceipt(ctx, r.receiptDebt); err != nil {
				return pass, err
			}
		} else if key := receiptObjectKey(r.object); !seen[key] {
			seen[key] = true
			pass.started++
			if err := s.readExpiredReceipt(ctx, r.receiptDebt); err != nil {
				s.log().Warn("dispatch ci loss recovery: receipt remains unread", "kind", r.object.Kind,
					"repo", r.object.Repo, "sha", r.object.HeadSHA, "object_id", r.object.ID,
					"attempt", r.object.Attempt, "context", r.object.Name, "error", err)
			}
		}
		pass.processed++
	}
	return pass, ctx.Err()
}

type receiptCoverage struct {
	stream       bus.NotificationStreamState
	epochChanged bool
	caughtUp     bool
	coveredAt    time.Time
}

type receiptCheckpoint struct {
	epoch, consumerCreated, seq int64
	covered                     bool
	coveredAt                   time.Time
}

func (c receiptCheckpoint) reached(ctx context.Context, q store.Queryer) (bool, error) {
	if c.epoch == 0 {
		return c.covered, nil
	}
	var reached bool
	err := q.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4)`,
		cievidence.ReceiptsDurable, c.epoch, c.consumerCreated, c.seq).Scan(&reached)
	return reached, err
}

func (s *RepairStep) readReceiptCoverage(ctx context.Context) (receiptCoverage, error) {
	return readReceiptCoverage(ctx, s.Pool, s.Publisher.Bus)
}

func readReceiptCoverage(ctx context.Context, q store.Queryer, b *bus.Client) (receiptCoverage, error) {
	r, checkpoint, sampledAt, err := sampleReceiptCoverage(ctx, b)
	if err != nil {
		return r, err
	}
	r.caughtUp, err = checkpoint.reached(ctx, q)
	if r.caughtUp {
		r.coveredAt = sampledAt
	}
	return r, err
}

func sampleReceiptCoverage(ctx context.Context, b *bus.Client) (receiptCoverage, receiptCheckpoint, time.Time, error) {
	before, err := b.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, receiptCheckpoint{}, time.Time{}, err
	}
	consumer, err := b.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		return receiptCoverage{}, receiptCheckpoint{}, time.Time{}, err
	}
	after, err := b.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, receiptCheckpoint{}, time.Time{}, err
	}
	r := receiptCoverage{stream: after, epochChanged: before.Epoch != after.Epoch}
	if r.epochChanged || !before.Leader.Is(after.Leader) || after.Epoch <= 0 ||
		before.LastSeq > math.MaxInt64 || after.LastSeq < before.LastSeq ||
		!consumer.IsReceiptConsumer() || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, receiptCheckpoint{}, time.Time{}, nil
	}
	return r, receiptCheckpoint{epoch: after.Epoch, consumerCreated: consumer.Created, seq: int64(before.LastSeq)}, before.Now, nil
}

func (s *RepairStep) dedicatedReceiptsReady(ctx context.Context, c lossCursor, r receiptCoverage) (bool, error) {
	state := r.stream
	retention := contracts.GitHubCIReceiptTTL
	if state.MaxAge > 0 {
		retention = min(retention, state.MaxAge)
	}
	start := c.receiptThrough
	if start.IsZero() {
		start = c.earliest
	}
	if r.epochChanged || state.Epoch <= 0 || c.receiptEpoch != 0 && c.receiptEpoch != state.Epoch ||
		state.Now.IsZero() || start.IsZero() || time.UnixMicro(state.Epoch).After(start) ||
		start.After(state.Now) || !start.After(state.Now.Add(-retention)) ||
		state.FirstSeq > 1 && (state.FirstTime.IsZero() || state.FirstTime.After(start)) {
		return false, s.unknownLoss(ctx, c, CIReceiptWindowIncomplete)
	}
	if !r.caughtUp || r.coveredAt.IsZero() || r.coveredAt.After(state.Now) {
		_, err := s.Pool.Exec(ctx, `update ci_loss_recovery set checked_at=now() where id=$1 and phase in ('waiting','ready')`, c.id)
		return false, err
	}
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set phase='ready',
		receipt_covered_at=greatest(receipt_covered_at,$2), receipt_covered_epoch=$3
		where id=$1 and phase in ('waiting','ready') and receipt_covered_epoch=$4`,
		c.id, r.coveredAt, state.Epoch, c.receiptEpoch)
	return err == nil && tag.RowsAffected() != 0, err
}

func (s *RepairStep) unknownLoss(ctx context.Context, c lossCursor, reason string) error {
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set phase='unknown', unknown_reason=$2
		where id=$1 and phase in ('waiting','ready')`, c.id, reason)
	if err == nil && tag.RowsAffected() != 0 {
		if reason == CIReceiptWindowIncomplete {
			LogCIReceiptWindowIncomplete(s.log(), c.epoch, uint64(c.first), uint64(c.last))
		} else {
			s.log().Warn("dispatch ci loss recovery: unknown", "reason", reason,
				"stream_epoch", c.epoch, "first_seq", c.first, "last_seq", c.last)
		}
	}
	return err
}

func (s *RepairStep) skipLossReceipt(ctx context.Context, d receiptDebt) error {
	if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set recovery_checked=true
		where (repo,head_sha,kind,object_id,context,attempt,stream_epoch,delivery_guid)=($1,$2,$3,$4,$5,$6,$7,$8)`,
		d.object.Repo, d.object.HeadSHA, d.object.Kind, d.object.ID, d.object.Name, d.object.Attempt, d.epoch, d.delivery); err != nil {
		return fmt.Errorf("record covered or parked receipt: %w", err)
	}
	return nil
}

func receiptObjectKey(o lanerepair.Object) lanerepair.Object {
	if o.Kind != contracts.GithubStatusKind {
		o.HeadSHA = ""
	}
	return o
}
