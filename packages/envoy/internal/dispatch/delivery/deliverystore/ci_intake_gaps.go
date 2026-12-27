package deliverystore

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciPositionColumns = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
	last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at)
	from ci_event_positions where durable = $1 and worker = 0`

var readCIPosition = store.NewStatement("delivery.readCIPosition", ciPositionColumns, store.Read)
var lockCIPosition = store.NewStatement("delivery.lockCIPosition", ciPositionColumns+` for update`, store.Lock)
var closeCIGaps = store.NewStatement("delivery.closeCIGaps", `update ci_event_gaps set closed_at = $1
	where closed_at is null and (stream_epoch <> $2 or $3)
		and ($4::bigint[] is null or stream_epoch = any($4))`, store.Write)
var insertCIPosition = store.NewStatement("delivery.insertCIPosition", `insert into ci_event_positions
		(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since)
	values ($1, 0, $2, $3, now(), $2, $4, $5, $6)`, store.Write)
var updateCIPosition = store.NewStatement("delivery.updateCIPosition", `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
	consumer_created = $5, behind_since = $6,
	last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
	fetched_published_at = case when $8 then $7 else fetched_published_at end,
	oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
	last_commit_at = case when $8 or $9 then $7 else last_commit_at end
	where durable = $1 and worker = 0`, store.Write)

// Once a lost prefix is recorded, observing the same range again does not
// change its time or invalidate status reads made after it.
var extendCIGap = store.NewStatement("delivery.extendCIGap", `with prior as materialized (
	select id from ci_event_gaps where stream_epoch = $1 and closed_at is null
	order by id desc limit 1 for update
), extended as (
	update ci_event_gaps set
		first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
		gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
	where id = (select id from prior) and (not $6 or first_seq > $2 or last_seq < $3)
	returning id
)
select id, exists (select 1 from extended) from prior`, store.Write)
var insertCIGap = store.NewStatement("delivery.insertCIGap", `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
	values ($1, $2, $3, $4, $5) returning id`, store.Write)
var countCIGaps = store.NewStatement("delivery.countCIGaps", `update ci_event_gaps set counted_at = $1 where counted_at is null
	and ($2::bigint[] is null or stream_epoch = any($2))
	returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to`, store.Write)
var recordCIFetch = store.NewStatement("delivery.recordCIFetch", `update ci_event_positions set
		fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
		fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
		oldest_open_published_at = $5
	where durable = $1 and worker = 0 and stream_epoch = $2`, store.Write)

// ReadCIPosition reads a durable's checkpoint, optionally locking its row in the caller's transaction.
func ReadCIPosition(ctx context.Context, db any, durable string, forUpdate bool) (deliverydata.CIPosition, error) {
	var row pgx.Row
	if forUpdate {
		row = store.RunOn(db).QueryRowStatement(ctx, lockCIPosition, durable)
	} else {
		row = store.RunOn(db).QueryRowStatement(ctx, readCIPosition, durable)
	}
	var position deliverydata.CIPosition
	var fetched, applied int64
	err := row.Scan(&position.Epoch, &fetched, &applied,
		&position.LastAppliedPublishedAt, &position.ConsumerCreated, &position.BehindSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return deliverydata.CIPosition{}, nil
	}
	if err != nil {
		return deliverydata.CIPosition{}, err
	}
	position.Stored, position.FetchedSeq, position.LastAppliedSeq = true, uint64(fetched), uint64(applied)
	return position, nil
}

// CloseCIGaps closes resolved episodes in the watched stream epochs.
func CloseCIGaps(ctx context.Context, tx pgx.Tx, at time.Time, epoch int64, prefixResolved bool, epochs []int64) error {
	_, err := closeCIGaps.Exec(ctx, tx, at, epoch, prefixResolved, epochs)
	return err
}

// InsertCIPosition creates the first checkpoint for a durable.
func InsertCIPosition(ctx context.Context, tx pgx.Tx, durable string, position deliverydata.CIPosition) error {
	_, err := insertCIPosition.Exec(ctx, tx, durable, int64(position.LastAppliedSeq), position.LastAppliedPublishedAt,
		position.Epoch, position.ConsumerCreated, position.BehindSince)
	return err
}

// UpdateCIPosition records a watched checkpoint without advancing publication times except on recreation or acknowledgment.
func UpdateCIPosition(ctx context.Context, tx pgx.Tx, durable string, position deliverydata.CIPosition, recreated, ackAdvance bool) error {
	_, err := updateCIPosition.Exec(ctx, tx, durable, position.Epoch, int64(position.FetchedSeq), int64(position.LastAppliedSeq),
		position.ConsumerCreated, position.BehindSince, position.LastAppliedPublishedAt, recreated, ackAdvance)
	return err
}

// StoreCIGaps extends open episodes or inserts new ones and reports the episodes changed.
func StoreCIGaps(ctx context.Context, tx pgx.Tx, gaps []deliverydata.CIGap) (map[int64]string, []deliverydata.CIGap, bool, error) {
	inserted := map[int64]string{}
	var counted []deliverydata.CIGap
	changed := false
	for _, gap := range gaps {
		var id int64
		var updated bool
		err := extendCIGap.QueryRow(ctx, tx, gap.Epoch, int64(gap.FirstSeq), int64(gap.LastSeq), gap.From, gap.To,
			gap.Reason == deliverydata.CIGapRetentionPrefix).Scan(&id, &updated)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = insertCIGap.QueryRow(ctx, tx, gap.Epoch, int64(gap.FirstSeq), int64(gap.LastSeq), gap.From, gap.To).Scan(&id)
			if err == nil {
				inserted[id], updated = gap.Reason, true
			}
		case err == nil && gap.Reason != deliverydata.CIGapOldestUncommitted && gap.Reason != deliverydata.CIGapRetentionPrefix:
			counted = append(counted, gap)
		}
		if err != nil {
			return nil, nil, false, err
		}
		changed = changed || updated
	}
	return inserted, counted, changed, nil
}

// CountCIGaps marks uncounted episodes and returns them in insertion order.
func CountCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string, epochs []int64) ([]deliverydata.CIGap, error) {
	rows, err := countCIGaps.Query(ctx, tx, now, epochs)
	if err != nil {
		return nil, err
	}
	type counted struct {
		id  int64
		gap deliverydata.CIGap
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (counted, error) {
		var found counted
		var first, last int64
		err := row.Scan(&found.id, &found.gap.Epoch, &first, &last, &found.gap.From, &found.gap.To)
		found.gap.FirstSeq, found.gap.LastSeq, found.gap.Count = uint64(first), uint64(last), 1
		found.gap.Reason = deliverydata.CIGapRecordedOutside
		if reason, ok := inserted[found.id]; ok {
			found.gap.Reason = reason
		}
		return found, err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(found, func(a, b counted) int { return cmp.Compare(a.id, b.id) })
	gaps := make([]deliverydata.CIGap, 0, len(found))
	for _, row := range found {
		gaps = append(gaps, row.gap)
	}
	return gaps, nil
}

// RecordCIFetch advances a fetch only within the stream epoch already recorded for its durable.
func RecordCIFetch(ctx context.Context, db any, durable string, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	tag, err := store.RunOn(db).ExecStatement(ctx, recordCIFetch, durable, epoch, int64(newestSeq), newest, oldest)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("dispatch ci intake: fetch position has no row for the stream epoch")
	}
	return nil
}
