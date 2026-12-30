package store

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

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
	var answer bus.ControllerHistoricalMailAnswer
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
		if err != nil {
			return err
		}
		answer.Recorded, answer.Created = true, tag.RowsAffected() == 1
		var same bool
		err = tx.QueryRow(ctx, `
			select (stream_epoch = $3 and subject = $4 and stored_at = $5 and stored_at_nanos = $6
				and event_id = $7 and issue_key = $8 and author = $9 and source_session = $10
				and dedupe_key = $11 and message_id = $12 and data = $13 and header_block = $14),
				quarantined_at is not null, coalesce(delivered_sequence, 0)
			from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2 for update`, args...).
			Scan(&same, &answer.Quarantined, &answer.DeliveredSequence)
		if err != nil {
			return err
		}
		if !same {
			return errors.New("stored historical custody differs from the broker copy")
		}
		if err := client.CheckHistoricalMailStream(ctx, copy.Stream); err != nil {
			return err
		}
		if answer.Quarantined || answer.DeliveredSequence != 0 {
			return nil
		}
		probe, cancel := context.WithTimeout(ctx, bus.PublishBound/2)
		defer cancel()
		var pending bool
		if req.Role == "" {
			verdict, err := g.readHistoricalMailVerdict(probe, req, copy, false)
			if err != nil {
				return err
			}
			pending, answer.Settled = verdict == listenerwire.HistoricalMailPending, req.Quarantined && verdict == listenerwire.HistoricalMailSettled
		} else if req.Quarantined {
			cursor, err := client.ReadHistoricalKeptMailCursor(probe, copy.Stream, stored)
			pending, answer.Settled = err == nil && cursor.Pending, err == nil && cursor.Settled
		}
		if !req.Quarantined || !pending {
			return nil
		}
		return tx.QueryRow(ctx, `
			update public.historical_dispatch_mail set quarantined_at = coalesce(quarantined_at, now())
			where stream_id = $1 and stream_sequence = $2 and stream_epoch = $3 and subject = $4 and data = $5 and header_block = $6
			returning quarantined_at is not null`,
			req.StreamID, req.Sequence, copy.Stream.Epoch, stored.Subject, data, header).Scan(&answer.Quarantined)
	})
	if err != nil {
		return bus.ControllerHistoricalMailAnswer{}, err
	}
	return answer, nil
}

func (g *ControllerDeliveryGate) readHistoricalMailVerdict(ctx context.Context, req bus.ControllerHistoricalMailRequest, copy bus.HistoricalMailCopy, operator bool) (string, error) {
	if g.historicalMailPosition == nil {
		return "", errHistoricalMailPosition
	}
	request := listenerwire.HistoricalMailPositionRequest{
		StreamID: copy.Stream.ID, StreamEpoch: copy.Stream.Epoch, Sequence: copy.Stored.Sequence, Subject: copy.Stored.Subject,
		Operator: operator, RelaySequence: req.ConsumerSequence, RelayDeliveries: req.ConsumerDeliveries,
	}
	if req.ConsumerCreatedAt != nil {
		request.RelayReaderCreatedNS = req.ConsumerCreatedAt.UnixNano()
	}
	position, err := g.historicalMailPosition.HistoricalMailPosition(ctx, req.SessionID, request)
	if err != nil {
		return "", errHistoricalMailPosition
	}
	if !operator && (req.ConsumerName != "" || request.RelayReaderCreatedNS != 0 || request.RelaySequence != 0 || request.RelayDeliveries != 0) &&
		(position.Consumer != req.ConsumerName || req.ConsumerCreatedAt == nil || !position.ConsumerCreatedAt.Equal(*req.ConsumerCreatedAt)) {
		return listenerwire.HistoricalMailIndeterminate, nil
	}
	return position.Verdict, nil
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
