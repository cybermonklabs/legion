package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) appendCancelDeliveryReceipt(ctx context.Context, tx pgx.Tx, delivery model.MessageDelivery) (model.Event, error) {
	var issue engineIssue
	var payload engineevent.EngineWorkCancelDeliveredPayload
	payload.RequestID = delivery.MessageID
	err := tx.QueryRow(ctx, `update work_cancel_messages c set taken=true from work_session_requests r
		where c.request_id=$1 and c.session_id=$2 and not c.taken and r.request_id=c.request_id and r.state='cancelled'
		returning r.issue_key,r.run_epoch,r.mode_epoch,c.mode,c.record_revision`,
		delivery.MessageID, delivery.SessionID).Scan(&issue.Key, &issue.RunEpoch, &issue.ModeEpoch, &issue.Mode, &payload.RecordRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Event{}, nil
	}
	if err != nil {
		return model.Event{}, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue.Key)); err != nil {
		return model.Event{}, err
	}
	actor := model.Actor{Kind: "system", ID: "envoy-delivery"}
	architect := engineevent.WorkSessionCancelDeliveredArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch, Payload: payload}
	projected := engineevent.WorkSessionCancelDeliveredEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch, Payload: payload}
	row := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventWorkSessionCancelDelivered, actor, nil), architect, projected)
	return s.appendEvent(ctx, tx, row)
}
