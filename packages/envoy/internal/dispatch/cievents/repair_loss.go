package cievents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	lossReceiptScanLimit   = 128
	lossReceiptRowsPerRead = 4
	lossRangesPerPass      = 8
	retainedCopyScan       = 256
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

func copyPositionKey(stream string) string {
	if stream == bus.Stream {
		return bus.DispatchCIDurable
	}
	return bus.DispatchCICopiesPosition
}

func (s *RepairStep) copyRetained(ctx context.Context, d receiptDebt, boundary uint64) (bool, error) {
	retained, err := s.copiesRetained(ctx, []receiptDebt{d}, boundary)
	return err == nil && retained[0], err
}

func (s *RepairStep) copiesRetained(ctx context.Context, debts []receiptDebt, boundary uint64) ([]bool, error) {
	retained, stream := make([]bool, len(debts)), s.Publisher.CopyStream()
	if stream != cievidence.CopiesStream {
		return retained, nil
	}
	type subject struct {
		after      uint64
		places     []int
		deliveries map[string]bool
	}
	subjects := map[string]*subject{}
	for i, d := range debts {
		if d.rawSeq <= 0 || d.delivery == "" {
			continue
		}
		owner, repo, err := d.object.OwnerRepo()
		if err != nil {
			return nil, err
		}
		filter := cievidence.CopiesSubjectPrefix + contracts.SanitizeSubjectSegment(owner) + "." +
			contracts.SanitizeSubjectSegment(repo) + "." + contracts.SanitizeSubjectSegment(d.object.Kind) + ".*"
		under := subjects[filter]
		if under == nil {
			under = &subject{after: uint64(d.rawSeq) - 1, deliveries: map[string]bool{}}
			subjects[filter] = under
		}
		under.after = min(under.after, uint64(d.rawSeq)-1)
		under.places, under.deliveries[d.delivery] = append(under.places, i), true
	}
	if len(subjects) == 0 {
		return retained, nil
	}
	copies, err := s.Publisher.Bus.CIConsumerInfoOn(ctx, stream, bus.DispatchCIDurable)
	if err != nil {
		return nil, err
	}
	var floor uint64
	if copies.Exists && copies.Config.FilterSubject == cievidence.CopiesSubjects &&
		len(copies.Config.FilterSubjects) == 0 && copies.Config.DeliverPolicy == nats.DeliverAllPolicy &&
		copies.Config.AckPolicy == nats.AckExplicitPolicy {
		floor = copies.AckFloorStreamSeq
	}
	for filter, under := range subjects {
		found, complete, err := s.Publisher.Bus.CIDeliveriesRetained(ctx, stream, filter, max(floor, under.after), boundary,
			under.deliveries, retainedCopyScan)
		if err != nil {
			return nil, err
		}
		for _, i := range under.places {
			retained[i] = !complete || found[debts[i].delivery]
		}
	}
	return retained, nil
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
	where phase in ('waiting', 'ready') order by stream_epoch, first_seq, id`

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

const lossRanges = `unnest($1::bigint[], $2::bigint[], $3::bigint[], $4::bigint[], $5::bigint[], $6::text[])
	with ordinality as c(stream_epoch, first_seq, last_seq, after_raw, after_receipt, after_guid, n)`

var owedInRange = `r.stream_epoch = c.stream_epoch and r.raw_stream = $7 and ` + inLossRange("r", "c") + `
	and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked`

var owedAfterPlace = owedInRange + `
	and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > (c.after_raw, c.after_receipt, c.after_guid)`

var rangeAccounts = `select c.n, a.account from ` + lossRanges + ` cross join lateral (
		select distinct split_part(r.repo, '/', 1) as account from ci_receipt_debts r where ` + owedAfterPlace + ` and ` + dueReceipt("r", "$8") + `) a
	order by a.account, c.n`

var openHeadsOwed = `select h.repo, h.head_sha from (
		select distinct lower(repo) as repo, head_sha from pull_request_heads where state = 'open') h
	cross join lateral (
		select min(r.raw_seq) as oldest, bool_or(r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
			and ` + dueReceipt("r", "$5") + `) as owed
		from ci_receipt_debts r where r.repo = h.repo and r.head_sha = h.head_sha and r.stream_epoch = $1 and r.raw_stream = $4
			and exists (select 1 from unnest($2::bigint[], $3::bigint[]) as c(first_seq, last_seq) where r.raw_seq between c.first_seq and c.last_seq)) d
	where d.owed order by d.oldest, h.repo, h.head_sha`

var rangeReceipts = `with page as materialized (
	select r.* from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $8
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
		and split_part(r.repo, '/', 1) = $9
		and case when r.kind = 'status' then not $11::boolean else not $10::boolean end
		and r.repo <> all($12::text[]) and ` + dueReceipt("r", "$13") + `
	order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7
)` + receiptsOnThePage + ` order by p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

var askedReceipts = `with page as materialized (
	select r.*, h.place from unnest($9::text[], $10::text[]) with ordinality h(repo, head_sha, place)
	cross join lateral (select * from ci_receipt_debts r
		where r.repo = h.repo and r.head_sha = h.head_sha and r.stream_epoch = $1 and r.raw_stream = $8 and r.repo <> all($14::text[])
			and exists (select 1 from unnest($2::bigint[], $3::bigint[]) as c(first_seq, last_seq) where r.raw_seq between c.first_seq and c.last_seq)
			and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
			and (h.place > $13 or (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6))
			and case when r.kind = 'status' then not $12::boolean else not $11::boolean end and ` + dueReceipt("r", "$15") + `
		order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit $7) r
	where h.place >= $13 limit $7
)` + receiptsOnThePage + ` order by p.place, p.raw_seq, coalesce(p.receipt_seq,0), p.delivery_guid`

var receiptsOnThePage = `
select p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt, p.stream_epoch, p.raw_seq, p.delivery_guid,
	coalesce(p.receipt_seq,0), p.status_created_at, p.status_id, not exists (select 1 from ci_receipt_uncovered u where
		(u.repo,u.head_sha,u.kind,u.object_id,u.context,u.attempt,u.stream_epoch,u.delivery_guid) =
		(p.repo,p.head_sha,p.kind,p.object_id,p.context,p.attempt,p.stream_epoch,p.delivery_guid))
	or exists (select 1 from ci_event_parked x where x.delivery = p.delivery_guid and x.kind = p.kind and x.reason in ('no_handler', 'lock_conflict')),
	exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch=p.stream_epoch and prior.raw_stream=p.raw_stream and prior.repo=p.repo and prior.kind=p.kind
			and (p.kind <> 'status' or prior.head_sha=p.head_sha) and prior.object_id=p.object_id
			and prior.context=p.context and prior.attempt=p.attempt
			and ` + claimCovers("prior", "p") + `
			and prior.claimed_through > 0 and prior.claimed_through >= p.raw_seq)
from page p`

const firstReceiptLeftOut = `select r.raw_seq, coalesce(r.receipt_seq,0) from ci_receipt_debts r
	where r.stream_epoch = $1 and r.raw_seq between $2 and $3 and r.raw_stream = $7
		and r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked
		and (r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid) > ($4, $5, $6)
		and split_part(r.repo, '/', 1) = $8 and case when r.kind = 'status' then $10::boolean else $9::boolean end
	order by 1, 2 limit 1`

func (s *RepairStep) pageUnderLimits(ctx context.Context, r *installationReads, in *interiorScan, epoch, first, last int64, after lossPosition,
	limit int) ([]lossReceipt, error) {
	full := r.full()
	if full != (gitHubLimits{}) {
		left, err := collect(ctx, s.Pool, firstReceiptLeftOut, func(at *lossPosition) []any { return []any{&at.raw, &at.receipt} },
			epoch, first, last, after.raw, after.receipt, after.guid, s.Publisher.CopyStream(), r.account, full.rest, full.graphQL)
		if err != nil {
			return nil, err
		}
		for _, at := range left {
			in.leaveOut(at)
		}
	}
	return s.receiptPage(ctx, r.account, epoch, first, last, after, limit, full)
}

func (s *RepairStep) receiptPage(ctx context.Context, account string, epoch, first, last int64, after lossPosition, limit int,
	full gitHubLimits, unreadable ...string) ([]lossReceipt, error) {
	return collect(ctx, s.Pool, rangeReceipts, (*lossReceipt).columns,
		epoch, first, last, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream(), account, full.rest, full.graphQL,
		append([]string{}, unreadable...), s.settledBefore())
}

func (s *RepairStep) settledBefore() time.Time { return s.now().Add(-sameSecondWait) }

type askedPosition struct {
	head int
	lossPosition
}

type lossHead struct {
	repo, sha string
}

func (s *RepairStep) askedReceiptPage(ctx context.Context, heads []lossHead, ranges []lossCursor, after askedPosition, limit int,
	full gitHubLimits, unreadable ...string) ([]lossReceipt, error) {
	repos, shas := make([]string, len(heads)), make([]string, len(heads))
	for i, h := range heads {
		repos[i], shas[i] = h.repo, h.sha
	}
	firsts, lasts := boundsOf(ranges)
	return collect(ctx, s.Pool, askedReceipts, (*lossReceipt).columns,
		ranges[0].epoch, firsts, lasts, after.raw, after.receipt, after.guid, limit, s.Publisher.CopyStream(), repos, shas, full.rest, full.graphQL,
		after.head+1, append([]string{}, unreadable...), s.settledBefore())
}

func boundsOf(ranges []lossCursor) (firsts, lasts []int64) {
	for _, c := range ranges {
		firsts, lasts = append(firsts, c.first), append(lasts, c.last)
	}
	return firsts, lasts
}

func (s *RepairStep) lossRangeColumns(ranges []lossCursor) []any {
	epochs, raws, receipts, guids := []int64{}, []int64{}, []int64{}, []string{}
	for _, c := range ranges {
		epochs, raws = append(epochs, c.epoch), append(raws, c.after.raw)
		receipts, guids = append(receipts, c.after.receipt), append(guids, c.after.guid)
	}
	firsts, lasts := boundsOf(ranges)
	return []any{epochs, firsts, lasts, raws, receipts, guids, s.Publisher.CopyStream()}
}

type rangeAccount struct {
	at      int
	account string
}

func (s *RepairStep) accountsOf(ctx context.Context, ranges []lossCursor) ([]rangeAccount, error) {
	if len(ranges) == 0 {
		return nil, nil
	}
	owed, err := collect(ctx, s.Pool, rangeAccounts, func(a *rangeAccount) []any { return []any{&a.at, &a.account} },
		append(s.lossRangeColumns(ranges), s.settledBefore())...)
	for i := range owed {
		owed[i].at--
	}
	return owed, err
}

func (s *RepairStep) headsOf(ctx context.Context, ranges []lossCursor) ([]lossHead, error) {
	if len(ranges) == 0 {
		return nil, nil
	}
	firsts, lasts := boundsOf(ranges)
	return collect(ctx, s.Pool, openHeadsOwed, func(h *lossHead) []any { return []any{&h.repo, &h.sha} },
		ranges[0].epoch, firsts, lasts, s.Publisher.CopyStream(), s.settledBefore())
}

func (r *lossReceipt) columns() []any {
	return []any{&r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID, &r.object.Name, &r.object.Attempt,
		&r.epoch, &r.rawSeq, &r.delivery, &r.receiptSeq, &r.statusCreated, &r.statusID, &r.skippable, &r.claimed}
}

func resumeAfter(scans []*interiorScan, after lossPosition) (next lossPosition, complete bool) {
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

func rewindLossCursors(ctx context.Context, tx pgx.Tx, stream string, epoch int64, released []lossPosition) error {
	if len(released) == 0 {
		return nil
	}
	raws, receipts, guids := make([]int64, len(released)), make([]int64, len(released)), make([]string, len(released))
	for i, p := range released {
		raws[i], receipts[i], guids[i] = p.raw, p.receipt, p.guid
	}
	if _, err := tx.Exec(ctx, `update ci_loss_recovery l set after_raw = e.raw, after_receipt = e.receipt, after_guid = ''
		from (
			select distinct on (r.id) r.id, p.raw, p.receipt, p.guid
			from ci_loss_recovery r join unnest($2::bigint[], $3::bigint[], $4::text[]) as p(raw, receipt, guid)
				on p.raw <= r.last_seq and (p.raw >= r.first_seq or $5 = '`+cievidence.CopiesStream+`')
			where r.stream_epoch = $1 and r.phase in ('waiting', 'ready')
			order by r.id, p.raw, p.receipt, p.guid
		) e
		where l.id = e.id and (l.after_raw, l.after_receipt, l.after_guid) >= (e.raw, e.receipt, e.guid)`,
		epoch, raws, receipts, guids, stream); err != nil {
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

type lossWork struct {
	ranges    []lossCursor
	coveredAt time.Time
	accounts  []rangeAccount
	heads     []lossHead
	stream    bus.NotificationStreamState
	interior  *interiorCursor
	share     bool
}

func (s *RepairStep) recoverLoss(ctx context.Context, p *repairPass) error {
	var due []owed
	if len(p.due) != 0 && s.streamRoom(ctx, &p.needsStop) == nil {
		due = choose(p.due)
	}
	work, err := s.lossOwed(ctx, p)
	scans, scansErr := s.scansOf(ctx, p, &work, due)
	err = errors.Join(err, scansErr)
	var wg sync.WaitGroup
	for _, sc := range scans {
		wg.Go(func() { s.readInTurns(ctx, p, sc) })
	}
	wg.Wait()
	for _, sc := range scans {
		err = errors.Join(err, sc.err)
	}
	if work.interior != nil {
		err = errors.Join(err, s.settleInterior(ctx, work, scans))
	}
	return errors.Join(err, ctx.Err(), s.storePass(ctx, p, work, scans))
}

func (s *RepairStep) lossOwed(ctx context.Context, p *repairPass) (work lossWork, err error) {
	// A Dispatch of a release before the status-version rule can claim a receipt row that names a
	// status version, and never settle it, so its claim would keep the row out of every loss scan.
	if _, err := s.Pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null, lease_through = null,
		answer_after = null, recovery_checked = false
		where claimed_through > 0 and not claim_versioned and status_created_at is not null`); err != nil {
		return work, err
	}
	copyStream := s.Publisher.CopyStream()
	legacy := copyStream == bus.Stream
	var stream bus.NotificationStreamState
	if !legacy {
		var purge bool
		if err := s.Pool.QueryRow(ctx, `select exists (select 1 `+uncapturedPurgeGaps+`
			and g.stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0))`,
			copyPositionKey(copyStream)).Scan(&purge); err != nil {
			return work, err
		}
		if purge {
			var err error
			stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
			if err != nil {
				return work, err
			}
			if err := s.captureRecordedPurges(ctx, stream); err != nil {
				return work, err
			}
		}
	}
	cursors, err := collect(ctx, s.Pool, pendingLossRanges, func(c *lossCursor) []any {
		return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase,
			&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
	})
	if err != nil {
		return work, err
	}
	var interior []interiorCursor
	if legacy {
		interior, err = collect(ctx, s.Pool, pendingInterior, func(c *interiorCursor) []any {
			return []any{&c.epoch, &c.through, &c.after.raw, &c.after.receipt, &c.after.guid}
		}, copyPositionKey(copyStream), bus.Stream)
	}
	if err != nil || len(cursors) == 0 && len(interior) == 0 {
		return work, err
	}
	if p.outboxStop.held != nil || s.streamRoom(ctx, &p.lostStop) != nil {
		return work, ctx.Err()
	}
	if stream.Epoch <= 0 {
		stream, err = s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
		if err != nil {
			return work, err
		}
	}
	work.stream, work.share = stream, len(cursors) != 0
	if len(interior) != 0 && interior[0].epoch == stream.Epoch && stream.FirstSeq > 0 &&
		stream.FirstSeq <= stream.LastSeq && stream.LastSeq <= math.MaxInt64 {
		work.interior = &interior[0]
	}
	err = s.readyRanges(ctx, &work, cursors, legacy)
	return work, err
}

func (s *RepairStep) readyRanges(ctx context.Context, work *lossWork, cursors []lossCursor, legacy bool) error {
	var receipts receiptCoverage
	var readCoverage bool
	stream := work.stream
	work.coveredAt = stream.Now
	for _, c := range cursors {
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
			if !readCoverage {
				var err error
				receipts, err = s.readReceiptCoverage(ctx)
				if err != nil {
					return err
				}
				readCoverage, work.coveredAt = true, receipts.coveredAt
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
		c.first = first
		work.ranges = append(work.ranges, c)
	}
	return nil
}

func (work lossWork) through() int64 {
	if work.interior.through == 0 {
		return int64(work.stream.LastSeq)
	}
	return work.interior.through
}

func (s *RepairStep) scansOf(ctx context.Context, p *repairPass, work *lossWork, due []owed) ([]*accountScan, error) {
	scans := map[string]*accountScan{}
	of := func(account string) *accountScan {
		if scans[account] == nil {
			scans[account] = &accountScan{reads: s.installationOf(ctx, p, account), ready: work.ranges, reached: map[int64]bool{},
				scanned: map[int64]int{}, known: map[headKey]*knownHead{}, runs: map[runsWindow][]owedRun{}}
		}
		return scans[account]
	}
	for _, n := range due {
		account, _, _ := strings.Cut(strings.ToLower(n.object.Repo), "/")
		sc := of(account)
		sc.due = append(sc.due, n)
	}
	for account, commits := range p.silent.questions {
		of(account).questions = questionsOf(commits)
	}
	for account, reads := range p.silent.whole {
		of(account).owe(reads)
	}
	var err error
	if work.accounts, err = s.accountsOf(ctx, work.ranges); err == nil {
		work.heads, err = s.headsOf(ctx, work.ranges)
	}
	if err != nil {
		work.ranges, work.accounts = nil, nil
		for _, sc := range scans {
			sc.ready = nil
		}
	}
	for _, a := range work.accounts {
		sc := of(a.account)
		sc.owing = append(sc.owing, work.ranges[a.at])
	}
	for _, h := range work.heads {
		account, _, _ := strings.Cut(h.repo, "/")
		sc := of(account)
		sc.heads = append(sc.heads, h)
	}
	if c := work.interior; c != nil {
		inside, insideErr := s.accountsOf(ctx, []lossCursor{{epoch: c.epoch, first: int64(work.stream.FirstSeq), last: work.through(), after: c.after}})
		err = errors.Join(err, insideErr)
		for _, a := range inside {
			of(a.account).interior = &interiorScan{}
		}
		if insideErr != nil {
			work.interior = nil
		}
	}
	all := make([]*accountScan, 0, len(scans))
	for _, sc := range scans {
		for limit := range sc.walks[forOldest] {
			sc.walks[forOpenHead][limit] = s.walkHeads(sc, repairLimit(limit))
			sc.walks[forOldest][limit] = s.walkRanges(sc, repairLimit(limit))
		}
		if sc.interior != nil {
			sc.openInterior = func() { s.openInterior(ctx, sc, *work) }
		}
		all = append(all, sc)
	}
	return all, err
}

type lossWalk struct {
	page   func(ctx context.Context, most int) ([]lossReceipt, error)
	rows   []lossReceipt
	looked int
	over   bool
}

func (s *RepairStep) walkRanges(sc *accountScan, limit repairLimit) *lossWalk {
	w, left := &lossWalk{over: len(sc.owing) == 0}, sc.owing
	var after lossPosition
	enter := func() {
		if w.over = len(left) == 0; !w.over {
			after = left[0].after
		}
	}
	enter()
	w.page = func(ctx context.Context, most int) (page []lossReceipt, err error) {
		for len(page) == 0 && !w.over {
			c := left[0]
			if sc.mayReach(c.id) {
				if page, err = s.receiptPage(ctx, sc.reads.account, c.epoch, c.first, c.last, after, most, limit.alone(), sc.reads.unreadable()...); err != nil {
					return nil, err
				}
			}
			if len(page) == most {
				tail := page[most-1]
				after = lossPosition{tail.rawSeq, tail.receiptSeq, tail.delivery}
				continue
			}
			left = left[1:]
			enter()
		}
		return page, nil
	}
	return w
}

func (s *RepairStep) walkHeads(sc *accountScan, limit repairLimit) *lossWalk {
	w := &lossWalk{over: len(sc.heads) == 0}
	var after askedPosition
	w.page = func(ctx context.Context, most int) ([]lossReceipt, error) {
		page, err := s.askedReceiptPage(ctx, sc.heads, sc.ready, after, most, limit.alone(), sc.reads.unreadable()...)
		if w.over = err != nil || len(page) < most; !w.over {
			tail := page[most-1]
			after = askedPosition{slices.Index(sc.heads, lossHead{tail.object.Repo, tail.object.HeadSHA}),
				lossPosition{tail.rawSeq, tail.receiptSeq, tail.delivery}}
		}
		return page, err
	}
	return w
}

func (s *RepairStep) nextJob(ctx context.Context, sc *accountScan, w *lossWalk) (*readJob, error) {
	r := sc.reads
	for ctx.Err() == nil {
		for len(w.rows) > 0 {
			row := w.rows[0]
			seen := r.seen[receiptObjectKey(row.object)]
			switch {
			case row.skippable || row.claimed && !seen:
				if err := s.skipLossReceipt(ctx, row.receiptDebt); err != nil {
					return nil, err
				}
				sc.moved = true
			case r.repos[row.object.Repo] == repoUnreadable:
				w.looked--
				sc.moved = true
			case seen:
				w.looked--
			case sc.mayReach(sc.rangeOf(row.rawSeq)):
				return &readJob{debt: row.receiptDebt, row: row, from: w}, nil
			}
			w.rows = w.rows[1:]
		}
		most := min(lossReceiptRowsPerRead*r.left(), lossReceiptRowsPerRead*r.allowance-w.looked)
		if w.over || most <= 0 {
			return nil, nil
		}
		page, err := w.page(ctx, most)
		if err != nil {
			return nil, err
		}
		for _, row := range page {
			sc.scanned[sc.rangeOf(row.rawSeq)]++
		}
		w.rows, w.looked = page, w.looked+len(page)
	}
	return nil, nil
}

var placesAfterPass = `with place as (
	select l.id, l.ends, c.after_raw, c.after_receipt, c.after_guid, f.raw_seq, f.receipt_seq
	from ` + lossRanges + ` join unnest($8::bigint[], $9::boolean[]) with ordinality as l(id, ends, n) using (n)
	left join lateral (select r.raw_seq, coalesce(r.receipt_seq,0) as receipt_seq from ci_receipt_debts r where ` + owedAfterPlace + `
		and r.repo <> all($10::text[])
		and not exists (select 1 from unnest($11::text[], $12::text[], $13::text[], $14::bigint[], $15::text[], $16::int[])
			as failed(repo, head_sha, kind, object_id, context, attempt)
			where failed.repo = r.repo and failed.kind = r.kind and failed.object_id = r.object_id and failed.context = r.context
				and failed.attempt = r.attempt and (r.kind <> 'status' or failed.head_sha = r.head_sha))
		order by r.raw_seq, coalesce(r.receipt_seq,0), r.delivery_guid limit 1) f on true
)
update ci_loss_recovery c set after_raw = coalesce(p.raw_seq, 0), after_receipt = coalesce(p.receipt_seq, 0), after_guid = '',
	phase = case when p.ends and not exists (select 1 from ci_receipt_debts r where ` + owedInRange + `)
		and not exists (select 1 from ci_receipt_debts u where u.raw_stream = $7 and u.stream_epoch = c.stream_epoch
			and ` + inLossRange("u", "c") + ` and u.claimed_through >= u.raw_seq
			and u.claimed_through > u.answered_through and (u.claimed_at is distinct from 'infinity' or ` + answerStored + `)) then 'finished' else 'ready' end
from place p where c.id = p.id and c.phase = 'ready'
	and (c.after_raw, c.after_receipt, c.after_guid) = (p.after_raw, p.after_receipt, p.after_guid)
returning c.id, c.first_seq, c.last_seq, c.after_raw, c.phase = 'finished'`

func (s *RepairStep) storePlaces(ctx context.Context, tx pgx.Tx, work lossWork, scans []*accountScan) error {
	owing, moved, unreadable, failed := map[int]bool{}, false, []string{}, []lanerepair.Object{}
	for _, a := range work.accounts {
		owing[a.at] = true
	}
	for _, sc := range scans {
		moved = moved || sc.moved
		unreadable, failed = append(unreadable, sc.reads.unreadable()...), append(failed, sc.failed...)
	}
	var ranges []lossCursor
	var ids []int64
	var over []bool
	for i, c := range work.ranges {
		if moved || !owing[i] {
			ranges, ids = append(ranges, c), append(ids, c.id)
			over = append(over, !owing[i] && c.after == (lossPosition{}) && !work.coveredAt.Before(c.observed.Add(contracts.GitHubCIReceiptTTL)))
		}
	}
	if len(ranges) == 0 {
		return nil
	}
	type stored struct {
		id, first, last, after int64
		finished               bool
	}
	places, err := collect(ctx, tx, placesAfterPass, func(p *stored) []any { return []any{&p.id, &p.first, &p.last, &p.after, &p.finished} },
		append(append(s.lossRangeColumns(ranges), ids, over, unreadable), objectColumns(failed)...)...)
	if err != nil {
		return fmt.Errorf("store the places of the lost ranges: %w", err)
	}
	for _, p := range places {
		scanned := 0
		for _, sc := range scans {
			scanned += sc.scanned[p.id]
		}
		s.log().Info("dispatch ci loss recovery: scan", "first_seq", p.first, "last_seq", p.last, "scanned", scanned,
			"after_seq", p.after, "finished", p.finished)
	}
	return nil
}

type interiorState int

const (
	insideWaits interiorState = iota
	insideGoes
	insideDone
)

type interiorScan struct {
	page         []lossReceipt
	states       []interiorState
	proofs       []bus.SequenceResult
	proofIndex   []int
	proved       []int64
	end          bool
	next         int
	given, most  int
	firstUnknown int
	leftOut      bool
	leftAt       lossPosition

	retryBefore        int
	unknownConstrained bool
	databaseFailed     bool
	err                error
}

func (in *interiorScan) leaveOut(at lossPosition) {
	at.guid = ""
	if in.leftOut {
		at = earlierPosition(in.leftAt, at)
	}
	in.leftOut, in.leftAt = true, at
}

func (in *interiorScan) handled() int {
	handled := slices.IndexFunc(in.states, func(state interiorState) bool { return state != insideDone })
	if handled < 0 {
		handled = len(in.page)
	}
	if in.unknownConstrained {
		handled = min(handled, in.retryBefore)
	}
	return handled
}

func (in *interiorScan) present(i int) bool {
	return in.proofIndex[i] < 0 || in.proofs[in.proofIndex[i]].Presence == bus.SequencePresent
}

func (in *interiorScan) job(i int) *readJob {
	return &readJob{debt: in.page[i].receiptDebt, interior: true, at: i}
}

func (in *interiorScan) mark(j *readJob, state interiorState) {
	if j.at < 0 {
		return
	}
	if in.states[j.at] = state; state == insideWaits {
		in.next = min(in.next, j.at)
	}
}

func (in *interiorScan) ended(j *readJob) {
	if !j.retry {
		in.mark(j, insideDone)
	}
	var databaseErr *receiptDatabaseError
	in.databaseFailed = in.databaseFailed || errors.As(j.err, &databaseErr)
	if j.err != nil && !j.sent && j.at >= 0 {
		in.retryBefore = min(in.retryBefore, j.at)
	}
}

func (s *RepairStep) openInterior(ctx context.Context, sc *accountScan, work lossWork) {
	in, r, c := sc.interior, sc.reads, *work.interior
	first, last, through, scan := int64(work.stream.FirstSeq), int64(work.stream.LastSeq), work.through(), lossReceiptScanLimit
	in.most = r.allowance
	if work.share {
		scan, in.most = scan/2, max(1, in.most/2)
	}
	page, err := s.pageUnderLimits(ctx, r, in, c.epoch, first, through, c.after, scan)
	if err == nil && s.knownLimitFull(r, page) {
		page, err = s.pageUnderLimits(ctx, r, in, c.epoch, first, through, c.after, scan)
	}
	if err != nil {
		in.databaseFailed, in.err = true, err
		return
	}
	in.page, in.states, in.end = page, make([]interiorState, len(page)), len(page) < scan
	in.retryBefore, in.firstUnknown, in.proved = len(page), len(page), []int64{}
	var selected int
	if in.proofIndex, selected = selectInteriorReceipts(page, r.seen, last); selected == 0 {
		return
	}
	targets := make([]bus.SequenceTarget, selected)
	for i, row := range page {
		if index := in.proofIndex[i]; index >= 0 {
			targets[index] = bus.SequenceTarget{Sequence: uint64(row.rawSeq), ReceiptSequence: uint64(row.receiptSeq)}
		}
	}
	in.proofs = s.Publisher.Bus.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{Epoch: c.epoch}, targets)
	if cause := ctx.Err(); cause != nil {
		in.err = cause
		for _, proof := range in.proofs {
			if errors.Is(proof.Err, cause) {
				in.err = proof.Err
				break
			}
		}
		return
	}
	for i, index := range in.proofIndex {
		if index >= 0 && in.proofs[index].Presence == bus.SequenceUnknown {
			in.firstUnknown, in.unknownConstrained = i, true
			break
		}
	}
	for i, row := range page[:in.firstUnknown] {
		if !in.present(i) {
			in.proved = append(in.proved, row.rawSeq)
		}
	}
}

func (s *RepairStep) nextInside(ctx context.Context, sc *accountScan) *readJob {
	in, r := sc.interior, sc.reads
	if in == nil || in.err != nil {
		return nil
	}
	for ; in.next < len(in.page); in.next++ {
		i, row := in.next, in.page[in.next]
		if in.states[i] != insideWaits {
			continue
		}
		if ctx.Err() != nil || r.halted() || !r.mayReadLost() || in.given >= in.most {
			return nil
		}
		if i == in.firstUnknown {
			in.err = in.proofs[in.proofIndex[i]].Err
			return nil
		}
		seen := r.seen[receiptObjectKey(row.object)]
		switch {
		case row.skippable || row.claimed && !seen:
			if err := s.skipLossReceipt(ctx, row.receiptDebt); err != nil {
				in.databaseFailed, in.err = true, err
				return nil
			}
		case seen, in.present(i):
		case r.fullFlag(limitOf(row.object.Kind)).Load(), row.object.Kind == contracts.GithubStatusKind && sc.statusesWait:
			in.leaveOut(lossPosition{raw: row.rawSeq, receipt: row.receiptSeq})
		case r.repos[row.object.Repo] == repoUnreadable:
			in.retryBefore = min(in.retryBefore, i)
		default:
			return in.job(i)
		}
		in.states[i] = insideDone
	}
	return nil
}

func (sc *accountScan) statusInside() *readJob {
	in, r := sc.interior, sc.reads
	for i := in.next; i < in.firstUnknown && in.given < in.most; i++ {
		row := in.page[i]
		if in.states[i] == insideWaits && row.object.Kind == contracts.GithubStatusKind && !row.skippable && !row.claimed &&
			!r.seen[receiptObjectKey(row.object)] && !in.present(i) && r.repos[row.object.Repo] != repoUnreadable {
			return in.job(i)
		}
	}
	return nil
}

func (s *RepairStep) settleInterior(ctx context.Context, work lossWork, scans []*accountScan) error {
	c, first, through := *work.interior, int64(work.stream.FirstSeq), work.through()
	var probeErr error
	var unknownConstrained, databaseFailed bool
	var inside []*interiorScan
	for _, sc := range scans {
		in := sc.interior
		if in == nil {
			continue
		}
		inside, probeErr = append(inside, in), errors.Join(probeErr, in.err)
		unknownConstrained = unknownConstrained || in.unknownConstrained
		databaseFailed = databaseFailed || in.databaseFailed
	}
	if ctx.Err() != nil || unknownConstrained && databaseFailed {
		return probeErr
	}
	for _, in := range inside {
		in.unknownConstrained = unknownConstrained
	}
	next, complete := resumeAfter(inside, c.after)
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
	if next == c.after && (probeErr != nil || through == c.through) {
		return probeErr
	}
	_, err := s.Pool.Exec(ctx, `insert into ci_loss_interior_scan
		(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,$2,$3,$4,$5)
		on conflict (stream_epoch) do update set through_seq=excluded.through_seq,
		after_raw=excluded.after_raw,after_receipt=excluded.after_receipt,after_guid=excluded.after_guid`,
		c.epoch, through, next.raw, next.receipt, next.guid)
	return errors.Join(probeErr, err)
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
		return false, nil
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
	if r.epochChanged || after.Epoch <= 0 || before.LastSeq > math.MaxInt64 || after.LastSeq < before.LastSeq ||
		!receiptDurableDeclared(consumer) || consumer.AckFloorStreamSeq < before.LastSeq {
		return r, nil
	}
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from ci_event_positions
		where durable=$1 and worker=0 and stream_epoch=$2 and consumer_created=$3 and last_applied_seq >= $4
			and ack_unproved_at is null and ledger_from < $5 and `+receiptLedgerMatchesPosition+`)`,
		cievidence.ReceiptsDurable, after.Epoch, consumer.Created, int64(before.LastSeq), int64(before.FirstSeq)).Scan(&r.caughtUp)
	if r.caughtUp {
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
