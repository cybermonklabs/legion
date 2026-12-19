package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciGapsLost is the ERROR line of a gap the CI intake's watch found (D6, "Gaps and lag"): messages
// of the stream that left it before Dispatch fetched them, which W2-E1A's alert and
// envoy-dispatch ci-backfill answer.
const ciGapsLost = "dispatch ci intake: messages left the stream before Dispatch read them"

// ciStreamReading is what the watch read of the CI events stream (STREAM.INFO) and of the intake's
// durable (CONSUMER.INFO): the stream's first and last sequence with their publish times and its
// epoch (bus.StreamEpoch, microseconds), and the durable's delivered sequence.
type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	consumerCreated     int64
	now                 time.Time
	maxAge              time.Duration
	fetchWait           time.Duration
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
	openGapSeq             uint64
}

// ciGap is one gap the watch records in ci_event_gaps: the sequences of epoch that left the stream
// without being worked, how many it counts (1 where the stream was created again and the number is
// unknown), the publish time it is reported from and that of the stream's first message after it.
type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
}

// ciGapFinding is what one watch makes of a reading against the stored position: the position to
// store, whether it is the first, whether the stream was created again, and the gaps it finds.
type ciGapFinding struct {
	position  ciPosition
	first     bool
	recreated bool
	gaps      []ciGap
}

// ciOpenReading is what the intake holds open at a check (ciOpenMessages.snapshot): the handed-back
// and held messages with their publish times. The check runs between batches, in the loop that
// applies them, so no batch is in flight while it runs.
type ciOpenReading struct {
	waiting map[uint64]time.Time
}

// findCIGaps evaluates the stored oldest-uncommitted time before advancing it.
func findCIGaps(stored ciPosition, reading ciStreamReading, _ ciOpenReading, now time.Time) ciGapFinding {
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
				count: 1, from: stored.lastAppliedPublishedAt, to: now}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: reading.lastSeq,
				lastAppliedSeq: reading.lastSeq, lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	createdChanged := stored.consumerCreated != 0 && stored.consumerCreated != reading.consumerCreated
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && now.Sub(stored.behindSince) >= reading.maxAge-reading.fetchWait
	if createdChanged || tooOld {
		seq := stored.fetchedSeq + 1
		if !createdChanged && stored.openGapSeq != 0 {
			seq = stored.openGapSeq
		}
		from, to := stored.behindSince, now.Add(-reading.maxAge)
		if createdChanged {
			from, to = stored.lastAppliedPublishedAt, now
			if tooOld && stored.behindSince.Before(from) {
				from = stored.behindSince
			}
		}
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			count: 1, from: from, to: to})
		finding.position.openGapSeq = seq
	}
	finding.position.consumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.behindSince = now
		finding.position.openGapSeq = 0
	} else if reading.oldestFound {
		finding.position.behindSince = reading.oldest
	}
	return finding
}



// errCIDurableGone is a watch's reading of a durable the hub no longer holds.
var errCIDurableGone = errors.New("the durable is no longer on the hub")

// watchCIPosition locks the stored position of durable, reads the stream and the durable (read)
// and then what the intake holds open (open), makes findCIGaps's finding of them at now, and stores
// the position with the gaps no row records yet, each merged with the rows it touches, in one
// transaction. It answers the finding and the fresh gaps, which alone are counted and logged.
func watchCIPosition(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error),
	open func() ciOpenReading, now time.Time) (ciGapFinding, []ciGap, error) {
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
	finding := findCIGaps(stored, reading, open(), now)
	fresh, err := storeCIGaps(ctx, tx, finding)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since, open_gap_seq)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6, nullif($7, 0))`,
			durable, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince, int64(finding.position.openGapSeq))
	} else if finding.position != stored {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6, open_gap_seq = nullif($7, 0),
			last_applied_published_at = case when $9 then $8 else last_applied_published_at end,
			fetched_published_at = case when $9 then $8 else fetched_published_at end,
			oldest_open_published_at = case when $9 then null else oldest_open_published_at end,
			last_commit_at = case when $9 then $8 else last_commit_at end
			where durable = $1 and worker = 0`,
			durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, int64(finding.position.openGapSeq),
			finding.position.lastAppliedPublishedAt, finding.recreated)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, fresh, tx.Commit(ctx)
}

// storeCIGaps inserts each new gap once and extends its time bounds while it remains open.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) ([]ciGap, error) {
	var fresh []ciGap
	for _, gap := range finding.gaps {
		tag, err := tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
			values ($1, $2, $3, $4, $5) on conflict (stream_epoch, first_seq, last_seq) do nothing`,
			gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 1 {
			fresh = append(fresh, gap)
			continue
		}
		if _, err := tx.Exec(ctx, `update ci_event_gaps set gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
			where stream_epoch = $1 and first_seq = $2 and last_seq = $3`,
			gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to); err != nil {
			return nil, err
		}
	}
	return fresh, nil
}

// readCIPosition reads durable's stored position, for update where forUpdate.
func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	query := `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at), coalesce(open_gap_seq, 0)
		from ci_event_positions where durable = $1 and worker = 0`
	if forUpdate {
		query += ` for update`
	}
	var position ciPosition
	var fetched, applied, openGap int64
	err := q.QueryRow(ctx, query, durable).Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
		&position.consumerCreated, &position.behindSince, &openGap)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	position.openGapSeq = uint64(openGap)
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
