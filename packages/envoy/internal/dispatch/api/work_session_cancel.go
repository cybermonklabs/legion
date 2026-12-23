package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) cancelWorkSession(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, action engineevent.EngineSessionCancelAction) error {
	var session *string
	err := tx.QueryRow(ctx, `
		update work_session_requests set state = 'cancelled'
		where issue_key = $1 and request_id = $2 and run_epoch = $3 and mode_epoch = $4 and state = 'wanted'
		returning coalesce(session_id, (
		    select f.payload->>'session_id' from issue_session_facts f
		    where f.issue_key = $1 and f.run_epoch = $3 and f.payload->>'request_id' = $2::text
		      and f.payload->>'state' = 'starting' and nullif(f.payload->>'session_id', '') is not null
		    order by f.recorded_at desc, f.fact_id desc limit 1
		))
	`, issue.Key, action.RequestID, issue.RunEpoch, issue.ModeEpoch).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if session != nil && *session != "" {
		// The request ID also identifies the message, so the daemon can wait for its receipt
		// without reading the message or carrying its text in the cancellation event.
		if _, err := tx.Exec(ctx, `insert into work_cancel_messages(request_id,session_id,mode,record_revision)
			values ($1,$2,$3,$4)`, action.RequestID, *session, issue.Mode, decision.RecordRevision); err != nil {
			return err
		}
		input := createMessageInput{Body: action.Reason, Target: new("session:" + *session), Delivery: new("steer")}
		delivery, err := validateCreateMessage(&input)
		if err != nil {
			return err
		}
		var written storedMessageWrite
		message, _, err := s.writeStoredMessage(ctx, tx, action.RequestID, nil, input, delivery, false, actor, &written)
		if err != nil {
			return err
		}
		if pending, ok := ctx.Value(engineCommitDeliveriesKey{}).(*[]engineMessageDelivery); ok {
			*pending = append(*pending, engineMessageDelivery{message: message, written: written})
		}
	}
	payload := engineevent.WorkSessionCancelledArchitect{}.Payload
	payload.RequestID, payload.RecordRevision, payload.DecisionID, payload.Reason = action.RequestID, decision.RecordRevision, decision.DecisionID, action.Reason
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkSessionCancelled, payload)
}
