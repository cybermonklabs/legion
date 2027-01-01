package cievents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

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

func (s *RepairStep) committedCopyPosition(ctx context.Context, epoch int64) (int64, bool, error) {
	var seq int64
	err := s.Pool.QueryRow(ctx, `select last_applied_seq from ci_event_positions where durable=$1 and worker=0 and stream_epoch=$2`,
		copyPositionKey(s.Publisher.CopyStream()), epoch).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return seq, err == nil, err
}

func (s *RepairStep) copyRetained(ctx context.Context, d receiptDebt, copies bus.NotificationStreamState) (bool, error) {
	stream := s.Publisher.CopyStream()
	if stream != cievidence.CopiesStream || d.rawSeq <= 0 || d.delivery == "" {
		return false, nil
	}
	own := max(d.rawSeq, d.copySeq)
	if copies.Epoch != d.epoch || copies.LastSeq < uint64(own) || copies.LastSeq > math.MaxInt64 {
		return false, nil
	}
	wait := d.copyWait
	if wait < own {
		wait = int64(copies.LastSeq)
	}
	if copies.FirstSeq > uint64(wait) {
		return false, nil
	}
	position, held, err := s.committedCopyPosition(ctx, d.epoch)
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	if !held || position >= wait {
		return false, nil
	}
	if wait != d.copyWait {
		o := d.object
		if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set copy_wait_through = $11
			where (repo,head_sha,kind,object_id,context,attempt,stream_epoch,delivery_guid)=($1,$2,$3,$4,$5,$6,$7,$8)
				and raw_stream = $9 and raw_seq = $10 and copy_wait_through < $12`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, d.delivery, stream, d.rawSeq, wait, own); err != nil {
			return false, &receiptDatabaseError{cause: err}
		}
	}
	return true, nil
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
	where r.stream_epoch = $1 and ci_receipt_exact_copy_seq(r.copy_seq, r.raw_seq) between $2 and $3 and r.raw_seq <= $3
		and r.raw_stream = $8
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
	order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7
)
select p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt, p.stream_epoch, p.raw_seq, p.delivery_guid,
	coalesce(p.receipt_seq,0), ci_receipt_exact_copy_seq(p.copy_seq, p.raw_seq), p.status_created_at, p.status_id, p.copy_wait_through, not exists (select 1 from ci_receipt_uncovered u where
		(u.repo,u.head_sha,u.kind,u.object_id,u.context,u.attempt,u.stream_epoch,u.delivery_guid) =
		(p.repo,p.head_sha,p.kind,p.object_id,p.context,p.attempt,p.stream_epoch,p.delivery_guid))
	or exists (select 1 from ci_event_parked x where x.delivery = p.delivery_guid and x.kind = p.kind and x.reason in ('no_handler', 'lock_conflict'))
	or exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch=p.stream_epoch and prior.raw_stream=p.raw_stream and prior.repo=p.repo and prior.kind=p.kind
			and (p.kind <> 'status' or prior.head_sha=p.head_sha) and prior.object_id=p.object_id
			and prior.context=p.context and prior.attempt=p.attempt
			and (prior.claim_versioned or (prior.status_created_at, coalesce(prior.status_id,0)) is not distinct from (p.status_created_at, coalesce(p.status_id,0)))
			and prior.claimed_through > 0 and prior.claimed_through >= p.raw_seq)
from page p order by p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

func (s *RepairStep) receiptPage(ctx context.Context, epoch, first, last int64, after lossPosition, limit int) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, func(r *lossReceipt) []any {
		return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
			&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.copySeq, &r.statusCreated, &r.statusID, &r.copyWait, &r.skippable}
	}, epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream())
}

func (s *RepairStep) recoverLoss(ctx context.Context) error {
	// A Dispatch of a release before the status-version rule can claim a receipt row that names a
	// status version, and never settle it, so its claim would keep the row out of every loss scan.
	if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, recovery_checked = false
		where claimed_through > 0 and not claim_versioned and status_created_at is not null`); err != nil {
		return err
	}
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
		first := c.first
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
		applied := c.watermark <= c.last || stream.FirstSeq > uint64(c.watermark)
		if !applied {
			position, held, err := s.committedCopyPosition(ctx, c.epoch)
			if err != nil {
				return err
			}
			applied = held && position >= c.watermark
		}
		if !applied {
			continue
		}
		page, err := s.receiptPage(ctx, c.epoch, first, c.last, c.after, scanLeft)
		if err != nil {
			return err
		}
		end := len(page) < scanLeft
		scanLeft -= len(page)
		pass, err := s.processLossReceipts(ctx, page, requestsLeft, seen, stream)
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
	seen map[lanerepair.Object]bool, copies bus.NotificationStreamState) (pass lossReceiptPass, err error) {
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
			if err := s.readExpiredReceipt(ctx, r.receiptDebt, copies); err != nil {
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

// ReceiptStreams reads the CI receipt stream and its durable; a *bus.Client is one.
type ReceiptStreams interface {
	CIStreamInfo(ctx context.Context, stream string) (bus.NotificationStreamState, error)
	CIConsumerInfoOn(ctx context.Context, stream, durable string) (bus.CIConsumerState, error)
}

func receiptDurableDeclared(consumer bus.CIConsumerState) bool {
	return consumer.Exists && consumer.Created > 0 && consumer.Config.FilterSubject == cievidence.ReceiptsSubjects &&
		len(consumer.Config.FilterSubjects) == 0 && consumer.Config.DeliverPolicy == nats.DeliverAllPolicy &&
		consumer.Config.AckPolicy == nats.AckExplicitPolicy && consumer.Config.MaxDeliver <= 0 &&
		!consumer.Config.HeadersOnly && consumer.Config.DeliverSubject == ""
}

const receiptLedgerMatchesPosition = `(ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
	is not distinct from (stream_epoch, consumer_created, last_applied_seq)`

func receiptLedgerRefusal(ctx context.Context, q store.Queryer, streams ReceiptStreams) (string, error) {
	before, err := streams.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return "", fmt.Errorf("UNKNOWN: read %s: %w", cievidence.ReceiptsStream, err)
	}
	consumer, err := streams.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		return "", fmt.Errorf("UNKNOWN: read the durable %s: %w", cievidence.ReceiptsDurable, err)
	}
	after, err := streams.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return "", fmt.Errorf("UNKNOWN: read %s again: %w", cievidence.ReceiptsStream, err)
	}
	switch {
	case before.Epoch <= 0 || before.Epoch != after.Epoch || after.LastSeq < before.LastSeq || after.LastSeq > math.MaxInt64 ||
		before.FirstSeq > math.MaxInt64:
		return fmt.Sprintf("UNKNOWN: %s changed while its state was read. Read it again", cievidence.ReceiptsStream), nil
	case before.FirstSeq == 0 || after.FirstSeq == 0 || before.LastSeq == 0 || before.FirstSeq > before.LastSeq || after.FirstSeq > after.LastSeq:
		return fmt.Sprintf("UNKNOWN: %s retains no receipt. Wait until a receipt is stored and applied", cievidence.ReceiptsStream), nil
	case !receiptDurableDeclared(consumer):
		return fmt.Sprintf("the durable %s of %s is not the one the topology declares (all receipts, explicit acknowledgements, no delivery limit): create it again from the topology",
			cievidence.ReceiptsDurable, cievidence.ReceiptsStream), nil
	case consumer.AckFloorStreamSeq < after.LastSeq:
		return fmt.Sprintf("%s has not acknowledged every receipt %s holds (floor %d, last %d): wait for it",
			cievidence.ReceiptsDurable, cievidence.ReceiptsStream, consumer.AckFloorStreamSeq, after.LastSeq), nil
	}
	var ledgerFrom *int64
	var unproved *time.Time
	var applied int64
	var checked bool
	err = q.QueryRow(ctx, `select ledger_from, ack_unproved_at, last_applied_seq, `+receiptLedgerMatchesPosition+`
		from ci_event_positions where durable = $1 and worker = 0 and stream_epoch = $2 and consumer_created = $3 for share`,
		cievidence.ReceiptsDurable, before.Epoch, consumer.Created).Scan(&ledgerFrom, &unproved, &applied, &checked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Sprintf("UNKNOWN: the receipt intake holds no position on this %s and this %s. Wait for it to watch them", cievidence.ReceiptsStream, cievidence.ReceiptsDurable), nil
	case err != nil:
		return "", fmt.Errorf("UNKNOWN: read the receipt intake's position: %w", err)
	case unproved != nil:
		return fmt.Sprintf("the acknowledgement floor of %s passed a receipt the intake never committed (at %s). If the receipt is still retained and would be refused again, fix the cause or wait for it to expire before creating the durable again from the topology",
			cievidence.ReceiptsDurable, unproved.UTC().Format(time.RFC3339)), nil
	case ledgerFrom == nil:
		return "UNKNOWN: the receipt intake has not started its ledger of committed receipts. Wait for it to watch the durable", nil
	case applied < int64(after.LastSeq):
		return fmt.Sprintf("the receipt intake has applied %s through sequence %d, not its last receipt %d: wait for it",
			cievidence.ReceiptsStream, applied, after.LastSeq), nil
	case !checked:
		return "UNKNOWN: the receipt intake has not verified the ledger at its current position. Wait for the new intake to watch the durable", nil
	case *ledgerFrom >= int64(before.FirstSeq):
		return fmt.Sprintf("the ledger of committed receipts starts at sequence %d, not before the first receipt %s retains (%d): create %s again from the topology, or wait out the stream's retention",
			*ledgerFrom, cievidence.ReceiptsStream, before.FirstSeq, cievidence.ReceiptsDurable), nil
	}
	var parkedSeq int64
	var parkedReason string
	err = q.QueryRow(ctx, `select p.stream_seq, p.reason from ci_event_parked p
		where p.stream_epoch = $1 and p.subject like $2
			and p.parked_at >= coalesce((select c.recorded_at from ci_lane_controls c
				where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'), '-infinity')
		order by p.stream_seq limit 1`,
		before.Epoch, cievidence.ReceiptsSubjectPrefix+"%").Scan(&parkedSeq, &parkedReason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("UNKNOWN: read the parked receipts: %w", err)
	}
	return fmt.Sprintf("%s holds the receipt at sequence %d, which the intake parked (%s) since this activation. Resolve the parked receipt or start a new activation and full backfill",
		cievidence.ReceiptsStream, parkedSeq, parkedReason), nil
}

func (s *RepairStep) readReceiptCoverage(ctx context.Context) (receiptCoverage, error) {
	b := s.Publisher.Bus
	before, err := b.CIStreamInfoFromLeader(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, err
	}
	consumer, err := b.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		return receiptCoverage{}, err
	}
	after, err := b.CIStreamInfoFromLeader(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, err
	}
	r := receiptCoverage{stream: after, epochChanged: before.Epoch != after.Epoch}
	if r.epochChanged || after.Epoch <= 0 || before.LastSeq > math.MaxInt64 || after.LastSeq < before.LastSeq ||
		!receiptDurableDeclared(consumer) || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, nil
	}
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4
			and ack_unproved_at is null and ledger_from < $5 and `+receiptLedgerMatchesPosition+`)`,
		cievidence.ReceiptsDurable, after.Epoch, consumer.Created, int64(before.LastSeq), int64(before.FirstSeq)).Scan(&r.caughtUp)
	if r.caughtUp {
		// The receipt tail observed with this clock sample is committed. New
		// receipts do not move this pass's coverage cutoff.
		r.coveredAt = before.Now
	}
	return r, err
}

const receiptLead = time.Minute + 2*5*time.Minute

func (s *RepairStep) dedicatedReceiptsReady(ctx context.Context, c lossCursor, r receiptCoverage) (bool, error) {
	state := r.stream
	start := c.receiptThrough
	if start.IsZero() {
		start = c.earliest
	}
	retainedFrom := start
	if c.receiptEpoch == 0 {
		if created := time.UnixMicro(c.epoch); c.first <= 1 && created.Before(retainedFrom) {
			retainedFrom = created
		}
		retainedFrom = retainedFrom.Add(-receiptLead)
	}
	if r.epochChanged || state.Epoch <= 0 || c.receiptEpoch != 0 && c.receiptEpoch != state.Epoch ||
		state.Now.IsZero() || start.IsZero() || time.UnixMicro(state.Epoch).After(start) || start.After(state.Now) ||
		state.FirstSeq > 1 && (state.FirstTime.IsZero() || state.FirstTime.After(retainedFrom)) {
		return false, s.unknownLoss(ctx, c, CIReceiptWindowIncomplete)
	}
	if !r.caughtUp || r.coveredAt.IsZero() || r.coveredAt.After(state.Now) {
		_, err := s.Pool.Exec(ctx, `update ci_loss_recovery set checked_at=now() where id=$1 and phase in ('waiting','ready')`, c.id)
		return false, err
	}
	return s.recordLossCover(ctx, `phase='ready', receipt_covered_at=greatest(l.receipt_covered_at,$2), receipt_covered_epoch=$3`,
		`l.phase in ('waiting','ready') and l.receipt_covered_epoch=$4`, c.id, r.coveredAt, state.Epoch, c.receiptEpoch)
}

func (s *RepairStep) recordLossCover(ctx context.Context, set, where string, id int64, args ...any) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var before, after bool
	if err := tx.QueryRow(ctx, `update ci_loss_recovery l set `+set+`
		from ci_loss_recovery prior where l.id=$1 and prior.id=$1 and `+where+`
		returning ci_loss_range_covered(prior), ci_loss_range_covered(l)`, append([]any{id}, args...)...).Scan(&before, &after); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if before != after {
		if err := MarkOpenHeadsOwed(ctx, tx); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *RepairStep) unknownLoss(ctx context.Context, c lossCursor, reason string) error {
	changed, err := s.recordLossCover(ctx, `phase='unknown', unknown_reason=$2`, `l.phase in ('waiting','ready')`, c.id, reason)
	if changed {
		if reason == CIReceiptWindowIncomplete {
			LogCIReceiptWindowIncomplete(s.log(), c.epoch, uint64(c.first), uint64(c.last))
		} else {
			s.log().Warn("dispatch ci loss recovery: unknown", "reason", reason,
				"stream_epoch", c.epoch, "first_seq", c.first, "last_seq", c.last)
		}
	}
	return err
}

// skipLossReceipt marks a receipt row the loss page read as skippable scanned, only while the row
// is still the one the page judged: the same copy sequence and status version, unclaimed,
// unanswered and open to the scan. A receipt that names the row's status version after the page
// opens the row's debt again (applyReceipt), and the stale skip then leaves it to the next page.
func (s *RepairStep) skipLossReceipt(ctx context.Context, d receiptDebt) error {
	if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set recovery_checked=true
		where (repo,head_sha,kind,object_id,context,attempt,stream_epoch,delivery_guid)=($1,$2,$3,$4,$5,$6,$7,$8)
			and raw_seq = $9 and raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked
			and (status_created_at, coalesce(status_id, 0)) is not distinct from ($10::timestamptz, coalesce($11::bigint, 0))`,
		d.object.Repo, d.object.HeadSHA, d.object.Kind, d.object.ID, d.object.Name, d.object.Attempt, d.epoch, d.delivery,
		d.rawSeq, d.statusCreated, d.statusID); err != nil {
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
