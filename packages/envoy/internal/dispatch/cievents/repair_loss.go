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
	retainedCopyScan     = 256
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

func (s *RepairStep) provedCopyRetained(ctx context.Context, d receiptDebt, boundary uint64) (bool, error) {
	if d.rawSeq <= 0 || d.delivery == "" {
		return true, nil
	}
	after := uint64(d.rawSeq) - 1
	consumer, err := s.Publisher.Bus.CIConsumerInfoOn(ctx, cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil {
		return false, err
	}
	if consumer.Exists && consumer.AckFloorStreamSeq > after && consumer.Config.FilterSubject == cievidence.CopiesSubjects &&
		len(consumer.Config.FilterSubjects) == 0 && consumer.Config.DeliverPolicy == nats.DeliverAllPolicy &&
		consumer.Config.AckPolicy == nats.AckExplicitPolicy {
		after = consumer.AckFloorStreamSeq
	}
	owner, repo, err := d.object.OwnerRepo()
	if err != nil {
		return false, err
	}
	filter := cievidence.CopiesSubjectPrefix + contracts.SanitizeSubjectSegment(owner) + "." +
		contracts.SanitizeSubjectSegment(repo) + "." + contracts.SanitizeSubjectSegment(d.object.Kind) + ".*"
	found, complete, err := s.Publisher.Bus.CICopyDeliveryRetained(ctx, filter, after, boundary, d.delivery, retainedCopyScan)
	return found || !complete, err
}

// CIPublishBoundUnknown is the unknown reason of a work row whose copies' lower publish bound is
// unknown: the copy position's stored publish time was not written by an apply of its epoch. A later
// observation of the same extent with a sound bound re-arms it (rearmLossBounds).
const CIPublishBoundUnknown = "publish_bound_unknown"

// CILossObservation is the recovery work one observation of the copy lane names: the copies
// First..Last of Epoch, the stream's last sequence when the watch read it (RetainedThrough), the
// lower bound of the copies' publish times (Earliest, or unknown with BoundUnknown), the watch's own
// reading time (Observed), and the stream's clock (Now), which judges the receipt window.
type CILossObservation struct {
	Epoch           int64
	First, Last     uint64
	RetainedThrough uint64
	Earliest        time.Time
	BoundUnknown    bool
	Observed, Now   time.Time
}

// CaptureCILossRange inserts the work row of one observation in tx, under the intake's lane lock,
// and changes no stored row: an observation whose extent already has a row writes nothing, and the
// repair raises a stored row's bound from the gap rows of its extent (rearmLossBounds). A row whose
// lower bound is unknown starts unknown with CIPublishBoundUnknown and the epoch's creation time,
// which no copy of the epoch precedes; a row whose bound is older than the receipt window starts
// unknown with CIReceiptWindowIncomplete. It returns CIReceiptWindowIncomplete when it wrote such a
// row and no unknown row of the same epoch, first copy and reason was stored before, so the caller
// writes the ERROR line once per incomplete window, and "" otherwise.
func CaptureCILossRange(ctx context.Context, tx pgx.Tx, o CILossObservation) (string, error) {
	return captureCILossRange(ctx, tx, o, false)
}

func captureCILossRange(ctx context.Context, tx pgx.Tx, o CILossObservation, checkpointPrefix bool) (string, error) {
	if o.Epoch == 0 || o.First == 0 || o.Last < o.First || o.Last > math.MaxInt64 || o.RetainedThrough > math.MaxInt64 {
		return "", nil
	}
	observed := o.Observed
	if observed.IsZero() {
		observed = o.Now
	}
	phase, reason, earliest := "waiting", "", o.Earliest
	switch {
	case o.BoundUnknown:
		phase, reason, earliest = "unknown", CIPublishBoundUnknown, time.UnixMicro(o.Epoch)
	case earliest.IsZero() || o.Now.IsZero() || earliest.After(o.Now) || !earliest.After(o.Now.Add(-contracts.GitHubCIReceiptTTL)):
		phase, reason = "unknown", CIReceiptWindowIncomplete
	}
	watermark := int64(max(o.RetainedThrough, o.Last))
	var requestWatermark *int64
	var requestEarliest *time.Time
	if checkpointPrefix && phase == "waiting" {
		requestWatermark, requestEarliest = &watermark, &earliest
	}
	var seen bool
	err := tx.QueryRow(ctx, `with prior_unknown as (
			select exists (select from ci_loss_recovery u where u.stream_epoch = $1 and u.first_seq = $2
				and u.phase = 'unknown' and u.unknown_reason = $8) as seen
		)
		insert into ci_loss_recovery as l
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason,
			 request_retained_through, request_earliest_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (stream_epoch, first_seq, last_seq) do update set
			request_retained_through = excluded.request_retained_through,
			request_earliest_at = coalesce(l.request_earliest_at, excluded.request_earliest_at)
		where l.request_retained_through is null and excluded.request_retained_through is not null
		returning (select seen from prior_unknown)`,
		o.Epoch, int64(o.First), int64(o.Last), watermark, earliest, observed, phase, reason, requestWatermark, requestEarliest).Scan(&seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if reason == CIReceiptWindowIncomplete && !seen {
		return reason, nil
	}
	return "", nil
}

// CaptureCILoss runs under the intake's lane lock, before the intake can advance that checkpoint,
// and captures the lost prefix applied+1..FirstSeq-1. This prefix can authorize requests when
// appliedAt is a known publish bound and the copies and receipts pass the repair's checks.
func CaptureCILoss(ctx context.Context, tx pgx.Tx, durable string, epoch int64, applied uint64, appliedAt time.Time,
	stream bus.NotificationStreamState) (unknown string, err error) {
	return CaptureCILossBound(ctx, tx, durable, epoch, applied, appliedAt, false, stream)
}

// CaptureCILossBound is CaptureCILoss with the bound's provenance: boundUnknown says appliedAt was
// not written by an apply of the position's epoch, so the work row's lower bound is unknown.
func CaptureCILossBound(ctx context.Context, tx pgx.Tx, durable string, epoch int64, applied uint64, appliedAt time.Time,
	boundUnknown bool, stream bus.NotificationStreamState) (unknown string, err error) {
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
	return captureCILossRange(ctx, tx, CILossObservation{Epoch: epoch, First: applied + 1, Last: stream.FirstSeq - 1,
		RetainedThrough: stream.LastSeq, Earliest: appliedAt, BoundUnknown: boundUnknown, Observed: stream.Now, Now: stream.Now}, true)
}

type lossCursor struct {
	id, epoch, first, last, watermark  int64
	earliest, observed, receiptThrough time.Time
	receiptEpoch                       int64
	phase                              string
	requestWatermark                   int64
	requestEarliest, requestThrough    *time.Time
	requestEpoch                       int64
	requestPhase                       string
	after                              lossPosition
	// proved says the union of the durable's proofs contains the range (ci_loss_proved), and
	// provedAfter is the stage-1 scan's position in the range's own receipts.
	proved      bool
	provedAfter lossPosition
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
	earliest_at, observed_at, phase, after_raw, after_receipt, after_guid,
	coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch,
	ci_loss_proved(stream_epoch, first_seq, last_seq), proved_after_raw, proved_after_receipt, proved_after_guid,
	coalesce(request_retained_through, 0), request_earliest_at,
	request_receipt_covered_at, request_receipt_covered_epoch, request_phase
	from ci_loss_recovery
	where phase in ('waiting', 'ready') or
		(not $2 and request_earliest_at is not null and request_phase in ('waiting', 'ready'))
	order by checked_at, id limit $1`

// lossCursorRow is where a row of pendingLossRanges scans into.
func lossCursorRow(c *lossCursor) []any {
	return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase,
		&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch,
		&c.proved, &c.provedAfter.raw, &c.provedAfter.receipt, &c.provedAfter.guid, &c.requestWatermark, &c.requestEarliest,
		&c.requestThrough, &c.requestEpoch, &c.requestPhase}
}

type interiorCursor struct {
	epoch, through int64
	after          lossPosition
}

type lossReceiptPass struct {
	processed, started int
	unknownConstrained bool
	databaseFailed     bool
	canceled           bool
}

const pendingInterior = `select p.stream_epoch, coalesce(c.through_seq,0), coalesce(c.after_raw,0),
	coalesce(c.after_receipt,0), coalesce(c.after_guid,'')
	from ci_event_positions p left join ci_loss_interior_scan c using (stream_epoch)
	where p.durable=$1 and p.worker=0 and p.stream_epoch > 0 and exists (
		select 1 from ci_receipt_debts d where d.stream_epoch=p.stream_epoch
		and d.raw_stream=$2
		and d.raw_seq > d.claimed_through and d.raw_seq > d.answered_through and not d.recovery_checked)`

// The operator records a gap before issuing the purge. Only use a recorded
// range after the copy stream confirms the entire range has left its prefix.
// This also finds purges committed before this intake created its checkpoint.
const uncapturedPurgeGaps = `from ci_event_gaps g
	where g.operator_purge and g.first_seq > 0 and g.last_seq >= g.first_seq
	and not exists (select 1 from ci_loss_recovery l where
		(l.stream_epoch,l.first_seq,l.last_seq) = (g.stream_epoch,g.first_seq,g.last_seq)
		and l.request_retained_through is not null)`

func (s *RepairStep) captureRecordedPurges(ctx context.Context, stream bus.NotificationStreamState) error {
	if stream.FirstSeq <= 1 || stream.FirstSeq > math.MaxInt64 || stream.LastSeq > math.MaxInt64 ||
		stream.LastSeq < stream.FirstSeq-1 || stream.Now.IsZero() {
		return nil
	}
	// One work row per extent, from the newest bound of the operator rows that name it: the latest
	// first-copy time and the latest inspection time, so the scan waits for the later observation.
	_, err := s.Pool.Exec(ctx, `with candidates as materialized (
		select g.stream_epoch, g.first_seq, g.last_seq, g.gap_from, g.id
		`+uncapturedPurgeGaps+` and g.stream_epoch=$1 and g.last_seq < $2
		order by g.id limit $4
	), first_observation as (
		select distinct on (stream_epoch, first_seq, last_seq) stream_epoch, first_seq, last_seq, gap_from
		from candidates order by stream_epoch, first_seq, last_seq, id
	)
	insert into ci_loss_recovery as l
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,request_retained_through,request_earliest_at)
	select f.stream_epoch,f.first_seq,f.last_seq,$3,max(g.gap_from),max(g.gap_to),'waiting',$3,f.gap_from
	from first_observation f join ci_event_gaps g using (stream_epoch,first_seq,last_seq)
	where g.operator_purge
	group by f.stream_epoch,f.first_seq,f.last_seq,f.gap_from
	on conflict (stream_epoch,first_seq,last_seq) do update
	set request_retained_through=excluded.request_retained_through,
		request_earliest_at=coalesce(l.request_earliest_at, excluded.request_earliest_at)
	where l.request_retained_through is null`,
		stream.Epoch, int64(stream.FirstSeq), int64(stream.LastSeq), lossRangesPerPass)
	return err
}

func (s *RepairStep) authorizeExpiredFetchedRange(ctx context.Context, c *lossCursor, stream bus.NotificationStreamState) error {
	if stream.LastSeq > math.MaxInt64 || stream.LastSeq < stream.FirstSeq-1 || stream.Now.IsZero() {
		return nil
	}
	watermark := int64(stream.LastSeq)
	err := s.Pool.QueryRow(ctx, `update ci_loss_recovery l
		set request_retained_through=$2, request_earliest_at=g.gap_from
		from (
			select gap_from from ci_event_gaps
			where stream_epoch=$3 and first_seq=$4 and last_seq=$5
				and reason=$6 and durable_proved and not unmeasured
			order by id limit 1
		) g
		where l.id=$1 and l.earliest_at=$7 and l.request_phase in ('waiting','ready')
			and l.request_retained_through is null and l.request_earliest_at is null
		returning l.request_earliest_at`,
		c.id, watermark, c.epoch, c.first, c.last, CIGapFetchedNotApplied, c.earliest).Scan(&c.requestEarliest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		c.requestWatermark = watermark
	}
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
			and (prior.claim_versioned or (prior.status_created_at, coalesce(prior.status_id, 0))
				is not distinct from (p.status_created_at, coalesce(p.status_id, 0)))
			and prior.claimed_through > 0 and prior.claimed_through >= p.raw_seq)
from page p order by p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

func (s *RepairStep) receiptPage(ctx context.Context, epoch, first, last int64, after lossPosition, limit int) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, func(r *lossReceipt) []any {
		return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
			&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.copySeq, &r.statusCreated, &r.statusID, &r.copyWait, &r.skippable}
	}, epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream())
}

func (s *RepairStep) recoverLoss(ctx context.Context) error {
	copyStream := s.Publisher.CopyStream()
	legacy := copyStream == bus.Stream
	if !legacy {
		// The repair writes the copy lane's work rows and claims, so it takes the lane, recording its
		// writer generation, before it reads or writes anything of the lane (TakeCILane).
		if err := s.takeCILane(ctx); err != nil {
			return err
		}
	}
	// A Dispatch of a release before the status-version rule can claim a receipt row that names a
	// status version, and never settle it, so its claim would keep the row out of every loss scan.
	if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, recovery_checked = false
		where claimed_through > 0 and not claim_versioned and status_created_at is not null`); err != nil {
		return err
	}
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
	// After the capture, so a purge's work row captured this pass takes a newer bound of its extent
	// before the pass reads its cursor.
	if err := s.rearmLossBounds(ctx); err != nil {
		return err
	}
	cursors, err := collect(ctx, s.Pool, pendingLossRanges, lossCursorRow, lossRangesPerPass, legacy)
	if err != nil {
		return err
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
	return errors.Join(probeErr, s.recoverPrefixes(ctx, cursors, stream, scanLeft, requestsLeft, seen, legacy))
}

// takeCILane takes the copy lane for the repair in a transaction of its own, which records the
// repair's writer generation (TakeCILane). It holds the lane only under the lane lock.
func (s *RepairStep) takeCILane(ctx context.Context) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := TakeCILane(ctx, tx, CILaneWriter{Writer: CILaneRepair, Generation: CILaneGeneration}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// rearmLockedLossBounds locks, in id order, the work rows that a gap row of their own extent gives
// a newer sound lower bound than the bound they were judged under (ci_loss_bound).
const rearmLockedLossBounds = `select l.id from ci_loss_recovery l
	where (l.phase in ('waiting', 'ready')
		or l.phase = 'unknown' and l.unknown_reason in ('receipt_window_incomplete', 'publish_bound_unknown'))
		and ci_loss_bound(l.stream_epoch, l.first_seq, l.last_seq, l.earliest_at) > greatest(l.earliest_at, l.receipt_covered_at)
	order by l.id limit $1 for update`

// rearmLossBounds moves each work row whose extent a later observation bounds more tightly back to
// waiting, from that newer bound, with its receipt coverage cleared and its cursor kept. It judges
// the rows it holds locked, in a second statement and so a fresh snapshot: a cover committed before
// the lock whose time reaches the new bound wins. When a row it moves was covered, it marks the open
// heads owed, as a coverage change does (recordLossCover). It reads no clock: the pass's window
// judgment then decides the row again (dedicatedReceiptsReady). A wait past the role's default
// statement_timeout fails the pass and changes nothing; the next pass tries again.
func (s *RepairStep) rearmLossBounds(ctx context.Context) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, rearmLockedLossBounds, lossRangesPerPass)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return err
	}
	rows, err = tx.Query(ctx, `with cur as (
			select l.id, ci_loss_range_covered(l) as was_covered,
				ci_loss_bound(l.stream_epoch, l.first_seq, l.last_seq, l.earliest_at) as at
			from ci_loss_recovery l where l.id = any($1::bigint[])
		)
		update ci_loss_recovery l set earliest_at = cur.at, phase = 'waiting', receipt_covered_at = null,
			receipt_covered_epoch = 0, unknown_reason = ''
		from cur where l.id = cur.id
			and cur.at > greatest(l.earliest_at, l.receipt_covered_at)
			and (l.phase in ('waiting', 'ready')
				or l.phase = 'unknown' and l.unknown_reason in ('receipt_window_incomplete', 'publish_bound_unknown'))
		returning cur.was_covered`, ids)
	if err != nil {
		return err
	}
	covered, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return err
	}
	for _, was := range covered {
		if was {
			if err := MarkOpenHeadsOwed(ctx, tx); err != nil {
				return err
			}
			break
		}
	}
	return tx.Commit(ctx)
}

func (s *RepairStep) recoverPrefixes(ctx context.Context, cursors []lossCursor, stream bus.NotificationStreamState,
	scanLeft, requestsLeft int, seen map[lanerepair.Object]bool, legacy bool) (err error) {
	var receipts receiptCoverage
	var readCoverage bool
	// Every range this pass visits moves to the back of the next pass's order (pendingLossRanges
	// orders by checked_at), whether the pass scanned it or passed it by, so ranges the pass cannot
	// serve yet never keep a later range out of the pass's limit.
	var visited []int64
	// The update runs also when the pass's deadline ended it, so a range that used up the deadline
	// does not stay at the front.
	defer func() {
		if len(visited) == 0 {
			return
		}
		bumpCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, bump := s.Pool.Exec(bumpCtx, `update ci_loss_recovery set checked_at = now() where id = any($1::bigint[])`, visited); bump != nil {
			err = errors.Join(err, bump)
		}
	}()
	for _, c := range cursors {
		if ctx.Err() != nil || scanLeft == 0 || requestsLeft == 0 {
			break
		}
		visited = append(visited, c.id)
		if stream.Epoch != c.epoch {
			if err := s.unknownLoss(ctx, c, "stream_identity_changed"); err != nil {
				return err
			}
			if !legacy && c.requestEarliest != nil {
				if _, err := s.Pool.Exec(ctx, `update ci_loss_recovery set request_phase='unknown'
					where id=$1 and request_phase in ('waiting','ready') and earliest_at=$2
						and request_receipt_covered_at is not distinct from $3`,
					c.id, c.earliest, c.requestThrough); err != nil {
					return err
				}
			}
			continue
		}
		auth := lossAuthority{id: c.id, earliest: c.earliest}
		if !legacy {
			pastRange := stream.FirstSeq > uint64(c.last)
			streamPassed := pastRange && stream.LastSeq >= uint64(c.watermark)
			if pastRange && c.proved && c.requestWatermark == 0 && c.requestEarliest == nil &&
				s.Publisher.CopyStream() == cievidence.CopiesStream {
				if err := s.authorizeExpiredFetchedRange(ctx, &c, stream); err != nil {
					return err
				}
			}
			if streamPassed && c.requestWatermark == 0 && c.requestEarliest != nil && stream.LastSeq <= math.MaxInt64 {
				updated, err := s.Pool.Exec(ctx, `update ci_loss_recovery set request_retained_through=$2
					where id=$1 and request_retained_through is null and request_earliest_at=$3`,
					c.id, int64(stream.LastSeq), *c.requestEarliest)
				if err != nil {
					return err
				}
				if updated.RowsAffected() == 1 {
					c.requestWatermark = int64(stream.LastSeq)
				}
			}
			checkRequest := pastRange && c.requestWatermark >= c.last && stream.LastSeq >= uint64(c.requestWatermark) &&
				c.requestEarliest != nil && (c.requestPhase == "waiting" || c.requestPhase == "ready")
			checkProof := (c.phase == "waiting" || c.phase == "ready") && (c.proved || streamPassed)
			if !checkProof && !checkRequest {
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
			requestReady := false
			if checkRequest {
				var err error
				requestReady, err = s.requestReceiptsReady(ctx, c, receipts)
				if err != nil {
					return err
				}
			}
			if checkProof {
				var err error
				if streamPassed {
					err = s.advanceCopyProof(ctx, c, stream, receipts)
				} else {
					_, err = s.dedicatedReceiptsReady(ctx, c, receipts)
				}
				if err != nil {
					return err
				}
			}
			if !requestReady {
				continue
			}
			applied, err := s.copyRequestRangeApplied(ctx, c, stream)
			if err != nil {
				return err
			}
			auth.requestEarliest = c.requestEarliest
			c.requestEpoch = receipts.stream.Epoch
			if !applied && c.proved {
				scanned, started, err := s.scanProvedRange(ctx, c, scanLeft, requestsLeft, seen, stream)
				if err != nil {
					return err
				}
				scanLeft, requestsLeft = scanLeft-scanned, requestsLeft-started
				continue
			}
			if !applied {
				continue
			}
		} else if c.phase == "waiting" {
			ready, err := s.legacyReceiptsReady(ctx, c, stream)
			if err != nil {
				return err
			}
			if !ready {
				continue
			}
		}
		page, err := s.receiptPage(ctx, c.epoch, c.first, c.last, c.after, scanLeft)
		if err != nil {
			return err
		}
		end := len(page) < scanLeft
		scanLeft -= len(page)
		pass, err := s.processLossReceipts(ctx, page, requestsLeft, seen, 0, auth, stream)
		if err != nil {
			return err
		}
		requestsLeft -= pass.started
		next := c.after
		finished := false
		if end && pass.processed == len(page) {
			next = lossPosition{}
			coveredAt := stream.Now
			if !legacy {
				coveredAt = receipts.coveredAt
			}
			finished = len(page) == 0 && c.after == (lossPosition{}) &&
				!coveredAt.Before(c.observed.Add(contracts.GitHubCIReceiptTTL))
		} else if pass.processed != 0 {
			r := page[pass.processed-1]
			next = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
		}
		// A re-arm raises earliest_at, so a pass that paged before it changes nothing here, even when
		// a later pass made the row ready again at the same cursor.
		if _, err := s.Pool.Exec(ctx, `update ci_loss_recovery set after_raw=$2, after_receipt=$3, after_guid=$4,
			checked_at=now(),
			phase=case when $10 and $5 then 'finished' else phase end,
			request_phase=case when not $10 and $5 then 'finished' else request_phase end
			where id=$1 and (after_raw,after_receipt,after_guid)=($6,$7,$8) and earliest_at=$9
				and (($10 and phase='ready') or (not $10 and request_phase='ready'
					and request_retained_through=$11 and request_earliest_at=$12
					and request_receipt_covered_epoch=$13 and request_receipt_covered_at >= $12))`,
			c.id, next.raw, next.receipt, next.guid, finished, c.after.raw, c.after.receipt, c.after.guid, c.earliest,
			legacy, c.requestWatermark, c.requestEarliest, receipts.stream.Epoch); err != nil {
			return err
		}
		s.log().Info("dispatch ci loss recovery: scan", "first_seq", c.first, "last_seq", c.last,
			"scanned", len(page), "processed", pass.processed, "finished", finished)
	}
	return ctx.Err()
}

func (s *RepairStep) copyRequestRangeApplied(ctx context.Context, c lossCursor, stream bus.NotificationStreamState) (bool, error) {
	if c.requestWatermark <= c.last || stream.FirstSeq > uint64(c.requestWatermark) {
		return true, nil
	}
	position, held, err := s.committedCopyPosition(ctx, c.epoch)
	return held && position >= c.requestWatermark, err
}

func (s *RepairStep) copyRangeApplied(ctx context.Context, c lossCursor, stream bus.NotificationStreamState, watermark int64) (bool, error) {
	if watermark <= c.last || stream.FirstSeq > uint64(watermark) {
		return true, nil
	}
	copies, err := s.Publisher.Bus.CIConsumerInfoOn(ctx, s.Publisher.CopyStream(), bus.DispatchCIDurable)
	if err != nil || !copies.Exists || copies.AckFloorStreamSeq < uint64(watermark) ||
		copies.Config.FilterSubject != cievidence.CopiesSubjects || len(copies.Config.FilterSubjects) != 0 ||
		copies.Config.DeliverPolicy != nats.DeliverAllPolicy || copies.Config.AckPolicy != nats.AckExplicitPolicy ||
		copies.Config.MaxDeliver > 0 {
		return false, err
	}
	var applied bool
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4)`,
		copyPositionKey(s.Publisher.CopyStream()), c.epoch, copies.Created, watermark).Scan(&applied)
	return applied, err
}

func (s *RepairStep) advanceCopyProof(ctx context.Context, c lossCursor, stream bus.NotificationStreamState, receipts receiptCoverage) error {
	ready, err := s.dedicatedReceiptsReady(ctx, c, receipts)
	if err != nil || !ready || receipts.coveredAt.Before(c.observed.Add(contracts.GitHubCIReceiptTTL)) {
		return err
	}
	applied, err := s.copyRangeApplied(ctx, c, stream, c.watermark)
	if err != nil || !applied {
		return err
	}
	_, err = s.recordLossCover(ctx, `phase='finished'`,
		`l.phase='ready' and l.earliest_at=$2 and l.receipt_covered_epoch=$3
			and (l.after_raw,l.after_receipt,l.after_guid)=(0,0,'')
			and not exists (select 1 from ci_receipt_debts d where d.stream_epoch=l.stream_epoch and d.raw_stream=$4
				and ci_receipt_exact_copy_seq(d.copy_seq, d.raw_seq) between l.first_seq and l.last_seq
				and d.raw_seq <= l.last_seq and d.raw_seq > d.claimed_through
				and d.raw_seq > d.answered_through and not d.recovery_checked)`,
		c.id, c.earliest, receipts.stream.Epoch, s.Publisher.CopyStream())
	return err
}

// scanProvedRange reads a proved range while its ordinary request gate waits for the committed
// copy position. It reads only the receipts of the range's own copies, c.first..c.last,
// which the durable's proofs show no consumer will apply, under the range's authority, from the
// range's stage-1 position (proved_after_*). The position persists per range, so receipts declined
// early in the range never keep a later one from its read; at the range's end it returns to the
// start, so a later pass reads again what stayed open. Stage 1 never finishes a range and never
// moves the gated scan's position (after_*): only the gated scan from the stream's first copy
// finishes it. The update judges the row the pass paged: still ready, at the same stage-1
// position, under the same bound.
func (s *RepairStep) scanProvedRange(ctx context.Context, c lossCursor, scanLeft, requestsLeft int,
	seen map[lanerepair.Object]bool, copies bus.NotificationStreamState) (scanned, started int, err error) {
	page, err := s.receiptPage(ctx, c.epoch, c.first, c.last, c.provedAfter, scanLeft)
	if err != nil {
		return 0, 0, err
	}
	pass, err := s.processLossReceipts(ctx, page, requestsLeft, seen, 0,
		lossAuthority{id: c.id, earliest: c.earliest, requestEarliest: c.requestEarliest, stageOne: true}, copies)
	processed, started := pass.processed, pass.started
	if err != nil {
		return len(page), started, err
	}
	next := c.provedAfter
	if len(page) < scanLeft && processed == len(page) {
		next = lossPosition{}
	} else if processed != 0 {
		r := page[processed-1]
		next = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return len(page), started, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockCILane(ctx, tx); err != nil {
		return len(page), started, err
	}
	if _, err := tx.Exec(ctx, `update ci_loss_recovery set proved_after_raw=$2, proved_after_receipt=$3, proved_after_guid=$4,
		checked_at=now()
		where id=$1 and request_phase='ready' and (proved_after_raw,proved_after_receipt,proved_after_guid)=($5,$6,$7) and earliest_at=$8
			and request_retained_through=$11 and request_earliest_at=$12 and request_receipt_covered_epoch=$13
			and request_receipt_covered_at >= $12
			and exists (select from ci_lane_writers where lane=$9 and generation=$10)`,
		c.id, next.raw, next.receipt, next.guid, c.provedAfter.raw, c.provedAfter.receipt, c.provedAfter.guid, c.earliest,
		bus.DispatchCICopiesPosition, CILaneGeneration, c.requestWatermark, c.requestEarliest, c.requestEpoch); err != nil {
		return len(page), started, err
	}
	if err := tx.Commit(ctx); err != nil {
		return len(page), started, err
	}
	s.log().Info("dispatch ci loss recovery: proved range scan", "first_seq", c.first, "last_seq", c.last,
		"scanned", len(page), "processed", processed)
	return len(page), started, nil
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
	pass, probeErr := s.processLossReceipts(ctx, page, requests, seen, int64(stream.LastSeq), lossAuthority{}, stream)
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
		err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_receipt_debts
			where stream_epoch=$1 and raw_stream=$2 and ci_receipt_exact_copy_seq(copy_seq, raw_seq) between $3 and $4
				and raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked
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
		_, err = s.Pool.Exec(ctx, `insert into ci_loss_interior_scan
			(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,$2,$3,$4,$5)
			on conflict (stream_epoch) do update set through_seq=excluded.through_seq,
			after_raw=excluded.after_raw,after_receipt=excluded.after_receipt,after_guid=excluded.after_guid`,
			c.epoch, through, next.raw, next.receipt, next.guid)
	}
	return len(page), pass.started, errors.Join(probeErr, err)
}

// lossAuthority names the work range a prefix scan pages for, with the bound it paged under: a
// claim of an aged receipt holds only while that range is still ready under that bound
// (claimExpiredReceipt). The interior scan names none.
type lossAuthority struct {
	id              int64
	earliest        time.Time
	requestEarliest *time.Time
	stageOne        bool
}

func (s *RepairStep) processLossReceipts(ctx context.Context, page []lossReceipt, requests int,
	seen map[lanerepair.Object]bool, interiorThrough int64, auth lossAuthority, copies bus.NotificationStreamState) (pass lossReceiptPass, err error) {
	var proofs []bus.SequenceResult
	var proofIndex []int
	firstUnknown := len(page)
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
			proofs = s.Publisher.Bus.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{Epoch: page[0].epoch}, targets)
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
		if r.skippable {
			if err := s.skipLossReceipt(ctx, r.receiptDebt); err != nil {
				pass.canceled = ctx.Err() != nil
				pass.databaseFailed = true
				pass.processed = min(pass.processed, retryBefore)
				return pass, err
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
			if sent, err := s.readExpiredReceipt(ctx, r.receiptDebt, interiorThrough != 0, auth, copies); err != nil {
				var databaseErr *receiptDatabaseError
				if errors.As(err, &databaseErr) {
					pass.databaseFailed = true
				}
				if interiorThrough != 0 && !sent {
					retryBefore = min(retryBefore, i)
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
		if r.skippable || seen[key] || r.rawSeq <= 0 || r.receiptSeq <= r.rawSeq || r.receiptSeq > through {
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
	stream          bus.NotificationStreamState
	epochChanged    bool
	caughtUp        bool
	requestCaughtUp bool
	coveredAt       time.Time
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
	if r.epochChanged || after.Epoch <= 0 || before.LastSeq > math.MaxInt64 || after.LastSeq < before.LastSeq || !consumer.Exists ||
		consumer.Created <= 0 || consumer.Config.FilterSubject != cievidence.ReceiptsSubjects ||
		len(consumer.Config.FilterSubjects) != 0 || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, nil
	}
	var ledgerProved bool
	err = s.Pool.QueryRow(ctx, `select count(*) > 0, coalesce(bool_or(ack_unproved_at is null and ledger_from < $5), false)
		from ci_event_positions where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4`,
		cievidence.ReceiptsDurable, after.Epoch, consumer.Created, int64(before.LastSeq), int64(before.FirstSeq)).
		Scan(&r.requestCaughtUp, &ledgerProved)
	r.caughtUp = ledgerProved && consumer.Config.DeliverPolicy == nats.DeliverAllPolicy &&
		consumer.Config.AckPolicy == nats.AckExplicitPolicy && consumer.Config.MaxDeliver <= 0
	if r.requestCaughtUp {
		// The receipt tail observed with this clock sample is committed. New
		// receipts do not move this pass's coverage cutoff.
		r.coveredAt = before.Now
	}
	return r, err
}

const receiptLead = time.Minute + 2*5*time.Minute

func (s *RepairStep) requestReceiptsReady(ctx context.Context, c lossCursor, r receiptCoverage) (bool, error) {
	state := r.stream
	retention := contracts.GitHubCIReceiptTTL
	if state.MaxAge > 0 {
		retention = min(retention, state.MaxAge)
	}
	start := *c.requestEarliest
	if c.requestEpoch > 0 && c.requestThrough != nil && c.requestThrough.After(start) {
		start = *c.requestThrough
	}
	incomplete := r.epochChanged || state.Epoch <= 0 || c.requestEpoch != 0 && c.requestEpoch != state.Epoch ||
		state.Now.IsZero() || start.IsZero() || time.UnixMicro(state.Epoch).After(start) || start.After(state.Now) ||
		!start.After(state.Now.Add(-retention)) || state.FirstSeq > 1 && (state.FirstTime.IsZero() || state.FirstTime.After(start))
	phase, covered, epoch := "unknown", c.requestThrough, c.requestEpoch
	if !incomplete {
		if !r.requestCaughtUp || r.coveredAt.IsZero() || r.coveredAt.Before(start) || r.coveredAt.After(state.Now) {
			return false, nil
		}
		phase, covered, epoch = "ready", &r.coveredAt, state.Epoch
	}
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set request_phase=$2,
		request_receipt_covered_at=greatest(request_receipt_covered_at,$3), request_receipt_covered_epoch=$4
		where id=$1 and request_phase in ('waiting','ready') and earliest_at=$5
			and request_retained_through=$6 and request_earliest_at=$7 and request_receipt_covered_epoch=$8
			and request_receipt_covered_at is not distinct from $9`,
		c.id, phase, covered, epoch, c.earliest, c.requestWatermark, *c.requestEarliest, c.requestEpoch, c.requestThrough)
	return err == nil && !incomplete && tag.RowsAffected() != 0, err
}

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
		`l.phase in ('waiting','ready') and l.receipt_covered_epoch=$4 and l.earliest_at=$5`, c.id, r.coveredAt, state.Epoch, c.receiptEpoch, c.earliest)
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

func (s *RepairStep) markLossReady(ctx context.Context, c lossCursor) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set phase='ready' where id=$1 and phase='waiting'`, c.id)
	return err == nil && tag.RowsAffected() != 0, err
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
