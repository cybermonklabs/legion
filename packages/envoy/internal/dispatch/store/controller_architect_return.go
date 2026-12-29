package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrControllerArchitectAlreadyReturned means Dispatch recorded custody before the session's acceptance.
var ErrControllerArchitectAlreadyReturned = errors.New("the architect copy was already returned to Dispatch")

// ArchitectDeliveryDisposition reads the outcome of the exact stored effect before relay intake.
func (g *ControllerDeliveryGate) ArchitectDeliveryDisposition(ctx context.Context, client *bus.Client, request bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectDispositionAnswer, error) {
	if request.Handover || request.PrivacyDenied || request.MessageID == "" {
		return bus.ControllerArchitectDispositionAnswer{}, errors.New("invalid architect disposition coordinates")
	}
	copy, err := client.ReadControllerArchitectCopy(ctx, request)
	if err != nil {
		return bus.ControllerArchitectDispositionAnswer{}, err
	}
	return readArchitectDisposition(ctx, g.pool, request, copy)
}

func readArchitectDisposition(ctx context.Context, db Queryer, request bus.ControllerArchitectReturnRequest, copy bus.ControllerArchitectCopy) (bus.ControllerArchitectDispositionAnswer, error) {
	var answer bus.ControllerArchitectDispositionAnswer
	err := db.QueryRow(ctx, `select exists (
			select from public.outbox_architect_returns
			where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4
		), exists (
			select from public.outbox_architect_acceptances
			where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and message_id = $5
		)`, request.StreamID, request.Sequence, copy.EventID, copy.Subject, copy.MessageID).Scan(&answer.Returned, &answer.Accepted)
	return answer, err
}

// ReturnArchitectDelivery records a returned broker copy before the listener settles it.
func (g *ControllerDeliveryGate) ReturnArchitectDelivery(ctx context.Context, client *bus.Client, request bus.ControllerArchitectReturnRequest) error {
	copy, err := client.ReadControllerArchitectCopy(ctx, request)
	if err != nil {
		return err
	}
	return g.withArchitectPermit(ctx, request, copy, func(tx pgx.Tx) error {
		disposition, err := readArchitectDisposition(ctx, tx, request, copy)
		if err != nil {
			return err
		}
		if disposition.Accepted {
			return nil
		}
		if !request.Handover && !request.PrivacyDenied && !copy.EpochMissing {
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
		var retryReason *string
		if !request.Handover {
			switch {
			case request.PrivacyDenied:
				retryReason = new("scope")
			case copy.EpochMissing:
				retryReason = new("missing_epoch")
			}
		}
		_, err = tx.Exec(ctx, `
			insert into public.outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover, retry_reason)
			values ($1, $2, $3, $4, $5, $6)
			on conflict (stream_id, stream_sequence) do update
			set handover = excluded.handover, retry_reason = excluded.retry_reason, processed_at = null
			where not outbox_architect_returns.handover
			  and (excluded.handover or (outbox_architect_returns.retry_reason is null and excluded.retry_reason is not null))
		`, request.StreamID, request.Sequence, copy.EventID, copy.Subject, request.Handover, retryReason)
		return err
	})
}

// AcceptArchitectDelivery records an exact completed intake before its broker acknowledgement.
func (g *ControllerDeliveryGate) AcceptArchitectDelivery(ctx context.Context, client *bus.Client, request bus.ControllerArchitectReturnRequest) error {
	if request.Handover || request.PrivacyDenied || request.MessageID == "" {
		return errors.New("invalid architect acceptance coordinates")
	}
	copy, err := client.ReadControllerArchitectCopy(ctx, request)
	if err != nil {
		return err
	}
	return g.withArchitectPermit(ctx, request, copy, func(tx pgx.Tx) error {
		disposition, err := readArchitectDisposition(ctx, tx, request, copy)
		if err != nil {
			return err
		}
		if disposition.Returned {
			return ErrControllerArchitectAlreadyReturned
		}
		if disposition.Accepted {
			return nil
		}
		_, err = tx.Exec(ctx, `
			insert into public.outbox_architect_acceptances (stream_id, stream_sequence, event_id, subject, message_id)
			values ($1, $2, $3, $4, $5) on conflict (stream_id, stream_sequence) do nothing
		`, request.StreamID, request.Sequence, copy.EventID, copy.Subject, copy.MessageID)
		return err
	})
}

func (g *ControllerDeliveryGate) withArchitectPermit(ctx context.Context, request bus.ControllerArchitectReturnRequest,
	copy bus.ControllerArchitectCopy, write func(pgx.Tx) error,
) error {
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
		return write(tx)
	})
}
