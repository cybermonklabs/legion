package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapsLost = "dispatch ci intake: messages left the stream before Dispatch read them"

const (
	ciGapOldestUncommitted = "oldest_uncommitted"
	ciGapConsumerRecreated = "consumer_recreated"
	ciGapStreamRecreated   = "stream_recreated"
)

type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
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
	position  ciPosition
	first     bool
	recreated bool
	gaps      []ciGap
}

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
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if createdChanged || tooOld {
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

var errCIDurableGone = errors.New("the durable is no longer on the hub")

// ciWatchTries is how many times watchCIPosition reads the position and the stream again where the
// position moved between its first read and its transaction.
const ciWatchTries = 3

// errCIPositionMoved is a try of the watch finding the position's epoch or fetched sequence moved
// since the read it made before the stream's; past ciWatchTries the watch answers it, having
// recorded nothing, and the next pass judges the position again.
var errCIPositionMoved = errors.New("the position moved between the watch's first read and its transaction")

// ciPositionRow is durable $1's position row, for update. A fetch record of the previous release
// takes no durable key and holds this row alone, so the watch's transaction takes it NOWAIT and
// waits for it outside (store.HoldStep.AwaitingRows).
const ciPositionRow = `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`

// watchCIPosition judges read's reading of the stream against durable's stored position, records
// the gaps it finds and moves the position.
func watchCIPosition(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	for try := 1; ; try++ {
		finding, counted, err := watchCIPositionOnce(ctx, pool, durable, read, now)
		switch {
		case !errors.Is(err, errCIPositionMoved):
			return finding, counted, err
		case try == ciWatchTries:
			return ciGapFinding{}, nil, fmt.Errorf("%w, in each of %d tries", err, ciWatchTries)
		}
	}
}

// watchCIPositionOnce reads the position, then the stream, both under the durable's key and
// outside any transaction, and judges them in a transaction that holds the position's row, only
// where that row's epoch and fetched sequence are still what the first read found. A fetch
// recorded between the stream's read and the transaction by a writer that takes no durable key
// would otherwise stand as a fetched sequence past the reading's last, which reads as a stream
// created again.
func watchCIPositionOnce(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	var before ciPosition
	var reading ciStreamReading
	step := store.HoldKeys(cievents.DurableKey(durable)).AwaitingRows(ciPositionRow, ciPositionRow+` nowait`, durable).
		Then(func(ctx context.Context, q store.Queryer) error {
			var err error
			if before, err = readCIPosition(ctx, q, durable); err != nil {
				return err
			}
			reading, err = read(ctx)
			return err
		})
	var finding ciGapFinding
	var counted []ciGap
	err := pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{step}, func(tx pgx.Tx) error {
		stored, err := readCIPosition(ctx, tx, durable)
		if err != nil {
			return err
		}
		if stored.stored != before.stored || stored.epoch != before.epoch || stored.fetchedSeq != before.fetchedSeq {
			return errCIPositionMoved
		}
		finding = findCIGaps(stored, reading, now)
		inserted, recorded, err := storeCIGaps(ctx, tx, finding)
		if err != nil {
			return err
		}
		rows, err := countCIGaps(ctx, tx, now, inserted)
		if err != nil {
			return err
		}
		counted = append(recorded, rows...)
		if reading.quiet {
			closedAt := reading.now
			if closedAt.IsZero() {
				closedAt = now
			}
			if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1 where closed_at is null`, closedAt); err != nil {
				return err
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
				consumer_created = $5, behind_since = $6,
				last_applied_published_at = case when $8 then $7 else last_applied_published_at end,
				fetched_published_at = case when $8 then $7 else fetched_published_at end,
				oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
				last_commit_at = case when $8 then $7 else last_commit_at end
				where durable = $1 and worker = 0`,
				durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
				finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated)
		}
		return err
	})
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, counted, nil
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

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

func readCIPosition(ctx context.Context, q store.Queryer, durable string) (ciPosition, error) {
	const query = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at)
		from ci_event_positions where durable = $1 and worker = 0`
	var position ciPosition
	var fetched, applied int64
	err := q.QueryRow(ctx, query, durable).Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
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
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(cievents.DurableKey(durable)))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `update ci_event_positions set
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
	return tx.Commit(ctx)
}
