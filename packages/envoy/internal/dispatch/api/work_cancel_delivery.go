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
	err := tx.QueryRow(ctx, `select r.issue_key,r.run_epoch,r.mode_epoch,c.mode,c.record_revision
		from work_cancel_messages c join work_session_requests r using (request_id)
		where c.request_id=$1 and c.session_id=$2 and not c.taken and r.state='cancelled'`,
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
	claimed, err := tx.Exec(ctx, `update work_cancel_messages set taken=true where request_id=$1 and not taken`, delivery.MessageID)
	if err != nil || claimed.RowsAffected() == 0 {
		return model.Event{}, err
	}
	actor := model.Actor{Kind: "system", ID: "envoy-delivery"}
	row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventWorkSessionCancelDelivered, actor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
	if err != nil {
		return model.Event{}, err
	}
	return s.appendEvent(ctx, tx, row)
}
