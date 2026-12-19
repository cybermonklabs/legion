package delivery

import (
	"context"
	"errors"
	"slices"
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

// findCIGaps compares reading and open with stored (D6, "Gaps and lag" and "The stream's epoch"):
//
//   - With no stored position, the first bind records no gap and starts from the durable's delivered
//     sequence, or from just below the stream's first where that is higher: a DeliverAll durable
//     created days before keeps a delivered sequence below the messages MaxAge has removed since
//     (nats-server sets it only when it picks the start), and those are no loss of Dispatch's.
//   - A stream whose epoch differs from the stored one, or whose last sequence is below the stored
//     fetched sequence (a purge never lowers it), was created again: a gap from fetched + 1 of
//     unknown size, counted as 1, after which the position is the new stream's last sequence in
//     the new epoch.
//   - Otherwise each run of sequences below the stream's first that left it without being worked
//     (lostCIRanges) is a gap; the fetched sequence then moves to just below the first.
func findCIGaps(stored ciPosition, reading ciStreamReading, open ciOpenReading, now time.Time) ciGapFinding {
	after := reading.firstTime
	if after.IsZero() {
		after = now
	}
	switch {
	case !stored.stored:
		start := reading.delivered
		if reading.firstSeq > 0 {
			start = max(start, reading.firstSeq-1)
		}
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: start, lastAppliedSeq: start, lastAppliedPublishedAt: after,
		}}
	case stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq:
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1, count: 1,
				from: stored.lastAppliedPublishedAt, to: after}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: reading.lastSeq, lastAppliedSeq: reading.lastSeq,
				lastAppliedPublishedAt: stored.lastAppliedPublishedAt},
		}
	}
	finding := ciGapFinding{position: stored}
	for _, lost := range lostCIRanges(stored, reading, open) {
		finding.gaps = append(finding.gaps, ciGap{epoch: reading.epoch, firstSeq: lost.first, lastSeq: lost.last,
			count: lost.last - lost.first + 1, from: lost.from, to: after})
	}
	if reading.firstSeq > stored.fetchedSeq+1 {
		finding.position.fetchedSeq = reading.firstSeq - 1
	}
	return finding
}

// ciLost is one run of sequences, first to last, that left the stream without being worked, and the
// publish time a gap of it is reported from.
type ciLost struct {
	first, last uint64
	from        time.Time
}

// lostCIRanges are the runs of sequences below the stream's first (gone from it) that Dispatch
// never committed whole, merged where they touch (D6: covered means applied, or parked with its
// payload):
//
//   - above the newest applied: never committed, whether never fetched (sequences a purge or MaxAge
//     took first) or fetched in a batch that kept failing until its messages left (across a restart
//     too), from the newest applied message's publish time;
//   - at or below the newest applied: handed back (a RetryLater, a holder's NakWithDelay) or held in
//     memory when they left, each from its own publish time.
//
// The durable's acknowledgement floor is no part of it: the server moves the floor past a message
// it removes, acknowledged or not (nats-server v2.15.4, consumer.go decStreamPending's processTerm),
// so the floor never trails the stream's first sequence once a message has left.
func lostCIRanges(stored ciPosition, reading ciStreamReading, open ciOpenReading) []ciLost {
	if reading.firstSeq <= 1 {
		return nil
	}
	gone := reading.firstSeq - 1
	var lost []ciLost
	if gone > stored.lastAppliedSeq {
		lost = append(lost, ciLost{first: stored.lastAppliedSeq + 1, last: gone, from: stored.lastAppliedPublishedAt})
	}
	for seq, published := range open.waiting {
		if seq <= gone && seq <= stored.lastAppliedSeq {
			lost = append(lost, ciLost{first: seq, last: seq, from: published})
		}
	}
	return mergeCILost(lost)
}

// mergeCILost sorts lost and merges the runs that overlap or touch, each from its earliest time.
func mergeCILost(lost []ciLost) []ciLost {
	slices.SortFunc(lost, func(a, b ciLost) int { return compareUint(a.first, b.first) })
	var merged []ciLost
	for _, run := range lost {
		if n := len(merged); n > 0 && run.first <= merged[n-1].last+1 {
			last := &merged[n-1]
			last.last = max(last.last, run.last)
			if run.from.Before(last.from) {
				last.from = run.from
			}
			continue
		}
		merged = append(merged, run)
	}
	return merged
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// cutRecordedCIGaps is gaps less the sequences already recorded (recorded, sorted rows of the same
// epoch), so no sequence is counted twice whichever check found it first.
func cutRecordedCIGaps(gaps, recorded []ciGap) []ciGap {
	var cut []ciGap
	for _, gap := range gaps {
		next := gap.firstSeq
		for _, r := range recorded {
			if r.lastSeq < next || r.firstSeq > gap.lastSeq {
				continue
			}
			if r.firstSeq > next {
				piece := gap
				piece.firstSeq, piece.lastSeq = next, r.firstSeq-1
				cut = append(cut, piece)
			}
			next = max(next, r.lastSeq+1)
		}
		if next <= gap.lastSeq {
			piece := gap
			piece.firstSeq = next
			cut = append(cut, piece)
		}
	}
	for i := range cut {
		cut[i].count = cut[i].lastSeq - cut[i].firstSeq + 1
	}
	return cut
}

// mergedCIGapRows are the rows that store fresh, uncovered runs no row records yet, merged with the
// recorded rows they overlap or touch: one row per contiguous run of sequences (D6, term 2), from
// its earliest gap_from to its latest gap_to; and the recorded rows those rows replace.
func mergedCIGapRows(fresh, recorded []ciGap) (write, replace []ciGap) {
	type entry struct {
		gap   ciGap
		fresh bool
	}
	entries := make([]entry, 0, len(fresh)+len(recorded))
	for _, gap := range fresh {
		entries = append(entries, entry{gap: gap, fresh: true})
	}
	for _, gap := range recorded {
		entries = append(entries, entry{gap: gap})
	}
	slices.SortFunc(entries, func(a, b entry) int { return compareUint(a.gap.firstSeq, b.gap.firstSeq) })
	var run ciGap
	var members []ciGap
	hasFresh := false
	closeRun := func() {
		if hasFresh {
			run.count = run.lastSeq - run.firstSeq + 1
			write, replace = append(write, run), append(replace, members...)
		}
	}
	for i, e := range entries {
		if i > 0 && e.gap.firstSeq <= run.lastSeq+1 {
			run.lastSeq = max(run.lastSeq, e.gap.lastSeq)
			if e.gap.from.Before(run.from) {
				run.from = e.gap.from
			}
			if e.gap.to.After(run.to) {
				run.to = e.gap.to
			}
		} else {
			if i > 0 {
				closeRun()
			}
			run, members, hasFresh = e.gap, nil, false
		}
		if e.fresh {
			hasFresh = true
		} else {
			members = append(members, e.gap)
		}
	}
	if len(entries) > 0 {
		closeRun()
	}
	return write, replace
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
	// What is open is read after the stream: a message fetched after the reading is above its first
	// sequence, and one settled since is accounted for by the stored position or the open set.
	finding := findCIGaps(stored, reading, open(), now)
	fresh, err := storeCIGaps(ctx, tx, finding)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch)
			values ($1, 0, $2, $3, now(), $2, $4)`,
			durable, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch)
	} else if finding.position != stored {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4
			where durable = $1 and worker = 0`,
			durable, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq))
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	return finding, fresh, tx.Commit(ctx)
}

// storeCIGaps stores finding's gaps in tx and answers the fresh ones: a re-created stream's marker
// row where no row holds it; otherwise the runs no row records yet, each merged with the recorded
// rows it overlaps or touches into one row per contiguous run.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) ([]ciGap, error) {
	gaps := finding.gaps
	if len(gaps) == 0 {
		return nil, nil
	}
	if finding.recreated {
		var fresh []ciGap
		for _, gap := range gaps {
			tag, err := tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
				values ($1, $2, $3, $4, $5) on conflict (stream_epoch, first_seq, last_seq) do nothing`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to)
			if err != nil {
				return nil, err
			}
			if tag.RowsAffected() == 1 {
				fresh = append(fresh, gap)
			}
		}
		return fresh, nil
	}
	epoch := gaps[0].epoch
	lo, hi := gaps[0].firstSeq, gaps[len(gaps)-1].lastSeq
	recorded, err := recordedCIGaps(ctx, tx, epoch, max(lo, 1)-1, hi+1)
	if err != nil {
		return nil, err
	}
	fresh := cutRecordedCIGaps(gaps, recorded)
	write, replace := mergedCIGapRows(fresh, recorded)
	for _, row := range replace {
		if _, err := tx.Exec(ctx, `delete from ci_event_gaps where stream_epoch = $1 and first_seq = $2 and last_seq = $3`,
			row.epoch, int64(row.firstSeq), int64(row.lastSeq)); err != nil {
			return nil, err
		}
	}
	for _, row := range write {
		if _, err := tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
			values ($1, $2, $3, $4, $5)`, row.epoch, int64(row.firstSeq), int64(row.lastSeq), row.from, row.to); err != nil {
			return nil, err
		}
	}
	return fresh, nil
}

// recordedCIGaps reads the rows ci_event_gaps holds for epoch that reach into first to last, in
// order.
func recordedCIGaps(ctx context.Context, tx pgx.Tx, epoch int64, first, last uint64) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `select first_seq, last_seq, gap_from, gap_to from ci_event_gaps
		where stream_epoch = $1 and first_seq <= $3 and last_seq >= $2 order by first_seq`, epoch, int64(first), int64(last))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var recorded []ciGap
	for rows.Next() {
		gap := ciGap{epoch: epoch}
		var from, to int64
		if err := rows.Scan(&from, &to, &gap.from, &gap.to); err != nil {
			return nil, err
		}
		gap.firstSeq, gap.lastSeq = uint64(from), uint64(to)
		recorded = append(recorded, gap)
	}
	return recorded, rows.Err()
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
