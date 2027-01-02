package store

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
)

// HistoricalMailMarkFence is the advisory lock key that orders the quarantine marks against the
// historical mail gate's read after the last stop. A mark holds the lock shared while it proves that
// a listener of this release serves; the gate takes it alone, then proves that none serves.
const HistoricalMailMarkFence int64 = 0x68697374666e6365

var errHistoricalMailMarkUnserved = errors.New("no listener of this release answered the floor probe, so the quarantine mark was not written")

// RecordHistoricalDispatchMail persists the leader's exact copy and confirms the saved evidence.
func (g *ControllerDeliveryGate) RecordHistoricalDispatchMail(ctx context.Context, client *bus.Client, req bus.ControllerHistoricalMailRequest) (bus.ControllerHistoricalMailAnswer, error) {
	copy, err := client.ReadHistoricalMailCopy(ctx, req)
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	stored := copy.Stored
	item := copy.Mail.Envelope
	data, header := append([]byte{}, stored.Data...), append([]byte{}, stored.HeaderBlock...)
	text := func(value string) string { return strings.ReplaceAll(value, "\x00", "") }
	args := []any{
		req.StreamID, req.Sequence, copy.Stream.Epoch, stored.Subject,
		stored.Time.Truncate(time.Microsecond), stored.Time.Nanosecond() % 1000,
		text(item.EventID), text(copy.Mail.IssueKey), text(copy.Mail.Author), text(item.SourceSession), text(item.DedupeKey), text(stored.MsgID),
		data, header,
	}
	var created bool
	err = pgx.BeginFunc(ctx, g.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local synchronous_commit = on`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			insert into public.historical_dispatch_mail (
				stream_id, stream_sequence, stream_epoch, subject, stored_at, stored_at_nanos,
				event_id, issue_key, author, source_session, dedupe_key, message_id, data, header_block)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			on conflict (stream_id, stream_sequence) do nothing`, args...)
		created = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	var same bool
	answer := bus.ControllerHistoricalMailAnswer{Recorded: true, Created: created}
	err = g.pool.QueryRow(ctx, `
		select (stream_epoch = $3 and subject = $4 and stored_at = $5 and stored_at_nanos = $6
			and event_id = $7 and issue_key = $8 and author = $9 and source_session = $10
			and dedupe_key = $11 and message_id = $12 and data = $13 and header_block = $14),
			quarantined_at is not null, coalesce(delivered_sequence, 0)
		from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`, args...).Scan(&same, &answer.Quarantined, &answer.DeliveredSequence)
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	if !same {
		return bus.ControllerHistoricalMailAnswer{}, errors.New("stored historical custody differs from the broker copy")
	}
	if err := client.CheckHistoricalMailStream(ctx, copy.Stream); err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	if !req.Quarantined || answer.Quarantined || answer.DeliveredSequence != 0 {
		return answer, nil
	}
	probe, cancel := context.WithTimeout(ctx, bus.PublishBound/2)
	defer cancel()
	quarantined, settled := client.HistoricalMailQuarantine(probe, req, copy)
	answer.Settled = settled
	if !quarantined {
		return answer, nil
	}
	err = pgx.BeginFunc(ctx, g.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local synchronous_commit = on`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, HistoricalMailMarkFence); err != nil {
			return err
		}
		served, cancel := context.WithTimeout(ctx, bus.PublishBound/2)
		defer cancel()
		if client.ProbeHistoricalMailFloor(served, req.StreamID) != nil {
			return errHistoricalMailMarkUnserved
		}
		return tx.QueryRow(ctx, `
			update public.historical_dispatch_mail set quarantined_at = coalesce(quarantined_at, now())
			where stream_id = $1 and stream_sequence = $2 and stream_epoch = $3 and subject = $4 and data = $5 and header_block = $6
			returning quarantined_at is not null`,
			req.StreamID, req.Sequence, copy.Stream.Epoch, stored.Subject, data, header).Scan(&answer.Quarantined)
	})
	if errors.Is(err, errHistoricalMailMarkUnserved) {
		return answer, nil
	}
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	return answer, nil
}

// ListHistoricalMailCustody reads unresolved custody without relying on retention of the original.
func (g *ControllerDeliveryGate) ListHistoricalMailCustody(ctx context.Context, client *bus.Client, req bus.ControllerHistoricalMailListRequest) (bus.ControllerHistoricalMailListAnswer, error) {
	if req.StreamID == "" || len(req.StreamID) > 128 || req.StreamEpoch <= 0 || req.AfterSequence > math.MaxInt64 {
		return bus.ControllerHistoricalMailListAnswer{}, bus.ErrHistoricalMailListCoordinates
	}
	boundary, err := client.HistoricalMailInventoryBoundary(ctx)
	if err != nil {
		return bus.ControllerHistoricalMailListAnswer{}, err
	}
	if req.StreamID != boundary.StreamID || req.StreamEpoch != boundary.StreamEpoch || req.AfterSequence > boundary.LastSequence {
		return bus.ControllerHistoricalMailListAnswer{}, bus.ErrHistoricalMailListCoordinates
	}

	const pageSize = 128
	answer := bus.ControllerHistoricalMailListAnswer{Rows: make([]bus.ControllerHistoricalMailListRow, 0, pageSize+1)}
	err = pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			select count(*) filter (where stream_id = $1 and stream_epoch = $2),
				coalesce(bool_or(stream_id <> $1 or stream_epoch <> $2 or stream_sequence > $3), false)
			from public.historical_dispatch_mail where delivered_sequence is null`,
			req.StreamID, req.StreamEpoch, min(boundary.LastSequence, uint64(math.MaxInt64))).Scan(&answer.Total, &answer.Unknown); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			select stream_sequence, subject, stored_at, stored_at_nanos,
				quarantined_at is not null or operator_quarantined_at is not null
			from public.historical_dispatch_mail
			where stream_id = $1 and stream_epoch = $2 and stream_sequence > $3 and delivered_sequence is null
			order by stream_sequence limit $4`, req.StreamID, req.StreamEpoch, req.AfterSequence, pageSize+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row bus.ControllerHistoricalMailListRow
			var storedNanos int
			if err := rows.Scan(&row.Sequence, &row.Subject, &row.StoredAt, &storedNanos, &row.Quarantined); err != nil {
				return err
			}
			row.StoredAt = row.StoredAt.UTC().Add(time.Duration(storedNanos))
			answer.Rows = append(answer.Rows, row)
		}
		return rows.Err()
	})
	if err != nil {
		return bus.ControllerHistoricalMailListAnswer{}, err
	}
	if len(answer.Rows) > pageSize {
		answer.Rows = answer.Rows[:pageSize]
		answer.NextSequence = answer.Rows[pageSize-1].Sequence
	}
	stream := bus.HistoricalMailStream{ID: req.StreamID, Epoch: req.StreamEpoch}
	if err := client.CheckHistoricalMailStream(ctx, stream); err != nil {
		return bus.ControllerHistoricalMailListAnswer{}, err
	}
	return answer, nil
}
