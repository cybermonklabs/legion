package cievents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const (
	lossReceiptScanLimit   = 128
	lossReceiptRowsPerRead = 4
	lossRangesPerPass      = 8
	readRequests           = 11
)

// CIIntakeGapAlertMessage is the message of the ERROR line that a recorded gap in the CI lane writes, for a
// deployment's alert to match.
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
	phase                              string
	after                              lossPosition
}

type lossPosition struct {
	raw, receipt int64
	guid         string
}

type lossReceipt struct {
	receiptDebt
	skippable bool
	claimed   bool
}

const pendingLossRanges = `select id, stream_epoch, first_seq, last_seq, retained_through,
	earliest_at, observed_at, phase, after_raw, after_receipt, after_guid,
	coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch from ci_loss_recovery
	where phase in ('waiting', 'ready') order by checked_at, id`

type interiorCursor struct {
	epoch, through int64
	after          lossPosition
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

const rangeAccounts = `select distinct split_part(r.repo, '/', 1) from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $7
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
	order by 1`

const rangeReceipts = `with page as materialized (
	select r.* from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $8
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
		and split_part(r.repo, '/', 1) = $9
		and case when r.kind = 'status' then not $11::boolean else not $10::boolean end
	order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7
)` + receiptsOnThePage + ` order by p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

// One head after the other: the oldest receipts of all the heads together take a read of every receipt
// that they owe, 0.5 seconds for 475 heads, and those of one head after the other 6 milliseconds.
const askedReceipts = `with page as materialized (
	select r.*, h.place from unnest($9::text[], $10::text[]) with ordinality h(repo, head_sha, place)
	cross join lateral (select * from ci_receipt_debts r
		where r.repo = h.repo and r.head_sha = h.head_sha and r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $8
			and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
			and (h.place > $13 or (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6))
			and case when r.kind = 'status' then not $12::boolean else not $11::boolean end
		order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7) r
	where h.place >= $13 limit $7
)` + receiptsOnThePage + ` order by p.place, p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

const receiptsOnThePage = `
select p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt, p.stream_epoch, p.raw_seq, p.delivery_guid,
	coalesce(p.receipt_seq,0), not exists (select 1 from ci_receipt_uncovered u where
		(u.repo,u.head_sha,u.kind,u.object_id,u.context,u.attempt,u.stream_epoch,u.delivery_guid) =
		(p.repo,p.head_sha,p.kind,p.object_id,p.context,p.attempt,p.stream_epoch,p.delivery_guid))
	or exists (select 1 from ci_event_parked x where x.delivery = p.delivery_guid and x.kind = p.kind and x.reason in ('no_handler', 'lock_conflict')),
	exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch=p.stream_epoch and prior.raw_stream=p.raw_stream and prior.repo=p.repo and prior.kind=p.kind
			and (p.kind <> 'status' or prior.head_sha=p.head_sha) and prior.object_id=p.object_id
			and prior.context=p.context and prior.attempt=p.attempt
			and prior.claimed_through > 0 and prior.claimed_through >= p.raw_seq)
from page p`

const firstReceiptLeftOut = `select r.raw_seq, coalesce(r.receipt_seq,0) from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $7
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
		and split_part(r.repo, '/', 1) = $8 and case when r.kind = 'status' then $10::boolean else $9::boolean end
	order by 1, 2 limit 1`

func (s *RepairStep) pageUnderLimits(ctx context.Context, sc *accountScan, epoch, first, last int64, after lossPosition, limit int) ([]lossReceipt, error) {
	full := sc.reads.full()
	if full != (gitHubLimits{}) {
		left, err := collect(ctx, s.Pool, firstReceiptLeftOut, func(at *lossPosition) []any { return []any{&at.raw, &at.receipt} },
			epoch, first, last, after.raw, after.receipt, after.guid, s.Publisher.CopyStream(), sc.reads.account, full.rest, full.graphQL)
		if err != nil {
			return nil, err
		}
		for _, at := range left {
			sc.leaveOut(at)
		}
	}
	return s.receiptPage(ctx, sc.reads.account, epoch, first, last, after, limit, full)
}

func (s *RepairStep) receiptPage(ctx context.Context, account string, epoch, first, last int64, after lossPosition, limit int,
	full gitHubLimits) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, (*lossReceipt).columns,
		epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream(), account, full.rest, full.graphQL)
}

type askedPosition struct {
	head int
	lossPosition
}

func (s *RepairStep) askedReceiptPage(ctx context.Context, repos, shas []string, epoch, first, last int64, after askedPosition, limit int,
	full gitHubLimits) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, askedReceipts, (*lossReceipt).columns,
		epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream(), repos, shas, full.rest, full.graphQL, after.head+1)
}

func (r *lossReceipt) columns() []any {
	return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
		&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.skippable, &r.claimed}
}

type rangeScan struct {
	next               lossPosition
	complete, blocked  bool
	scanned, processed int
}

func (s *RepairStep) scanAccounts(ctx context.Context, p *repairPass, epoch, first, last int64, after lossPosition,
	plan func(*accountScan) error) ([]*accountScan, error) {
	accounts, err := collect(ctx, s.Pool, rangeAccounts, func(a *string) []any { return []any{a} },
		epoch, first, last, after.raw, after.receipt, after.guid, s.Publisher.CopyStream())
	if err != nil {
		return nil, err
	}
	scans := make([]*accountScan, 0, len(accounts))
	for _, account := range accounts {
		scans = append(scans, &accountScan{reads: s.installationOf(ctx, p, account)})
	}
	var wg sync.WaitGroup
	for _, sc := range scans {
		wg.Go(func() {
			wait := s.startReads(ctx, sc)
			sc.err = plan(sc)
			s.sendGathered(ctx, sc)
			close(sc.queue)
			wait()
		})
	}
	wg.Wait()
	return scans, nil
}

func resumeAfter(scans []*accountScan, after lossPosition) (next lossPosition, complete bool) {
	complete = true
	for _, sc := range scans {
		handled := sc.handled()
		if sc.end && handled == len(sc.page) && !sc.leftOut {
			continue
		}
		at := after
		if handled > 0 {
			r := sc.page[handled-1]
			at = lossPosition{r.rawSeq, r.receiptSeq, r.delivery}
		}
		if sc.leftOut {
			at = earlierPosition(at, sc.leftAt)
		}
		if complete {
			next, complete = at, false
		} else {
			next = earlierPosition(next, at)
		}
	}
	return next, complete
}

func (s *RepairStep) scanRange(ctx context.Context, p *repairPass, epoch, first, last int64, after lossPosition) (rangeScan, error) {
	scans, err := s.scanAccounts(ctx, p, epoch, first, last, after, func(sc *accountScan) error {
		return s.planAccount(ctx, p, sc, epoch, first, last, after)
	})
	if err != nil {
		return rangeScan{next: after}, err
	}
	var result rangeScan
	for _, sc := range scans {
		if sc.err != nil {
			return rangeScan{next: after}, sc.err
		}
		result.scanned += len(sc.page)
		result.processed += sc.handled()
		result.blocked = result.blocked || sc.blocked
	}
	result.next, result.complete = resumeAfter(scans, after)
	return result, ctx.Err()
}

func earlierPosition(a, b lossPosition) lossPosition {
	switch {
	case a.raw != b.raw:
		if a.raw < b.raw {
			return a
		}
		return b
	case a.receipt != b.receipt:
		if a.receipt < b.receipt {
			return a
		}
		return b
	case a.guid == b.guid:
		return a
	}
	return lossPosition{raw: a.raw, receipt: a.receipt}
}

func rewindLossCursors(ctx context.Context, tx pgx.Tx, epoch int64, released []lossPosition) error {
	if len(released) == 0 {
		return nil
	}
	raws, receipts, guids := make([]int64, len(released)), make([]int64, len(released)), make([]string, len(released))
	for i, p := range released {
		raws[i], receipts[i], guids[i] = p.raw, p.receipt, p.guid
	}
	if _, err := tx.Exec(ctx, `update ci_loss_recovery l set after_raw = e.raw, after_receipt = e.receipt, after_guid = '',
			checked_at = '-infinity'
		from (
			select distinct on (r.id) r.id, p.raw, p.receipt, p.guid
			from ci_loss_recovery r join unnest($2::bigint[], $3::bigint[], $4::text[]) as p(raw, receipt, guid)
				on p.raw between r.first_seq and r.last_seq
			where r.stream_epoch = $1 and r.phase in ('waiting', 'ready')
			order by r.id, p.raw, p.receipt, p.guid
		) e
		where l.id = e.id and (l.after_raw, l.after_receipt, l.after_guid) >= (e.raw, e.receipt, e.guid)`,
		epoch, raws, receipts, guids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update ci_loss_interior_scan c set after_raw = e.raw, after_receipt = e.receipt, after_guid = ''
		from (
			select p.raw, p.receipt, p.guid from unnest($2::bigint[], $3::bigint[], $4::text[]) as p(raw, receipt, guid)
			order by p.raw, p.receipt, p.guid limit 1
		) e
		where c.stream_epoch = $1 and (c.after_raw, c.after_receipt, c.after_guid) >= (e.raw, e.receipt, e.guid)`,
		epoch, raws, receipts, guids)
	return err
}

func (s *RepairStep) planAccount(ctx context.Context, p *repairPass, sc *accountScan, epoch, first, last int64,
	after lossPosition) error {
	r, from := sc.reads, after
	for {
		if r.halted() {
			sc.blocked = sc.blocked || len(sc.page) == 0
			return nil
		}
		room := r.left()
		for room <= 0 && sc.waitForRoom(ctx) {
			room = r.left()
		}
		limit := min(room*lossReceiptRowsPerRead, r.rowsLeft())
		if room <= 0 || limit <= 0 || ctx.Err() != nil {
			sc.blocked = sc.blocked || len(sc.page) == 0
			return nil
		}
		page, err := s.pageUnderLimits(ctx, sc, epoch, first, last, from, limit)
		if err != nil {
			return err
		}
		start := len(sc.page)
		sc.page = append(sc.page, page...)
		r.scanned += len(page)
		stopped, err := s.planReads(ctx, p, sc, start)
		if err != nil {
			return err
		}
		if len(page) < limit {
			sc.end = true
			return nil
		}
		if stopped {
			return nil
		}
		tail := page[len(page)-1]
		from = lossPosition{tail.rawSeq, tail.receiptSeq, tail.delivery}
	}
}

func (s *RepairStep) planReads(ctx context.Context, p *repairPass, sc *accountScan, start int) (stopped bool, err error) {
	for i := start; i < len(sc.page); i++ {
		r := sc.page[i]
		if ctx.Err() != nil {
			return true, nil
		}
		key := receiptObjectKey(r.object)
		if sc.reads.seen[key] && sc.reads.grouped[key] {
			sc.reads.scanned--
		}
		if r.skippable || r.claimed && !sc.reads.seen[key] {
			if err := s.skipLossReceipt(ctx, r.receiptDebt); err != nil {
				return true, err
			}
		} else if !sc.reads.seen[key] {
			state, spent := s.readableInTurn(ctx, p, sc, r.object)
			if spent {
				return true, nil
			}
			if state == repoReadable {
				given, err := s.giveOut(ctx, sc, &readJob{debt: r.receiptDebt, at: i})
				switch {
				case err != nil || given == noPlaceLeft:
					return true, err
				case given == noQueryLeft:
					state = repoLimitFull
				}
			}
			switch {
			case state == repoLimitFull:
				sc.leaveOut(lossPosition{raw: r.rawSeq, receipt: r.receiptSeq})
				sc.reads.scanned--
			case state == repoUnreadable && sc.leftOut:
				sc.reads.scanned--
			}
		}
		sc.processed++
	}
	return false, nil
}

func (s *RepairStep) recoverLoss(ctx context.Context, p *repairPass) error {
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
	})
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
	if s.streamRoom(ctx, &p.lostStop) != nil {
		return ctx.Err()
	}
	if stream.Epoch <= 0 {
		stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
		if err != nil {
			return err
		}
	}
	var probeErr error
	if len(interior) != 0 && interior[0].epoch == stream.Epoch && stream.FirstSeq > 0 &&
		stream.FirstSeq <= stream.LastSeq && stream.LastSeq <= math.MaxInt64 {
		probeErr = s.recoverInterior(ctx, p, interior[0], stream, len(cursors) != 0)
	}
	return errors.Join(probeErr, s.recoverPrefixes(ctx, p, cursors, stream, legacy))
}

func (s *RepairStep) recoverPrefixes(ctx context.Context, p *repairPass, cursors []lossCursor, stream bus.NotificationStreamState,
	legacy bool) error {
	var receipts receiptCoverage
	var readCoverage bool
	reached := 0
	for _, c := range cursors {
		if ctx.Err() != nil || reached == lossRangesPerPass {
			break
		}
		if stream.Epoch != c.epoch {
			if err := s.unknownLoss(ctx, c, "stream_identity_changed"); err != nil {
				return err
			}
			continue
		}
		if !legacy {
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
		} else if c.phase == "waiting" {
			ready, err := s.legacyReceiptsReady(ctx, c, stream)
			if err != nil {
				return err
			}
			if !ready {
				continue
			}
		}
		scan, err := s.scanRange(ctx, p, c.epoch, c.first, c.last, c.after)
		if err != nil {
			return err
		}
		if !scan.complete && scan.scanned == 0 {
			continue
		}
		finished := false
		if scan.complete {
			coveredAt := stream.Now
			if !legacy {
				coveredAt = receipts.coveredAt
			}
			finished = scan.scanned == 0 && c.after == (lossPosition{}) &&
				!coveredAt.Before(c.observed.Add(contracts.GitHubCIReceiptTTL))
		}
		next := scan.next
		if err := s.Pool.QueryRow(ctx, `update ci_loss_recovery l set after_raw=$2, after_receipt=$3, after_guid=$4,
			checked_at=case when $9 then checked_at else now() end,
			phase=case when $5 and not exists (select 1 from ci_receipt_debts u where u.raw_stream=$10 and u.stream_epoch=l.stream_epoch
				and u.raw_seq between l.first_seq and l.last_seq and u.claimed_through >= u.raw_seq
				and u.claimed_through > u.answered_through and u.claimed_at is distinct from 'infinity') then 'finished' else 'ready' end
			where id=$1 and phase='ready' and (after_raw,after_receipt,after_guid)=($6,$7,$8)
			returning phase='finished'`,
			c.id, next.raw, next.receipt, next.guid, finished, c.after.raw, c.after.receipt, c.after.guid, scan.blocked,
			s.Publisher.CopyStream()).Scan(&finished); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if scan.complete || next != c.after {
			reached++
		}
		s.log().Info("dispatch ci loss recovery: scan", "first_seq", c.first, "last_seq", c.last,
			"scanned", scan.scanned, "processed", scan.processed, "finished", finished)
	}
	return ctx.Err()
}

func (s *RepairStep) recoverInterior(ctx context.Context, p *repairPass, c interiorCursor, stream bus.NotificationStreamState,
	share bool) error {
	first, last, through := int64(stream.FirstSeq), int64(stream.LastSeq), c.through
	if through == 0 {
		through = last
	}
	scans, err := s.scanAccounts(ctx, p, c.epoch, first, through, c.after, func(sc *accountScan) error {
		return s.planInterior(ctx, p, sc, c, first, through, last, share)
	})
	if err != nil {
		return err
	}
	var probeErr error
	var unknownConstrained, databaseFailed bool
	for _, sc := range scans {
		probeErr = errors.Join(probeErr, sc.err)
		sc.settleInterior()
		unknownConstrained = unknownConstrained || sc.unknownConstrained
		databaseFailed = databaseFailed || sc.databaseFailed
	}
	if ctx.Err() != nil {
		return errors.Join(probeErr, ctx.Err())
	}
	if unknownConstrained && databaseFailed {
		return probeErr
	}
	if unknownConstrained {
		for _, sc := range scans {
			sc.processed = min(sc.processed, sc.retryBefore)
		}
	}
	next, complete := resumeAfter(scans, c.after)
	if complete && probeErr == nil {
		through = 0
	} else if next == c.after && unknownConstrained && c.after != (lossPosition{}) {
		var wrap bool
		if err := s.Pool.QueryRow(ctx, `select exists (select 1 from ci_receipt_debts
			where stream_epoch=$1 and raw_stream=$2 and raw_seq between $3 and $4
				and raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked
				and (raw_seq,coalesce(receipt_seq,0),delivery_guid) <= ($5,$6,$7))`,
			c.epoch, s.Publisher.CopyStream(), first, through,
			c.after.raw, c.after.receipt, c.after.guid).Scan(&wrap); err != nil {
			return errors.Join(probeErr, err)
		}
		if wrap {
			next = lossPosition{}
		}
	}
	if next != c.after || probeErr == nil && through != c.through {
		_, err = s.Pool.Exec(ctx, `insert into ci_loss_interior_scan
			(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,$2,$3,$4,$5)
			on conflict (stream_epoch) do update set through_seq=excluded.through_seq,
			after_raw=excluded.after_raw,after_receipt=excluded.after_receipt,after_guid=excluded.after_guid`,
			c.epoch, through, next.raw, next.receipt, next.guid)
	}
	return errors.Join(probeErr, err)
}

func (s *RepairStep) planInterior(ctx context.Context, p *repairPass, sc *accountScan, c interiorCursor,
	first, through, last int64, share bool) error {
	r, scan := sc.reads, lossReceiptScanLimit
	if share {
		scan /= 2
	}
	page, err := s.pageUnderLimits(ctx, sc, c.epoch, first, through, c.after, scan)
	if err == nil && s.knownLimitFull(r, page) {
		page, err = s.pageUnderLimits(ctx, sc, c.epoch, first, through, c.after, scan)
	}
	if err != nil {
		sc.databaseFailed = true
		return err
	}
	sc.page, sc.end, sc.retryBefore = page, len(page) < scan, len(page)
	var proofs []bus.SequenceResult
	firstUnknown := len(page)
	proofIndex, selected := selectInteriorReceipts(page, r.seen, last)
	if selected != 0 {
		targets := make([]bus.SequenceTarget, selected)
		for i, row := range page {
			if index := proofIndex[i]; index >= 0 {
				targets[index] = bus.SequenceTarget{Sequence: uint64(row.rawSeq), ReceiptSequence: uint64(row.receiptSeq)}
			}
		}
		proofs = s.Publisher.Bus.ReadSequencePresence(ctx, bus.SequenceBinding{Epoch: c.epoch}, targets)
		if cause := ctx.Err(); cause != nil {
			for _, proof := range proofs {
				if errors.Is(proof.Err, cause) {
					return proof.Err
				}
			}
			return cause
		}
		for i, index := range proofIndex {
			if index >= 0 && proofs[index].Presence == bus.SequenceUnknown {
				firstUnknown = i
				break
			}
		}
	}
	sc.unknownConstrained = firstUnknown < len(page)
	sc.proved = []int64{}
	for i, index := range proofIndex[:firstUnknown] {
		if index >= 0 && proofs[index].Presence == bus.SequenceAbsent {
			sc.proved = append(sc.proved, page[i].rawSeq)
		}
	}
	for i, row := range page {
		most := r.allowance
		if share {
			most = max(1, most/2)
		}
		if ctx.Err() != nil || r.halted() || len(sc.jobs)+len(sc.gathered) >= most {
			return nil
		}
		if i == firstUnknown {
			return proofs[proofIndex[i]].Err
		}
		key := receiptObjectKey(row.object)
		switch {
		case row.skippable || row.claimed && !r.seen[key]:
			if err := s.skipLossReceipt(ctx, row.receiptDebt); err != nil {
				sc.databaseFailed = true
				return err
			}
		case r.seen[key], proofIndex[i] < 0, proofs[proofIndex[i]].Presence == bus.SequencePresent:
		default:
			state, spent := s.readableInTurn(ctx, p, sc, row.object)
			if ctx.Err() != nil || r.halted() {
				return nil
			}
			if state != repoLimitFull && !spent && state != repoReadable {
				sc.retryBefore = min(sc.retryBefore, i)
				break
			}
			if state != repoLimitFull {
				j := &readJob{debt: row.receiptDebt, ctx: r.ctx, interior: true, at: i}
				given := noPlaceLeft
				if !spent {
					if given, err = s.giveOut(ctx, sc, j); err != nil {
						sc.databaseFailed = true
						return err
					}
				}
				switch given {
				case noPlaceLeft:
					r.seen[key] = true
					sc.give(j)
				case noQueryLeft:
					state = repoLimitFull
				}
			}
			if state == repoLimitFull {
				sc.leaveOut(lossPosition{raw: row.rawSeq, receipt: row.receiptSeq})
			}
		}
		sc.processed++
	}
	return nil
}

func (s *RepairStep) knownLimitFull(r *installationReads, page []lossReceipt) bool {
	if len(page) == 0 || r.installation != 0 {
		return false
	}
	owner, name, _ := strings.Cut(page[0].object.Repo, "/")
	id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name)
	if !known {
		return false
	}
	rest, graphQL := s.limitFull(r, id, githubrate.Core), s.limitFull(r, id, githubrate.GraphQL)
	return rest || graphQL
}

func selectInteriorReceipts(page []lossReceipt, seen map[lanerepair.Object]bool, through int64) ([]int, int) {
	indexes := make([]int, len(page))
	count := 0
	for i, r := range page {
		indexes[i] = -1
		key := receiptObjectKey(r.object)
		if r.skippable || r.claimed || seen[key] || r.rawSeq <= 0 || r.receiptSeq <= r.rawSeq || r.receiptSeq > through {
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
		len(consumer.Config.FilterSubjects) != 0 || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, nil
	}
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4)`,
		cievidence.ReceiptsDurable, after.Epoch, consumer.Created, int64(before.LastSeq)).Scan(&r.caughtUp)
	if r.caughtUp {
		// The receipt tail observed with this clock sample is committed. New
		// receipts do not move this pass's coverage cutoff.
		r.coveredAt = before.Now
	}
	return r, err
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

func (s *RepairStep) markLossReady(ctx context.Context, c lossCursor) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `update ci_loss_recovery set phase='ready' where id=$1 and phase='waiting'`, c.id)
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
