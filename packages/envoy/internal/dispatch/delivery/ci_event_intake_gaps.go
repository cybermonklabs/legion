//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapsLost = cievents.CIIntakeGapAlertMessage

const (
	ciGapOldestUncommitted = "oldest_uncommitted"
	ciGapConsumerRecreated = "consumer_recreated"
	ciGapStreamRecreated   = "stream_recreated"
	ciGapRetentionPrefix   = "retention_prefix"
)

// CIGapPurged is the reason of a gap row that `envoy-dispatch ci-purge` writes before it purges.
const CIGapPurged = "ci_purge"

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

type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
}

type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
	reason            string
}

type ciGapFinding struct {
	position         ciPosition
	first            bool
	recreated        bool
	gaps             []ciGap
	recoveryUnknown  string
	recoveryFirstSeq uint64
}

func findCIGaps(stored ciPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	if !reading.now.IsZero() {
		now = reading.now
	}
	if !stored.stored {
		start := ciPositionStart(reading)
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: start, lastAppliedSeq: start,
			lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now,
		}}
	}
	if stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq {
		start := reading.lastSeq
		if reading.metadataOnly {
			start = ciPositionStart(reading)
		}
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1,
				count: 1, from: stored.lastAppliedPublishedAt, to: now, reason: ciGapStreamRecreated}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: start,
				lastAppliedSeq: start, lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	ruleNow := now
	if !reading.ruleNow.IsZero() {
		ruleNow = reading.ruleNow
	}
	createdChanged := stored.consumerCreated != 0 && stored.consumerCreated != reading.consumerCreated
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if reading.metadataOnly && reading.lastSeq <= stored.lastAppliedSeq {
		tooOld = false
	}
	if !createdChanged && reading.metadataOnly && reading.firstSeq > stored.lastAppliedSeq+1 {
		finding.gaps = append(finding.gaps, ciGap{
			epoch: stored.epoch, firstSeq: stored.lastAppliedSeq + 1, lastSeq: reading.firstSeq - 1,
			count: 1, from: stored.lastAppliedPublishedAt, to: now, reason: ciGapRetentionPrefix,
		})
	} else if createdChanged || tooOld {
		seq := stored.fetchedSeq + 1
		from, to := stored.behindSince, ruleNow.Add(-reading.maxAge)
		reason := ciGapOldestUncommitted
		if createdChanged {
			reason = ciGapConsumerRecreated
			from, to = stored.lastAppliedPublishedAt, now
			if !stored.behindSince.IsZero() && stored.behindSince.Before(from) {
				from = stored.behindSince
			}
		}
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			count: 1, from: from, to: to, reason: reason})
	}
	finding.position.consumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.behindSince = now
	} else if reading.oldestFound {
		finding.position.behindSince = reading.oldest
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
	now time.Time) (ciGapFinding, []ciGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := readCIPosition(ctx, tx, positionKey, true)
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
	ackAdvance := !watchLoss && reading.ackFloor > finding.position.lastAppliedSeq
	if ackAdvance {
		finding.position.lastAppliedSeq = reading.ackFloor
		finding.position.fetchedSeq = max(finding.position.fetchedSeq, reading.ackFloor)
		finding.position.lastAppliedPublishedAt = reading.now
	}
	if watchLoss && stored.stored {
		finding.recoveryUnknown, err = cievents.CaptureCILoss(ctx, tx, bus.DispatchCIDurable, stored.epoch,
			stored.lastAppliedSeq, stored.lastAppliedPublishedAt, bus.NotificationStreamState{
				Epoch: reading.epoch, FirstSeq: reading.firstSeq, LastSeq: reading.lastSeq, Now: reading.now,
			})
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
			finding.recoveryFirstSeq = stored.lastAppliedSeq + 1
		}
	}
	var counted []ciGap
	var gapEpochs []int64
	if positionKey == bus.DispatchCICopiesPosition {
		gapEpochs = []int64{reading.epoch}
		if finding.recreated && stored.epoch != reading.epoch {
			gapEpochs = append(gapEpochs, stored.epoch)
		}
	}
	if watchLoss {
		inserted, gaps, changed, err := storeCIGaps(ctx, tx, finding)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if changed {
			if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		rows, err := countCIGaps(ctx, tx, now, inserted, gapEpochs)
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
		prefixResolved := !reading.metadataOnly || reading.firstSeq <= finding.position.lastAppliedSeq+1
		if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1
			where closed_at is null and (stream_epoch <> $2 or $3)
				and ($4::bigint[] is null or stream_epoch = any($4))`, closedAt, reading.epoch, prefixResolved, gapEpochs); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6)`,
			positionKey, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince)
	} else if finding.position != stored {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end
			where durable = $1 and worker = 0`,
			positionKey, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated,
			ackAdvance)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, counted, tx.Commit(ctx)
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, bool, error) {
	inserted := map[int64]string{}
	var counted []ciGap
	changed := false
	for _, found := range finding.gaps {
		parts := []ciGap{found}
		if found.reason == ciGapRetentionPrefix {
			var marked bool
			var err error
			if parts, marked, err = uncoveredCIGaps(ctx, tx, found, false); err != nil {
				return nil, nil, false, err
			}
			// A ci_purge row the watch marked now ends at the loss, which moves the newest gap's
			// end, so the open heads read again, though the loss counts nothing more.
			changed = changed || marked
		}
		for _, gap := range parts {
			var id int64
			// A lost part extends the newest open row only where that row is a lost prefix's and
			// meets it: an open marker said a copy might be redelivered, and the copy's later loss
			// is a new finding.
			err := tx.QueryRow(ctx, `with prior as materialized (
				select id from ci_event_gaps where stream_epoch = $1 and closed_at is null
				order by id desc limit 1 for update
			)
			update ci_event_gaps set
				first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
				gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
			where id = (select id from prior)
				and (not $6 or ((reason is null or reason = $7) and first_seq <= $3 + 1 and last_seq + 1 >= $2))
			returning id`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to, gap.reason == ciGapRetentionPrefix,
				ciGapRetentionPrefix).Scan(&id)
			wrote := false
			if errors.Is(err, pgx.ErrNoRows) {
				id, err = insertCIGap(ctx, tx, gap)
				wrote = err == nil
			}
			if err != nil {
				return nil, nil, false, err
			}
			switch {
			case wrote:
				inserted[id] = gap.reason
			case gap.reason != ciGapOldestUncommitted && gap.reason != ciGapRetentionPrefix:
				counted = append(counted, gap)
			}
			changed = true
		}
	}
	return inserted, counted, changed, nil
}

// uncoveredCIGaps returns the parts of gap that no row of its stream epoch holds. A row holds its
// range where it is marked as a purge, and where it is open and records a lost prefix or was written
// before rows carried a reason (an open marker holds nothing). For the intake, gap is a lost prefix,
// whose copies are all gone: it first marks as a purge the part in gap of each ci_purge row that
// `envoy-dispatch ci-purge` wrote and has not marked (markCIPurgeGone), so that part holds its
// range, ends at gap's end, and marked reports it. For a run of ci-purge (purgeRun) an unmarked
// ci_purge row holds its range too, since the run's copies are still stored and a run that plans
// copies an earlier run planned finishes that run.
func uncoveredCIGaps(ctx context.Context, tx pgx.Tx, gap ciGap, purgeRun bool) (parts []ciGap, marked bool, err error) {
	if !purgeRun {
		var n int64
		if n, err = markCIPurgeGone(ctx, tx, gap.epoch, gap.firstSeq, gap.lastSeq, gap.to, true); err != nil {
			return nil, false, err
		}
		marked = n > 0
	}
	rows, err := tx.Query(ctx, `select first_seq, last_seq from ci_event_gaps
		where stream_epoch = $1 and first_seq <= $3 and last_seq >= $2 and (operator_purge
			or (closed_at is null and (reason is null or reason = $5))
			or ($6 and reason = $4))
		order by first_seq`, gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), CIGapPurged, ciGapRetentionPrefix, purgeRun)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	next := gap.firstSeq
	for rows.Next() {
		var first, last int64
		if err := rows.Scan(&first, &last); err != nil {
			return nil, false, err
		}
		if uint64(first) > next {
			part := gap
			part.firstSeq, part.lastSeq = next, uint64(first)-1
			parts = append(parts, part)
		}
		next = max(next, uint64(last)+1)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if next <= gap.lastSeq {
		part := gap
		part.firstSeq = next
		parts = append(parts, part)
	}
	return parts, marked, nil
}

// markCIPurgeGone marks as a purge, in tx, the part up to through of each unmarked ci_purge row of
// the stream epoch that holds a sequence from `from` to through, whose copies are gone. A row that
// reaches past through is split there: its rest, from through+1 to its end, becomes a new unmarked
// ci_purge row with the row's gap_from, gap_to, detected_at and closed_at, and the row's counted_at,
// or at where the row is not counted yet, so the row's copies count once, at the marked part. With
// advance, each marked part ends at at, when its copies were found gone. It returns how many rows it
// marked.
//
// Both callers, the intake's watch and ci-purge's MarkCIPurged, run it after they lock the copy
// intake's position row (readCIPosition for update) and before they touch another gap row, so the
// two split one after the other and neither holds a gap row the other waits on. Where no position row
// exists yet, two runs of ci-purge lock nothing first; the update then rechecks the mark on the row it
// locks, so a row that another run split meanwhile is left alone and its rest is written once.
func markCIPurgeGone(ctx context.Context, tx pgx.Tx, epoch int64, from, through uint64, at time.Time, advance bool) (int64, error) {
	var marked int64
	err := tx.QueryRow(ctx, `with gone as (
		select id, last_seq, gap_from, gap_to, detected_at, closed_at, counted_at from ci_event_gaps
		where stream_epoch = $1 and reason = $2 and not operator_purge and first_seq <= $4 and last_seq >= $3
	), marked as (
		update ci_event_gaps g set operator_purge = true, last_seq = least(g.last_seq, $4),
			gap_to = case when $6 then greatest(g.gap_to, $5) else g.gap_to end
		from gone where g.id = gone.id and not g.operator_purge
		returning gone.*
	), rest as (
		insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, detected_at, closed_at, counted_at, reason)
		select $1, $4 + 1, last_seq, gap_from, gap_to, detected_at, closed_at, coalesce(counted_at, $5), $2
		from marked where last_seq > $4
	)
	select count(*) from marked`, epoch, CIGapPurged, int64(from), int64(through), at, advance).Scan(&marked)
	return marked, err
}

func insertCIGap(ctx context.Context, tx pgx.Tx, gap ciGap) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, reason)
		values ($1, $2, $3, $4, $5, $6) returning id`,
		gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to, gap.reason).Scan(&id)
	return id, err
}

// LockCIIntakePosition locks the copy intake's position row in tx, as each check of the intake
// does (watchCIPosition), so the gap rows that tx writes and the intake's come one after the other.
// It locks nothing where the intake has stored no position yet.
func LockCIIntakePosition(ctx context.Context, tx pgx.Tx) error {
	_, err := readCIPosition(ctx, tx, bus.DispatchCICopiesPosition, true)
	return err
}

// CIGapRange is the range of stream sequences of one gap row, first to last inclusive.
type CIGapRange struct{ First, Last uint64 }

// UncoveredCIPurgeParts returns, in tx, the parts of the copies first to last of the stream epoch
// that `envoy-dispatch ci-purge` is about to purge and that no row of the epoch holds
// (uncoveredCIGaps): the ranges for which the command writes closed ci_purge rows. Call it under
// LockCIIntakePosition.
func UncoveredCIPurgeParts(ctx context.Context, tx pgx.Tx, epoch int64, first, last uint64) ([]CIGapRange, error) {
	parts, _, err := uncoveredCIGaps(ctx, tx, ciGap{epoch: epoch, firstSeq: first, lastSeq: last, count: 1, reason: CIGapPurged}, true)
	if err != nil {
		return nil, err
	}
	ranges := make([]CIGapRange, 0, len(parts))
	for _, part := range parts {
		ranges = append(ranges, CIGapRange{First: part.firstSeq, Last: part.lastSeq})
	}
	return ranges, nil
}

// MarkCIPurged marks as a purge the part below cutoff of each ci_purge row of the stream epoch that
// is not marked yet, after a purge that removed every copy of the epoch below cutoff, and splits off
// the rest of a row that reaches the cutoff (markCIPurgeGone): the command's own rows, and the rows
// of an earlier run whose purge or mark failed. It runs in its own transaction, under the copy
// intake's position lock.
func MarkCIPurged(ctx context.Context, pool *store.Pool, epoch int64, cutoff uint64, at time.Time) error {
	if cutoff == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockCIIntakePosition(ctx, tx); err != nil {
		return err
	}
	if _, err := markCIPurgeGone(ctx, tx, epoch, 0, cutoff-1, at, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func countCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string, epochs []int64) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `update ci_event_gaps set counted_at = $1 where counted_at is null
		and ($2::bigint[] is null or stream_epoch = any($2))
		returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to`, now, epochs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type counted struct {
		id  int64
		gap ciGap
	}
	var found []counted
	for rows.Next() {
		var row counted
		var first, last int64
		if err := rows.Scan(&row.id, &row.gap.epoch, &first, &last, &row.gap.from, &row.gap.to); err != nil {
			return nil, err
		}
		row.gap.firstSeq, row.gap.lastSeq, row.gap.count = uint64(first), uint64(last), 1
		row.gap.reason = ciGapRecordedOutside
		if reason, ok := inserted[row.id]; ok {
			row.gap.reason = reason
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(found, func(a, b counted) int { return cmp.Compare(a.id, b.id) })
	gaps := make([]ciGap, 0, len(found))
	for _, row := range found {
		gaps = append(gaps, row.gap)
	}
	return gaps, nil
}

const (
	ciPositionRead = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at)
		from ci_event_positions where durable = $1 and worker = 0`
	ciPositionReadForUpdate = ciPositionRead + ` for update`
)

func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	var row pgx.Row
	if forUpdate {
		row = q.QueryRow(ctx, ciPositionReadForUpdate, durable)
	} else {
		row = q.QueryRow(ctx, ciPositionRead, durable)
	}
	var position ciPosition
	var fetched, applied int64
	err := row.Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
		&position.consumerCreated, &position.behindSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	return position, nil
}

func recordCIFetch(ctx context.Context, pool *store.Pool, durable string, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	tag, err := pool.Exec(ctx, `update ci_event_positions set
			fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
			fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
			oldest_open_published_at = $5
		where durable = $1 and worker = 0 and stream_epoch = $2`, durable, epoch, int64(newestSeq), newest, oldest)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("dispatch ci intake: fetch position has no row for the stream epoch")
	}
	return nil
}
