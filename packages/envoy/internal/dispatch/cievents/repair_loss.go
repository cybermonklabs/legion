//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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
)

const (
	lossReceiptScanLimit = 128
	lossRangesPerPass    = 8
	// retainedCopyScan bounds the copies one receipt read checks for its own copy (copyRetained).
	retainedCopyScan = 256
)

// CIIntakeGapAlertMessage is the ERROR message matched by dispatch-ci-intake-gap.
const CIIntakeGapAlertMessage = "dispatch ci intake: messages left the stream before Dispatch read them"

const CIReceiptWindowIncomplete = "receipt_window_incomplete"

const rangeFinished = `select ci_loss_range_finished(l, $2, $3, $4) from ci_loss_recovery l where id = $1`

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

// copyRetained reports whether the copy stream may still deliver d's copy to the copy intake: a
// retained copy of d's delivery under its object's repository and kind, through boundary, past both
// the copy durable's acknowledgement floor and the sequence below the receipt's lower bound, or more
// copies there than one read checks (retainedCopyScan). The intake applies such a copy and settles
// the receipt, so the repair reads GitHub for the receipt only once its copy is gone. The floor
// counts only where the durable delivers every copy with explicit acknowledgements; otherwise the
// check starts at the receipt's lower bound. A legacy receipt, whose copy is in the notification
// stream, is not checked.
func (s *RepairStep) copyRetained(ctx context.Context, d receiptDebt, boundary uint64) (bool, error) {
	stream := s.Publisher.CopyStream()
	if stream != cievidence.CopiesStream || d.rawSeq <= 0 || d.delivery == "" {
		return false, nil
	}
	after := uint64(d.rawSeq) - 1
	copies, err := s.Publisher.Bus.CIConsumerInfoOn(ctx, stream, bus.DispatchCIDurable)
	if err != nil {
		return false, err
	}
	if copies.Exists && copies.AckFloorStreamSeq > after && copies.Config.FilterSubject == cievidence.CopiesSubjects &&
		len(copies.Config.FilterSubjects) == 0 && copies.Config.DeliverPolicy == nats.DeliverAllPolicy &&
		copies.Config.AckPolicy == nats.AckExplicitPolicy {
		after = copies.AckFloorStreamSeq
	}
	owner, repo, err := d.object.OwnerRepo()
	if err != nil {
		return false, err
	}
	filter := cievidence.CopiesSubjectPrefix + contracts.SanitizeSubjectSegment(owner) + "." +
		contracts.SanitizeSubjectSegment(repo) + "." + contracts.SanitizeSubjectSegment(d.object.Kind) + ".*"
	found, complete, err := s.Publisher.Bus.CIDeliveryRetained(ctx, stream, filter, after, boundary, d.delivery, retainedCopyScan)
	return found || !complete, err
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
		where id=(select id from previous) and phase=$7 and unknown_reason=$8 and last_seq < $3
			and not exists (select 1 from ci_loss_recovery where (stream_epoch,first_seq,last_seq)=($1,$2,$3))
		returning 1
	)
	insert into ci_loss_recovery
		(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
	select $1,$2,$3,$4,$5,$6,$7,$8 where not exists (select 1 from extended)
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
	phase                              string
	after                              lossPosition
}

type lossPosition struct {
	raw, receipt int64
	guid         string
}

type lossReceipt struct {
	receiptDebt
	covered bool
	claimed bool
}

// liveReceiptClaim holds for the receipt row r while a claim of r's key (ci_receipt_repairs) reaches
// r's copy and its lease has not ended. The row stays owed and in the loss page, but no read of it
// can be claimed until the lease ends, so the interior pass neither proves its copy absent nor
// counts it as earlier work to wrap back to.
const liveReceiptClaim = `exists (select from ci_receipt_repairs k
	where (k.raw_stream, k.stream_epoch, k.repo, k.kind, k.object_id, k.context, k.attempt, k.head_key) =
		(r.raw_stream, r.stream_epoch, r.repo, r.kind, r.object_id, r.context, r.attempt,
			case when r.kind = 'status' then r.head_sha else '' end)
		and k.claim_through >= r.raw_seq and k.claim_until > clock_timestamp())`

const pendingLossRanges = `select id, stream_epoch, first_seq, last_seq, retained_through,
	earliest_at, observed_at, phase, after_raw, after_receipt, after_guid,
	coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch from ci_loss_recovery
	where phase <> 'unknown' order by checked_at, id limit $1`

const inspectedLossRanges = `update ci_loss_recovery set checked_at = now() where id = any($1)`

func (c lossCursor) windowComplete() bool {
	return c.receiptEpoch != 0 && !c.receiptThrough.Before(c.observed.Add(contracts.GitHubCIReceiptTTL))
}

type interiorCursor struct {
	epoch, through int64
	after          lossPosition
}

type lossReceiptPass struct {
	processed, started, marked int
	unknownConstrained         bool
	databaseFailed             bool
	canceled                   bool
}

const pendingInterior = `select p.stream_epoch, coalesce(c.through_seq,0), coalesce(c.after_raw,0),
	coalesce(c.after_receipt,0), coalesce(c.after_guid,'')
	from ci_event_positions p left join ci_loss_interior_scan c using (stream_epoch)
	where p.durable=$1 and p.worker=0 and p.stream_epoch > 0 and exists (
		select 1 from ci_receipt_debts d where d.stream_epoch=p.stream_epoch
		and d.raw_stream=$2 and d.raw_seq > d.covered_seq
		and (public.ci_receipt_covered(d) or public.ci_receipt_owes(d)))`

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
	select r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.stream_epoch, r.raw_seq, r.delivery_guid,
		coalesce(r.receipt_seq,0) as receipt_seq, r.status_created_at, r.status_id, c.covered, ` + liveReceiptClaim + ` as claimed
	from ci_receipt_debts r cross join lateral (select public.ci_receipt_covered(r) as covered) c
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $8 and r.raw_seq > r.covered_seq
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
		and (c.covered or public.ci_receipt_owes(r))
	order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7
)
select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_seq, delivery_guid, receipt_seq,
	status_created_at, status_id, covered, claimed
from page order by raw_seq, receipt_seq, delivery_guid`

func (s *RepairStep) receiptPage(ctx context.Context, epoch, first, last int64, after lossPosition, limit int) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, func(r *lossReceipt) []any {
		return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
			&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.statusCreated, &r.statusID, &r.covered, &r.claimed}
	}, epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream())
}

func (s *RepairStep) recoverLoss(ctx context.Context) error {
	if err := s.restoreCompleteWindows(ctx); err != nil {
		return err
	}
	copyStream := s.Publisher.CopyStream()
	legacy := copyStream == bus.Stream
	var stream bus.NotificationStreamState
	if !legacy {
		var purge bool
		if err := s.Pool.QueryRow(ctx, `select exists (select 1 `+uncapturedPurgeGaps+`
			and g.stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0))`,
			copyPositionKey(copyStream)).Scan(&purge); err != nil {
			return err
		}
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
	}
	cursors, err := collect(ctx, s.Pool, pendingLossRanges, func(c *lossCursor) []any {
		return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase,
			&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
	}, lossRangesPerPass)
	if err != nil {
		return err
	}
	if len(cursors) != 0 {
		ids := make([]int64, len(cursors))
		for i, c := range cursors {
			ids[i] = c.id
		}
		if _, err := s.Pool.Exec(ctx, inspectedLossRanges, ids); err != nil {
			return err
		}
	}
	var interior []interiorCursor
	if legacy {
		interior, err = collect(ctx, s.Pool, pendingInterior, func(c *interiorCursor) []any {
			return []any{&c.epoch, &c.through, &c.after.raw, &c.after.receipt, &c.after.guid}
		}, copyPositionKey(copyStream), bus.Stream)
	}
	if err != nil || len(cursors) == 0 && len(interior) == 0 {
		return err
	}
	if stream.Epoch <= 0 {
		stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
		if err != nil {
			return err
		}
	}
	scanLeft, requestsLeft := lossReceiptScanLimit, s.readsPerPass()
	seen := make(map[lanerepair.Object]bool)
	var probeErr error
	if len(interior) != 0 && interior[0].epoch == stream.Epoch && stream.FirstSeq > 0 &&
		stream.FirstSeq <= stream.LastSeq && stream.LastSeq <= math.MaxInt64 {
		scan, requests := scanLeft, requestsLeft
		if len(cursors) != 0 {
			scan, requests = scan/2, max(1, requests/2)
		}
		var scanned, started int
		scanned, started, probeErr = s.recoverInterior(ctx, interior[0], stream, scan, requests, seen)
		scanLeft, requestsLeft = scanLeft-scanned, requestsLeft-started
	}
	if lostConnection(probeErr) {
		return probeErr
	}
	return errors.Join(probeErr, s.recoverPrefixes(ctx, cursors, stream, scanLeft, requestsLeft, seen, legacy))
}

func (s *RepairStep) recoverPrefixes(ctx context.Context, cursors []lossCursor, stream bus.NotificationStreamState,
	scanLeft, requestsLeft int, seen map[lanerepair.Object]bool, legacy bool) error {
	var receipts receiptCoverage
	var readCoverage bool
	var coverageErr error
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
		if !legacy {
			if stream.FirstSeq <= uint64(c.last) || stream.LastSeq < uint64(c.watermark) {
				continue
			}
			if !c.windowComplete() {
				if !readCoverage {
					receipts, coverageErr = s.readReceiptCoverage(ctx)
					readCoverage = true
				}
				if lostConnection(coverageErr) {
					return coverageErr
				}
				if coverageErr != nil {
					continue
				}
				ready, err := s.dedicatedReceiptsReady(ctx, c, receipts)
				if err != nil {
					return err
				}
				if !ready {
					continue
				}
			}
			applied := c.watermark <= c.last || stream.FirstSeq > uint64(c.watermark)
			if !applied {
				copies, err := s.Publisher.Bus.CIConsumerInfoOn(ctx, s.Publisher.CopyStream(), bus.DispatchCIDurable)
				if err != nil {
					return err
				}
				if copies.Exists && copies.AckFloorStreamSeq >= uint64(c.watermark) &&
					copies.Config.FilterSubject == cievidence.CopiesSubjects && len(copies.Config.FilterSubjects) == 0 &&
					copies.Config.DeliverPolicy == nats.DeliverAllPolicy && copies.Config.AckPolicy == nats.AckExplicitPolicy &&
					copies.Config.MaxDeliver <= 0 {
					if err := s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
						where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4)`,
						copyPositionKey(s.Publisher.CopyStream()), c.epoch, copies.Created, c.watermark).Scan(&applied); err != nil {
						return err
					}
				}
			}
			if !applied {
				continue
			}
			first = 1
		} else if c.phase == "waiting" {
			ready, err := s.legacyReceiptsReady(ctx, c, stream)
			if err != nil {
				return err
			}
			if !ready {
				continue
			}
		}
		page, err := s.receiptPage(ctx, c.epoch, first, c.last, c.after, scanLeft)
		if err != nil {
			return err
		}
		end := len(page) < scanLeft
		scanLeft -= len(page)
		pass, err := s.processLossReceipts(ctx, page, requestsLeft, seen, 0)
		if err != nil {
			return err
		}
		requestsLeft -= pass.started
		next := c.after
		if end && pass.processed == len(page) {
			next = lossPosition{}
		} else if pass.processed != 0 {
			r := page[pass.processed-1]
			next = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
		}
		if _, err := s.Pool.Exec(ctx, `update ci_loss_recovery set after_raw=$2, after_receipt=$3, after_guid=$4, checked_at=now()
			where id=$1 and phase in ('ready','finished') and (after_raw,after_receipt,after_guid)=($5,$6,$7)`,
			c.id, next.raw, next.receipt, next.guid, c.after.raw, c.after.receipt, c.after.guid); err != nil {
			return err
		}
		var finished bool
		if err := s.Pool.QueryRow(ctx, rangeFinished, c.id, s.Publisher.CopyStream(), first, contracts.GitHubCIReceiptTTL).
			Scan(&finished); err != nil {
			return err
		}
		s.log().Info("dispatch ci loss recovery: scan", "first_seq", c.first, "last_seq", c.last,
			"scanned", len(page), "processed", pass.processed, "reads_tried", pass.started, "marked", pass.marked,
			"finished", finished)
	}
	return errors.Join(coverageErr, ctx.Err())
}

func (s *RepairStep) recoverInterior(ctx context.Context, c interiorCursor, stream bus.NotificationStreamState,
	scan, requests int, seen map[lanerepair.Object]bool) (scanned, started int, err error) {
	through := c.through
	if through == 0 {
		through = int64(stream.LastSeq)
	}
	page, err := s.receiptPage(ctx, c.epoch, int64(stream.FirstSeq), through, c.after, scan)
	if err != nil {
		return 0, 0, err
	}
	pass, probeErr := s.processLossReceipts(ctx, page, requests, seen, int64(stream.LastSeq))
	if pass.canceled || (pass.unknownConstrained && pass.databaseFailed) {
		return len(page), pass.started, probeErr
	}
	next := c.after
	var wrap bool
	if probeErr == nil && len(page) < scan && pass.processed == len(page) {
		through, next = 0, lossPosition{}
	} else if pass.processed > 0 {
		r := page[pass.processed-1]
		next = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
	} else if pass.unknownConstrained && c.after != (lossPosition{}) && ctx.Err() == nil {
		// The scan wraps for earlier work a read would settle: a receipt still owed whose key no live
		// claim holds. A row a proof, a fact or this scan's own mark already covers needs no read, so
		// it holds the scan at the Unknown instead. The release before read the same three facts
		// (claimed_through, answered_through, recovery_checked) off the receipt row.
		err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_receipt_debts r
			where stream_epoch=$1 and raw_stream=$2 and raw_seq between $3 and $4 and raw_seq > covered_seq
				and public.ci_receipt_owes(r) and not `+liveReceiptClaim+`
				and (raw_seq,coalesce(receipt_seq,0),delivery_guid) <= ($5,$6,$7))`,
			c.epoch, s.Publisher.CopyStream(), int64(stream.FirstSeq), through,
			c.after.raw, c.after.receipt, c.after.guid).Scan(&wrap)
		if err != nil {
			return len(page), pass.started, errors.Join(probeErr, err)
		}
		if wrap {
			next = lossPosition{}
		}
	}
	if (probeErr == nil || pass.processed > 0 || wrap) && (next != c.after || through != c.through) {
		err = s.saveInteriorCursor(ctx, c, through, next)
	}
	return len(page), pass.started, errors.Join(probeErr, err)
}

func (s *RepairStep) saveInteriorCursor(ctx context.Context, c interiorCursor, through int64, next lossPosition) error {
	_, err := s.Pool.Exec(ctx, `insert into ci_loss_interior_scan
		(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,$2,$3,$4,$5)
		on conflict (stream_epoch) do update set through_seq=excluded.through_seq,
		after_raw=excluded.after_raw,after_receipt=excluded.after_receipt,after_guid=excluded.after_guid
		where (ci_loss_interior_scan.through_seq, ci_loss_interior_scan.after_raw, ci_loss_interior_scan.after_receipt,
			ci_loss_interior_scan.after_guid) = ($6, $7, $8, $9)`,
		c.epoch, through, next.raw, next.receipt, next.guid, c.through, c.after.raw, c.after.receipt, c.after.guid)
	return err
}

func (s *RepairStep) processLossReceipts(ctx context.Context, page []lossReceipt, requests int,
	seen map[lanerepair.Object]bool, interiorThrough int64) (pass lossReceiptPass, err error) {
	var proofs []bus.SequenceResult
	var proofIndex []int
	firstUnknown := len(page)
	// Only recoverInterior passes interiorThrough, and it runs on the legacy copy stream (bus.Stream)
	// alone, where a receipt's raw_seq is the sequence its copy took, so the stream can prove that
	// sequence absent. A receipt on cievidence.CopiesStream names a lower bound of its copy's sequence
	// and is read only by its loss range's prefix scan (interiorThrough 0), never by this proof.
	if interiorThrough != 0 {
		var selected int
		proofIndex, selected = selectInteriorReceipts(page, seen, interiorThrough)
		if selected != 0 {
			targets := make([]bus.SequenceTarget, selected)
			for i, r := range page {
				if index := proofIndex[i]; index >= 0 {
					targets[index] = bus.SequenceTarget{Sequence: uint64(r.rawSeq), ReceiptSequence: uint64(r.receiptSeq)}
				}
			}
			proofs = s.Publisher.Bus.ReadSequencePresence(ctx, bus.SequenceBinding{Epoch: page[0].epoch}, targets)
			if cause := ctx.Err(); cause != nil {
				pass.canceled = true
				for _, proof := range proofs {
					if errors.Is(proof.Err, cause) {
						return pass, proof.Err
					}
				}
				return pass, cause
			}
			for i, index := range proofIndex {
				if index >= 0 && proofs[index].Presence == bus.SequenceUnknown {
					firstUnknown = i
					break
				}
			}
		}
	}
	pass.unknownConstrained = firstUnknown < len(page)
	retryBefore := len(page)
	for i, r := range page {
		if ctx.Err() != nil || pass.started == requests {
			break
		}
		if i == firstUnknown {
			pass.processed = min(pass.processed, retryBefore)
			return pass, proofs[proofIndex[i]].Err
		}
		if r.covered {
			done, err := s.markCovered(ctx, r.receiptDebt)
			if err != nil {
				pass.canceled = ctx.Err() != nil
				pass.databaseFailed = true
				pass.processed = min(pass.processed, retryBefore)
				return pass, err
			}
			if done {
				pass.marked++
			}
		} else if key := receiptObjectKey(r.object); !seen[key] {
			if interiorThrough != 0 {
				index := proofIndex[i]
				if index < 0 {
					pass.processed++
					continue
				}
				proof := proofs[index]
				if proof.Presence == bus.SequencePresent {
					pass.processed++
					continue
				}
			}
			seen[key] = true
			pass.started++
			if sent, err := s.readExpiredReceipt(ctx, r.receiptDebt, interiorThrough != 0); err != nil {
				var databaseErr *receiptDatabaseError
				if errors.As(err, &databaseErr) {
					pass.databaseFailed = true
				}
				if interiorThrough != 0 && !sent {
					retryBefore = min(retryBefore, i)
				}
				if lostConnection(err) {
					pass.processed = min(pass.processed, retryBefore)
					return pass, err
				}
				s.log().Warn("dispatch ci loss recovery: receipt remains unread", "kind", r.object.Kind,
					"repo", r.object.Repo, "sha", r.object.HeadSHA, "object_id", r.object.ID,
					"attempt", r.object.Attempt, "context", r.object.Name, "error", err)
			}
		}
		pass.processed++
	}
	if err := ctx.Err(); err != nil {
		pass.canceled = true
		pass.processed = min(pass.processed, retryBefore)
		return pass, err
	}
	if pass.unknownConstrained {
		pass.processed = min(pass.processed, retryBefore)
	}
	return pass, nil
}

func selectInteriorReceipts(page []lossReceipt, seen map[lanerepair.Object]bool, through int64) ([]int, int) {
	indexes := make([]int, len(page))
	count := 0
	for i, r := range page {
		indexes[i] = -1
		key := receiptObjectKey(r.object)
		if r.covered || r.claimed || seen[key] || r.rawSeq <= 0 || r.receiptSeq <= r.rawSeq || r.receiptSeq > through {
			continue
		}
		indexes[i] = count
		count++
	}
	return indexes, count
}

func (s *RepairStep) legacyReceiptsReady(ctx context.Context, c lossCursor, stream bus.NotificationStreamState) (bool, error) {
	if stream.Now.IsZero() || !c.earliest.After(stream.Now.Add(-contracts.GitHubCIReceiptTTL)) ||
		stream.FirstSeq > uint64(c.last)+1 || stream.LastSeq < uint64(c.watermark) {
		return false, s.unknownLoss(ctx, c, CIReceiptWindowIncomplete)
	}
	consumer, err := s.Publisher.Bus.CIConsumerInfo(ctx, bus.DispatchCIDurable)
	if err != nil {
		return false, err
	}
	if !consumer.Exists || consumer.NumPending != 0 || consumer.NumAckPending != 0 {
		_, err := s.Pool.Exec(ctx, `update ci_loss_recovery set checked_at=now() where id=$1 and phase='waiting'`, c.id)
		return false, err
	}
	after, err := s.Publisher.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return false, err
	}
	if after.Epoch != c.epoch {
		return false, s.unknownLoss(ctx, c, "stream_identity_changed")
	}
	if after.Now.IsZero() || !c.earliest.After(after.Now.Add(-contracts.GitHubCIReceiptTTL)) || after.FirstSeq > uint64(c.last)+1 {
		return false, s.unknownLoss(ctx, c, CIReceiptWindowIncomplete)
	}
	return s.markLossReady(ctx, c)
}

type receiptCoverage struct {
	stream       bus.NotificationStreamState
	epochChanged bool
	caughtUp     bool
	coveredAt    time.Time
}

func (s *RepairStep) readReceiptCoverage(ctx context.Context) (receiptCoverage, error) {
	b := s.Publisher.Bus
	before, err := b.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, err
	}
	consumer, err := b.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		return receiptCoverage{}, err
	}
	after, err := b.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		return receiptCoverage{}, err
	}
	r := receiptCoverage{stream: after, epochChanged: before.Epoch != after.Epoch}
	if r.epochChanged || after.Epoch <= 0 || before.LastSeq > math.MaxInt64 || after.LastSeq < before.LastSeq || !consumer.Exists ||
		consumer.Created <= 0 || consumer.Config.FilterSubject != cievidence.ReceiptsSubjects ||
		len(consumer.Config.FilterSubjects) != 0 || consumer.Config.DeliverPolicy != nats.DeliverAllPolicy ||
		consumer.Config.AckPolicy != nats.AckExplicitPolicy || consumer.Config.MaxDeliver > 0 || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, nil
	}
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4
			and ack_unproved_at is null and ledger_from < $5)`,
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
		return false, nil
	}
	return s.recordLossCover(ctx, `phase='ready', receipt_covered_at=greatest(l.receipt_covered_at,$2), receipt_covered_epoch=$3`,
		`l.phase in ('waiting','ready','finished') and l.receipt_covered_epoch=$4`, c.id, r.coveredAt, state.Epoch, c.receiptEpoch)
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

func (s *RepairStep) restoreCompleteWindows(ctx context.Context) error {
	ids, err := collect(ctx, s.Pool, `select id from ci_loss_recovery
		where phase = 'unknown' and unknown_reason = $1 and receipt_covered_epoch <> 0
			and receipt_covered_at >= observed_at + $2::interval
		order by id limit $3`, func(id *int64) []any { return []any{id} },
		CIReceiptWindowIncomplete, contracts.GitHubCIReceiptTTL, lossRangesPerPass)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.recordLossCover(ctx, `phase='ready', unknown_reason=''`,
			`l.phase='unknown' and l.unknown_reason=$2 and l.receipt_covered_epoch <> 0
				and l.receipt_covered_at >= l.observed_at + $3::interval`,
			id, CIReceiptWindowIncomplete, contracts.GitHubCIReceiptTTL); err != nil {
			return err
		}
	}
	return nil
}

func (s *RepairStep) markLossReady(ctx context.Context, c lossCursor) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set phase='ready' where id=$1 and phase='waiting'`, c.id)
	return err == nil && tag.RowsAffected() != 0, err
}

func (s *RepairStep) unknownLoss(ctx context.Context, c lossCursor, reason string) error {
	where := `l.phase in ('waiting','ready','finished') and l.receipt_covered_epoch=$3
		and coalesce(l.receipt_covered_at, l.earliest_at)=$4`
	if reason == CIReceiptWindowIncomplete {
		where += ` and not (l.receipt_covered_epoch <> 0 and l.receipt_covered_at >= l.observed_at + $5::interval)`
	} else {
		where += ` and $5::interval is not null`
	}
	changed, err := s.recordLossCover(ctx, `phase='unknown', unknown_reason=$2`, where,
		c.id, reason, c.receiptEpoch, c.receiptThrough, contracts.GitHubCIReceiptTTL)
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

func (s *RepairStep) markCovered(ctx context.Context, d receiptDebt) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update ci_receipt_debts set covered_seq = raw_seq
		where (repo,head_sha,kind,object_id,context,attempt,stream_epoch,delivery_guid)=($1,$2,$3,$4,$5,$6,$7,$8)
			and public.ci_receipt_repair_drained()
			and raw_seq > covered_seq and public.ci_receipt_covered(ci_receipt_debts)`,
		d.object.Repo, d.object.HeadSHA, d.object.Kind, d.object.ID, d.object.Name, d.object.Attempt, d.epoch, d.delivery)
	if err != nil {
		return false, fmt.Errorf("mark a covered receipt: %w", err)
	}
	return tag.RowsAffected() != 0, nil
}

func receiptObjectKey(o lanerepair.Object) lanerepair.Object {
	if o.Kind != contracts.GithubStatusKind {
		o.HeadSHA = ""
	}
	return o
}
