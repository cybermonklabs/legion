package delivery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciGapsLost is the ERROR line of a gap the CI intake's watch found (D6, "Gaps and lag"): messages
// of the stream that left it before Dispatch fetched them, which W2-E1A's alert and
// envoy-dispatch ci-backfill answer.
const ciGapsLost = cievents.CIIntakeGapAlertMessage

// The reasons a gap is recorded, as its ERROR line names them: the oldest uncommitted message
// older than the stream's MaxAge (the time rule), a durable deleted and created again, and a
// stream created again.
const (
	ciGapOldestUncommitted = "oldest_uncommitted"
	ciGapConsumerRecreated = "consumer_recreated"
	ciGapStreamRecreated   = "stream_recreated"
)

// ciStreamReading combines the notification stream's state and its CI consumer's state.
type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	consumerCreated     int64
	now                 time.Time
	ruleNow             time.Time // the time rule's clock, read after the durable and oldest reads
	maxAge              time.Duration
	quiet               bool
	oldest              time.Time
	oldestFound         bool
}

// ciPosition is the intake's stored position (ci_event_positions, worker 0): its epoch, the
// newest sequence it fetched, the newest it applied and that message's publish time. stored is
// false where no row is held yet: the intake's first bind.
type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
	receiptCoverageAlarmed bool
}

// ciGap records a detected gap. Sequence bounds are markers when its size is unknown.
type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
	reason            string
}

// ciGapFinding is what one watch makes of a reading against the stored position: the position to
// store, whether it is the first, whether the stream was created again, and the gaps it finds.
type ciGapFinding struct {
	position             ciPosition
	first                bool
	recreated            bool
	gaps                 []ciGap
	recoveryUnknown      string
	recoveryFirstSeq     uint64
	coverageUnknownSince time.Time
}

// findCIGaps evaluates the stored oldest-uncommitted time before advancing it.
func findCIGaps(stored ciPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	if !reading.now.IsZero() {
		now = reading.now
	}
	if !stored.stored {
		start := reading.delivered
		if reading.firstSeq > 0 {
			start = max(start, reading.firstSeq-1)
		}
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: start, lastAppliedSeq: start,
			lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now,
		}}
	}
	if stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq {
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1,
				count: 1, from: stored.lastAppliedPublishedAt, to: now, reason: ciGapStreamRecreated}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: reading.lastSeq,
				lastAppliedSeq: reading.lastSeq, lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	ruleNow := now
	if !reading.ruleNow.IsZero() {
		ruleNow = reading.ruleNow
	}
	createdChanged := stored.consumerCreated != 0 && stored.consumerCreated != reading.consumerCreated
	// The oldest uncommitted message is lost once it is MaxAge old, by the stream's clock read after
	// the oldest read (readCIStream), so a message that expired during the reads counts too. A row
	// for one younger would run from its publish time to an expiry boundary before it, and count a
	// loss of nothing.
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if createdChanged || tooOld {
		seq := stored.fetchedSeq + 1
		from, to := stored.behindSince, ruleNow.Add(-reading.maxAge)
		reason := ciGapOldestUncommitted
		if createdChanged {
			// A delete removed every message above the floor, the oldest at behind_since.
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

// errCIDurableGone is a watch's reading of a durable the hub no longer holds.
var errCIDurableGone = errors.New("the durable is no longer on the hub")

// watchCIPosition locks the stored position, reads the stream and durable, then stores its
// findings and position together. It returns the gaps to count and log (countCIGaps).
func watchCIPosition(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := readCIPosition(ctx, tx, durable, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	// The stream is read only once the position is locked: a fetch's record (recordCIFetch) waits
	// for this transaction, so every fetched sequence stored is one the reading's stream holds, and
	// a last sequence below it is a stream created again, never a reading older than the fetch.
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	// The position lock also prevents a fetch from advancing while this reading is evaluated.
	finding := findCIGaps(stored, reading, now)
	if stored.stored {
		finding.recoveryUnknown, err = cievents.CaptureCILoss(ctx, tx, durable, stored.epoch,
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
	inserted, counted, err := storeCIGaps(ctx, tx, finding)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	// A gap row inserted or extended moves the latest gap's end, which every open head's record
	// reads (a status from before it reads status_before_lane_gap), with no fact of a head: mark
	// every issue with an open head owed, in this transaction, so the settler reads them again.
	if len(finding.gaps) > 0 {
		if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	rows, err := countCIGaps(ctx, tx, now, inserted)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	counted = append(counted, rows...)
	if err := noteCIReceiptCoverage(ctx, tx, durable, stored, reading, &finding, counted); err != nil {
		return ciGapFinding{}, nil, err
	}
	if reading.quiet {
		closedAt := reading.now
		if closedAt.IsZero() {
			closedAt = now
		}
		if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1 where closed_at is null`, closedAt); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6)`,
			durable, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince)
	} else if finding.position != stored {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6, receipt_coverage_alarmed = $9,
			last_applied_published_at = case when $8 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 then $7 else last_commit_at end
			where durable = $1 and worker = 0`,
			durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated,
			finding.position.receiptCoverageAlarmed)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, counted, tx.Commit(ctx)
}

// A mixed stream can retain unrelated traffic on both sides of expired CI
// copies. The receipt horizon limits what we can rule out, even when FirstSeq
// does not advance. This alarm neither records a known loss nor queues a repair.
func noteCIReceiptCoverage(ctx context.Context, tx pgx.Tx, durable string, stored ciPosition,
	reading ciStreamReading, finding *ciGapFinding, counted []ciGap) error {
	if durable != bus.DispatchCIDurable || !stored.stored || stored.epoch == 0 || finding.recreated {
		return nil
	}
	cutoff := reading.ruleNow.Add(-contracts.GitHubCIReceiptTTL)
	if reading.ruleNow.IsZero() || stored.behindSince.IsZero() || stored.behindSince.After(cutoff) {
		return nil
	}
	// A quiet watch or a newer oldest outstanding message ends this episode.
	stillUncovered := !finding.position.behindSince.After(cutoff)
	finding.position.receiptCoverageAlarmed = stored.receiptCoverageAlarmed && stillUncovered
	if stored.receiptCoverageAlarmed || reading.lastSeq <= stored.lastAppliedSeq {
		return nil
	}
	var active, openGap bool
	if err := tx.QueryRow(ctx, `select
			coalesce((select op = 'activate' and recorded_at <= $1 from ci_lane_controls order by generation desc limit 1), false),
			exists (select 1 from ci_event_gaps where stream_epoch = $2 and closed_at is null)`,
		cutoff, stored.epoch).Scan(&active, &openGap); err != nil {
		return err
	}
	if !active {
		return nil
	}
	finding.position.receiptCoverageAlarmed = stillUncovered
	// The prefix checks and known-gap episodes already report their loss.
	if reading.firstSeq <= stored.lastAppliedSeq+1 && !openGap && len(counted) == 0 {
		finding.coverageUnknownSince = stored.behindSince
	}
	return nil
}

// ciGapRecordedOutside is the reason the intake logs for a gap row another process wrote:
// envoy-dispatch ci-purge, or an operator's insert after the copies were off.
const ciGapRecordedOutside = "recorded_outside_the_intake"

// storeCIGaps extends the epoch's open gap row, or inserts a new one. It returns each inserted
// row's id with its reason, and each recording of a changed durable or a re-created stream that
// extended the open row: each of those is a new loss, so it counts again. A time-rule recording
// that extends the open row counts nothing: its row counted when it was inserted.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, error) {
	inserted := map[int64]string{}
	var counted []ciGap
	for _, gap := range finding.gaps {
		var id int64
		err := tx.QueryRow(ctx, `update ci_event_gaps set
			first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
			gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
			where id = (select id from ci_event_gaps where stream_epoch = $1 and closed_at is null
				order by id desc limit 1 for update) returning id`,
			gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
				values ($1, $2, $3, $4, $5) returning id`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to).Scan(&id)
			if err == nil {
				inserted[id] = gap.reason
			}
		case err == nil && gap.reason != ciGapOldestUncommitted:
			counted = append(counted, gap)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return inserted, counted, nil
}

// countCIGaps marks every gap row not yet counted as counted, whoever wrote it, and returns each,
// in id order: the intake's own inserts with their reasons, and rows another process wrote, which
// cannot add to this process's counter itself (ciGapRecordedOutside). A row a transaction still
// open has inserted is counted at a later check, once it commits.
func countCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `update ci_event_gaps set counted_at = $1 where counted_at is null
		returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to`, now)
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

// readCIPosition reads durable's stored position, for update where forUpdate.
func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	query := `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at), receipt_coverage_alarmed
		from ci_event_positions where durable = $1 and worker = 0`
	if forUpdate {
		query += ` for update`
	}
	var position ciPosition
	var fetched, applied int64
	err := q.QueryRow(ctx, query, durable).Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
		&position.consumerCreated, &position.behindSince, &position.receiptCoverageAlarmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	return position, nil
}

// recordCIFetch commits, at the fetch and before the batch applies, the newest sequence fetched and
// its publish time, and the oldest open message's publish time (D7's cutoff), on durable's position
// of epoch: the fetched sequence by greatest, so a redelivered older message never moves it back.
// The batch's commit clears the open time (cievents.RecordApplied).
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
