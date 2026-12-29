package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ReturnArchitectDelivery records a returned broker copy before the listener settles it.
func (g *ControllerDeliveryGate) ReturnArchitectDelivery(ctx context.Context, client *bus.Client, request bus.ControllerArchitectReturnRequest) error {
	copy, err := client.ReadControllerArchitectCopy(ctx, request)
	if err != nil {
		return err
	}
	return g.write(ctx, func(tx pgx.Tx) error {
		var bound bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from public.controller_delivery_reservations
				where permit_id = $1 and permit_sequence = $2 and session_id = $3 and epoch = $4
				  and (result is null or result = $5))
		`, copy.PermitID, copy.PermitSequence, request.SessionID, copy.Epoch, bus.DeliveryPermitCommitted).Scan(&bound); err != nil {
			return err
		}
		if !bound {
			return ErrControllerDeliveryPermit
		}
		if !request.Handover {
			var state listenerwire.ControllerDeliveryState
			if err := tx.QueryRow(ctx, `select `+controllerDeliveryStateFields, request.SessionID).
				Scan(&state.Epoch, &state.Controller, &state.Pending); err != nil {
				return err
			}
			if state.Pending {
				return ErrControllerDeliveryPending
			}
			if !state.Controller && state.Epoch == copy.Epoch {
				return errors.New("the architect copy is still eligible for its recipient")
			}
		}
		_, err := tx.Exec(ctx, `
			insert into public.outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover)
			values ($1, $2, $3, $4, $5)
			on conflict (stream_id, stream_sequence) do update set handover = true, processed_at = null
			where excluded.handover and not outbox_architect_returns.handover
		`, request.StreamID, request.Sequence, copy.EventID, copy.Subject, request.Handover)
		return err
	})
}
