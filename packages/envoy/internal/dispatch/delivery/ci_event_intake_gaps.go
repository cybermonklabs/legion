package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// ciGapsLost is the ERROR line of a gap the CI intake's watch found (D6, "Gaps and lag"): messages
// of the stream that left it before Dispatch fetched them, which W2-E1A's alert and
// envoy-dispatch ci-backfill answer.
const ciGapsLost = "dispatch ci intake: messages left the stream before Dispatch read them"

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
	position  ciPosition
	first     bool
	recreated bool
	gaps      []ciGap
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

// watchCIPosition holds the durable's key (cievents.DurableKey) at session level, reads the stream
// and durable outside any transaction, then locks the stored position and stores its findings and
// position together in one transaction on the same connection. It returns the gaps to count and log
// (countCIGaps).
func watchCIPosition(ctx context.Context, pool *store.Pool, durable string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	conn, ctx, release, err := holdCIDurable(ctx, pool, durable)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer release()
	// The stream is read only once the durable's key is held: a fetch's record (recordCIFetch)
	// waits for the key, so every fetched sequence stored is one the reading's stream holds, and a
	// last sequence below it is a stream created again, never a reading older than the fetch.
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := readCIPosition(ctx, tx, durable, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	finding := findCIGaps(stored, reading, now)
	inserted, counted, err := storeCIGaps(ctx, tx, finding)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	rows, err := countCIGaps(ctx, tx, now, inserted)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	counted = append(counted, rows...)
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
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 then $7 else last_commit_at end
			where durable = $1 and worker = 0`,
			durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, counted, tx.Commit(ctx)
}

// holdCIDurable takes a connection of pool and durable's key (cievents.DurableKey) on its session,
// waiting for it in tries (store.WaitForSessionLock), each its own short implicit transaction, so no
// transaction spans the wait. It answers the connection, ctx marked as holding it
// (poolguard.HoldsConnection), and the release that gives the key and the connection back through
// duty.FreeSessionLock, which closes the connection out of pool where Postgres does not answer that
// the unlock freed the key.
func holdCIDurable(ctx context.Context, pool *store.Pool, durable string) (*pgxpool.Conn, context.Context, func(), error) {
	key := cievents.DurableKey(durable)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, ctx, nil, err
	}
	marked, unmark := poolguard.HoldsConnection(ctx)
	release := func() {
		defer unmark()
		if err := duty.FreeSessionLock(conn, key.Unlock, key.Args...); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			slog.Error("dispatch ci intake: give back the durable's key; its connection leaves the pool", "error", err)
		}
	}
	held, err := store.WaitForSessionLock(marked, conn, key.Session, key.Unlock, key.Args...)
	if err != nil {
		if held {
			release()
		} else {
			conn.Release()
			unmark()
		}
		return nil, ctx, nil, err
	}
	return conn, marked, release, nil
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
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at)
		from ci_event_positions where durable = $1 and worker = 0`
	if forUpdate {
		query += ` for update`
	}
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

// recordCIFetch commits, at the fetch and before the batch applies, the newest sequence fetched and
// its publish time, and the oldest open message's publish time (D7's cutoff), on durable's position
// of epoch: the fetched sequence by greatest, so a redelivered older message never moves it back.
// The batch's commit clears the open time (cievents.RecordApplied). Its transaction holds the
// durable's key from before it begins, so it waits for a watch or a batch outside it.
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
