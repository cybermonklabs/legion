package store

import (
	"context"
	"errors"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
)

// HistoricalDispatchMailReceipt is what Dispatch holds of the recipient's take of a copy released from
// historical mail custody. Recipient is the session whose direct mailbox the release went to, empty for a
// kept role copy. TakenBy is the session whose listener reported that the session took the released copy,
// and TakenSequence is the broker sequence of the copy it took; both stay empty until a listener reports it.
type HistoricalDispatchMailReceipt struct {
	Recipient     string
	TakenBy       string
	TakenSequence uint64
}

// RecordHistoricalDispatchMailTaken records that req.SessionID took the copy released under the custody
// permit req.MessageID at req.Sequence of the stream req.StreamID. It records the first take alone, and
// only of the session whose direct mailbox the release went to, and answers false for a copy it holds no
// such release for.
func (g *ControllerDeliveryGate) RecordHistoricalDispatchMailTaken(ctx context.Context, req bus.ControllerArchitectReturnRequest) (bool, error) {
	if req.SessionID == "" || req.StreamID == "" || req.Sequence == 0 || req.Sequence > math.MaxInt64 ||
		!strings.HasPrefix(req.MessageID, "historical-mail-") {
		return false, nil
	}
	var recorded bool
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var destination, taken string
		var delivered, takenSequence uint64
		err := tx.QueryRow(ctx, `
			select destination_subject, coalesce(delivered_sequence, 0), coalesce(taken_session, ''), coalesce(taken_sequence, 0)
			from public.historical_dispatch_mail
			where permit_id = $1 and delivery_stream_id = $2 for update`, req.MessageID, req.StreamID).
			Scan(&destination, &delivered, &taken, &takenSequence)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if recipient, direct := bus.HistoricalDirectMailboxSession(destination); !direct || recipient != req.SessionID ||
			(delivered != 0 && delivered != req.Sequence) {
			return nil
		}
		if taken != "" {
			recorded = taken == req.SessionID && takenSequence == req.Sequence
			return nil
		}
		if _, err := tx.Exec(ctx, `set local synchronous_commit = on`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update public.historical_dispatch_mail set taken_session = $3, taken_sequence = $4, taken_at = now()
			where permit_id = $1 and delivery_stream_id = $2`, req.MessageID, req.StreamID, req.SessionID, req.Sequence); err != nil {
			return err
		}
		recorded = true
		return nil
	})
	return recorded && err == nil, err
}

// HistoricalDispatchMailReceipt reads the recipient's receipt for the copy at sequence of the stream streamID.
func (g *ControllerDeliveryGate) HistoricalDispatchMailReceipt(ctx context.Context, streamID string, sequence uint64) (HistoricalDispatchMailReceipt, error) {
	var receipt HistoricalDispatchMailReceipt
	var destination string
	err := g.pool.QueryRow(ctx, `
		select coalesce(destination_subject, ''), coalesce(taken_session, ''), coalesce(taken_sequence, 0)
		from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`, streamID, sequence).
		Scan(&destination, &receipt.TakenBy, &receipt.TakenSequence)
	if errors.Is(err, pgx.ErrNoRows) {
		return receipt, ErrHistoricalDispatchMailAbsent
	}
	if recipient, direct := bus.HistoricalDirectMailboxSession(destination); direct {
		receipt.Recipient = recipient
	}
	return receipt, err
}
