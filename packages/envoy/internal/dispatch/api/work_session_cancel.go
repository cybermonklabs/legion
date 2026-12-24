package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) cancelWorkSession(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, action engineevent.EngineSessionCancelAction) error {
	var session, taskIssue *string
	err := tx.QueryRow(ctx, `
		update work_session_requests set state = 'cancelled'
		where issue_key = $1 and request_id = $2 and run_epoch = $3 and mode_epoch = $4 and state = 'wanted'
		returning coalesce((
		    select f.payload->>'session_id' from issue_session_facts f
		    where f.issue_key = $1 and f.run_epoch = $3 and f.payload->>'request_id' = $2::text
		      and (f.payload->>'state' = 'starting' or f.proves_running)
		      and nullif(f.payload->>'session_id', '') is not null
		    order by `+newestSessionReservation+` limit 1
		), session_id), task_issue_key
	`, issue.Key, action.RequestID, issue.RunEpoch, issue.ModeEpoch).Scan(&session, &taskIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if session != nil && *session != "" {
		if _, err := tx.Exec(ctx, `insert into work_cancel_messages(request_id,session_id,mode,record_revision)
			values ($1,$2,$3,$4)`, action.RequestID, *session, issue.Mode, decision.RecordRevision); err != nil {
			return err
		}
		// The request ID also identifies its reason message. The daemon waits for
		// that receipt without receiving the message text.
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
	architect := engineevent.WorkSessionCancelledArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	architect.Payload.RequestID, architect.Payload.RecordRevision = action.RequestID, decision.RecordRevision
	architect.Payload.DecisionID, architect.Payload.Reason, architect.Payload.TaskIssueKey = decision.DecisionID, action.Reason, taskIssue
	engine := engineevent.WorkSessionCancelledEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.RequestID, engine.Payload.RecordRevision = action.RequestID, decision.RecordRevision
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkSessionCancelled, architect, engine)
}
