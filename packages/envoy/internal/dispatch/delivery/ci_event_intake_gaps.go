//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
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
	startsAtFirst       bool // red commit only: nothing reads it
}

type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
	publishedKnown         bool // red commit only: nothing sets it
}

type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
	reason            string
	unappliedFrom     uint64

	// The fields below stand in, in the red commit only, for the evidence model's; nothing sets them.
	stored        string
	boundUnknown  bool
	unknownExtent bool
	proved        bool
}

// storedReason, measured, recoverable and row stand in, in the red commit only, for the evidence
// model's, with the release before's meaning: only a retention prefix is measured.
func (g ciGap) storedReason() string {
	if g.stored != "" {
		return g.stored
	}
	switch g.reason {
	case ciGapRetentionPrefix:
		return cievents.CIGapMetadataPrefix
	case ciGapConsumerRecreated:
		return cievents.CIGapConsumerRecreatedUnguarded
	}
	return g.reason
}

func (g ciGap) measured() bool { return g.reason == ciGapRetentionPrefix }

func (g ciGap) recoverable() bool { return g.measured() }

func (g ciGap) row() cievents.CIGapRow {
	return cievents.CIGapRow{Epoch: g.epoch, First: g.firstSeq, Last: g.lastSeq, From: g.from, To: g.to,
		Unmeasured: !g.measured(), UnappliedFrom: g.unappliedFrom}
}

type ciLossWindow struct {
	epoch       int64
	first, last uint64
}

type ciGapFinding struct {
	position         ciPosition
	first            bool
	recreated        bool
	gaps             []ciGap
	recoveryUnknown  string
	recoveryFirstSeq uint64
	incomplete       []ciLossWindow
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
		var unappliedFrom uint64
		if createdChanged {
			reason = ciGapConsumerRecreated
			from, to = stored.lastAppliedPublishedAt, now
			if !stored.behindSince.IsZero() && stored.behindSince.Before(from) {
				from = stored.behindSince
			}
		} else if reading.metadataOnly {
			unappliedFrom = reading.ackFloor + 1
		}
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			count: 1, from: from, to: to, reason: reason, unappliedFrom: unappliedFrom})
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

// watchCIPositionAs stands in, in the red commit only, for the evidence model's watch: it takes no
// writer record and watches as the release before does.
func watchCIPositionAs(ctx context.Context, pool *store.Pool, positionKey string, _ cievents.CILaneWriter,
	read func(context.Context) (ciStreamReading, error), now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPosition(ctx, pool, positionKey, read, now)
}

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
	receiptFloor := positionKey == cievidence.ReceiptsDurable
	restart := false
	if receiptFloor {
		var ledgerFrom *int64
		if stored.stored {
			if err := tx.QueryRow(ctx, `select ledger_from from ci_event_positions where durable = $1 and worker = 0`, positionKey).Scan(&ledgerFrom); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		replaced := stored.stored && !finding.recreated && stored.consumerCreated != reading.consumerCreated
		if replaced {
			finding.position.lastAppliedSeq, finding.position.fetchedSeq = reading.ackFloor, reading.ackFloor
		}
		restart = finding.first || finding.recreated || replaced || ledgerFrom == nil
	}
	ackAdvance := !watchLoss && reading.ackFloor > finding.position.lastAppliedSeq
	floorUnproved := false
	if ackAdvance && receiptFloor && !restart {
		if from := max(finding.position.lastAppliedSeq+1, reading.firstSeq); from <= reading.ackFloor {
			if err := tx.QueryRow(ctx, `select exists (select 1 from generate_series($2::bigint, $3::bigint) s
				where not exists (select 1 from ci_receipt_commits c where c.stream_epoch = $1 and c.seq = s))`,
				reading.epoch, int64(from), int64(reading.ackFloor)).Scan(&floorUnproved); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
	}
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
	// Count and close only the dedicated copy stream's gaps, including its replaced epoch.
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
	if receiptFloor {
		if _, err := tx.Exec(ctx, `update ci_event_positions set
				ledger_from = case when $2 then $4 else ledger_from end,
				ack_unproved_at = case when $2 then null when $3 then coalesce(ack_unproved_at, clock_timestamp()) else ack_unproved_at end
			where durable = $1 and worker = 0`, positionKey, restart, floorUnproved, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
		if _, err := tx.Exec(ctx, `delete from ci_receipt_commits where stream_epoch <> $1 or seq <= $2`,
			finding.position.epoch, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	return finding, counted, tx.Commit(ctx)
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, bool, error) {
	inserted := map[int64]string{}
	var counted []ciGap
	changed := false
	for _, gap := range finding.gaps {
		if gap.reason == ciGapRetentionPrefix {
			// ci-purge records its loss as a closed operator row before it deletes the copies, so
			// a prefix that row covers is that recorded loss: it writes no row and extends none.
			var covered bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from ci_event_gaps
				where stream_epoch = $1 and operator_purge and first_seq <= $2 and last_seq >= $3)`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq)).Scan(&covered); err != nil {
				return nil, nil, false, err
			}
			if covered {
				continue
			}
		}
		var id int64
		var updated bool
		// Only a retention prefix names the lost sequences; the age alarm's fetched_seq+1 is a guess.
		unmeasured := gap.reason != ciGapRetentionPrefix
		var unappliedFrom *int64
		if gap.unappliedFrom != 0 {
			from := int64(gap.unappliedFrom)
			unappliedFrom = &from
		}
		// Once a lost prefix is recorded, observing the same range again does not
		// change its time or invalidate status reads made after it.
		err := tx.QueryRow(ctx, `with prior as materialized (
			select id from ci_event_gaps where stream_epoch = $1 and closed_at is null and unmeasured = $7
				and ($7 or (first_seq <= $3::bigint + 1 and last_seq + 1 >= $2::bigint))
				and (not $7 or unapplied_from is not distinct from $8::bigint)
			order by id desc limit 1 for update
		), extended as (
			update ci_event_gaps set
				first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
				gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
			where id = (select id from prior) and (not $6 or first_seq > $2 or last_seq < $3)
			returning id
		)
		select id, exists (select 1 from extended) from prior`,
			gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to, gap.reason == ciGapRetentionPrefix, unmeasured,
			unappliedFrom).Scan(&id, &updated)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, unapplied_from)
				values ($1, $2, $3, $4, $5, $6, $7) returning id`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to, unmeasured, unappliedFrom).Scan(&id)
			if err == nil {
				inserted[id] = gap.reason
				updated = true
			}
		case err == nil && gap.reason != ciGapOldestUncommitted && gap.reason != ciGapRetentionPrefix:
			counted = append(counted, gap)
		}
		if err != nil {
			return nil, nil, false, err
		}
		if gap.reason == ciGapRetentionPrefix {
			// A lost prefix that holds the copy an age alarm saw wait past the age limit proves that
			// copy lost, so the alarm's row takes that copy as its extent.
			tag, err := tx.Exec(ctx, `update ci_event_gaps set unmeasured = false, first_seq = unapplied_from, last_seq = unapplied_from
				where stream_epoch = $1 and unmeasured and unapplied_from between $2 and $3`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq))
			if err != nil {
				return nil, nil, false, err
			}
			updated = updated || tag.RowsAffected() > 0
		}
		changed = changed || updated
	}
	return inserted, counted, changed, nil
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
