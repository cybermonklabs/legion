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
}

// ciGap is one gap the watch records in ci_event_gaps: the sequences of epoch that left the stream
// unfetched, how many it counts (1 where the stream was created again and the number is unknown),
// the publish time of the last message applied before it and of the stream's first after it.
type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
}

// ciGapFinding is what one watch makes of a reading against the stored position: the position to
// store, whether it is the first, and the gap to record, if any.
type ciGapFinding struct {
	position ciPosition
	first    bool
	gap      *ciGap
}

// findCIGap compares reading with stored (D6, "Gaps and lag" and "The stream's epoch"):
//
//   - With no stored position, the first bind records no gap and starts from the durable's delivered
//     sequence, with the stream's epoch.
//   - A stream whose epoch differs from the stored one, or whose last sequence is below the stored
//     fetched sequence (a purge never lowers it), was created again: a gap from fetched + 1 of
//     unknown size, counted as 1, after which the position is the new stream's last sequence in
//     the new epoch.
//   - A first sequence above fetched + 1 is a gap of the sequences between; the fetched sequence
//     then moves to just below the first, so the next watch finds none.
//
// The durable's acknowledgement floor is never compared: a purge moves it with the stream.
func findCIGap(stored ciPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	after := reading.firstTime
	if after.IsZero() {
		after = now
	}
	switch {
	case !stored.stored:
		published := reading.firstTime
		if published.IsZero() {
			published = now
		}
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: reading.delivered, lastAppliedSeq: reading.delivered,
			lastAppliedPublishedAt: published,
		}}
	case stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq:
		return ciGapFinding{
			gap: &ciGap{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1, count: 1,
				from: stored.lastAppliedPublishedAt, to: after},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: reading.lastSeq, lastAppliedSeq: reading.lastSeq,
				lastAppliedPublishedAt: stored.lastAppliedPublishedAt},
		}
	case reading.firstSeq > stored.fetchedSeq+1:
		next := stored
		next.fetchedSeq = reading.firstSeq - 1
		return ciGapFinding{
			gap: &ciGap{epoch: reading.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: reading.firstSeq - 1,
				count: reading.firstSeq - 1 - stored.fetchedSeq, from: stored.lastAppliedPublishedAt, to: after},
			position: next,
		}
	default:
		return ciGapFinding{position: stored}
	}
}

// errCIDurableGone is a watch's reading of a durable the hub no longer holds.
var errCIDurableGone = errors.New("the durable is no longer on the hub")

// watchCIPosition locks the stored position of durable, reads the stream and the durable (read),
// makes findCIGap's finding of that reading at now, stores it with its gap row in one transaction,
// and answers the finding and whether its gap row is new (a gap recorded before is not counted or
// logged again).
func watchCIPosition(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error), now time.Time) (ciGapFinding, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := readCIPosition(ctx, tx, durable, true)
	if err != nil {
		return ciGapFinding{}, false, err
	}
	// The stream is read only once the position is locked: a fetch's record (recordCIFetch) waits
	// for this transaction, so every fetched sequence stored is one the reading's stream holds, and
	// a last sequence below it is a stream created again, never a reading older than the fetch.
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, false, err
	}
	finding := findCIGap(stored, reading, now)
	recorded := false
	if finding.gap != nil {
		tag, err := tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
			values ($1, $2, $3, $4, $5) on conflict (stream_epoch, first_seq, last_seq) do nothing`,
			finding.gap.epoch, int64(finding.gap.firstSeq), int64(finding.gap.lastSeq), finding.gap.from, finding.gap.to)
		if err != nil {
			return ciGapFinding{}, false, err
		}
		recorded = tag.RowsAffected() == 1
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch)
			values ($1, 0, $2, $3, now(), $2, $4)`,
			durable, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch)
	} else if finding.gap != nil {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4
			where durable = $1 and worker = 0`,
			durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq))
	}
	if err != nil {
		return ciGapFinding{}, false, err
	}
	return finding, recorded, tx.Commit(ctx)
}

// readCIPosition reads durable's stored position, for update where forUpdate.
func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	query := `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq, last_applied_published_at
		from ci_event_positions where durable = $1 and worker = 0`
	if forUpdate {
		query += ` for update`
	}
	var position ciPosition
	var fetched, applied int64
	err := q.QueryRow(ctx, query, durable).Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt)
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
	_, err := pool.Exec(ctx, `update ci_event_positions set
			fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
			fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
			oldest_open_published_at = $5
		where durable = $1 and worker = 0 and stream_epoch = $2`, durable, epoch, int64(newestSeq), newest, oldest)
	return err
}
