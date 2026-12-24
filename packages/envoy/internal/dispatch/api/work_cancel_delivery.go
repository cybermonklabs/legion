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

const takeWorkCancelReceipt = `
	taken as (
		update work_cancel_messages c set taken = true
		from settled d, work_session_requests r
		where d.direct and d.state = 'sent' and c.request_id = d.message_id and c.session_id = d.session_id
		  and not c.taken and r.request_id = c.request_id and r.state = 'cancelled'
		returning r.issue_key, r.run_epoch, r.mode_epoch, c.mode, c.record_revision
	)`

func (s *server) takeRepliedCancelReceipt(ctx context.Context, tx pgx.Tx, delivery model.MessageDelivery) (model.Event, error) {
	var issue engineIssue
	payload := engineevent.EngineWorkCancelDeliveredPayload{RequestID: delivery.MessageID}
	err := tx.QueryRow(ctx, `with settled as (
		select $1::uuid as message_id, $2::text as session_id, 'sent'::text as state, true as direct
	), `+takeWorkCancelReceipt+`
	select issue_key, run_epoch, mode_epoch, mode, record_revision from taken`,
		delivery.MessageID, delivery.SessionID).Scan(&issue.Key, &issue.RunEpoch, &issue.ModeEpoch, &issue.Mode, &payload.RecordRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Event{}, nil
	}
	if err != nil {
		return model.Event{}, err
	}
	return s.appendCancelDeliveryReceipt(ctx, tx, issue, payload)
}

func (s *server) appendCancelDeliveryReceipt(ctx context.Context, tx pgx.Tx, issue engineIssue, payload engineevent.EngineWorkCancelDeliveredPayload) (model.Event, error) {
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue.Key)); err != nil {
		return model.Event{}, err
	}
	actor := model.Actor{Kind: "system", ID: "envoy-delivery"}
	row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventWorkSessionCancelDelivered, actor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
	if err != nil {
		return model.Event{}, err
	}
	return s.appendEvent(ctx, tx, row)
}
