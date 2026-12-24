package api

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) reconcileUnboundPullRequests(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, pulls []independentPass) error {
	const kind = "pull_request_unbound"
	var sources []string
	for _, pr := range pulls {
		if pr.TaskID != "" {
			continue
		}
		source := issue.Key + ":" + pr.subject()
		sources = append(sources, source)
		id, event, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
			AddressedIssue: issue.Key, Kind: kind, SourceKind: "pull_request", SourceID: source, RecordRevision: pr.Revision,
		})
		if err != nil {
			return err
		}
		if event.ID == 0 {
			if err := s.reopenUnboundPullRequest(ctx, tx, issue, actor, id, source, pr.Revision); err != nil {
				return err
			}
		}
	}
	rows, err := tx.Query(ctx, `update work_obligations set state='cancelled',cancel_reason='premise_stale',
		record_revision=coalesce((select record_revision from work_records where issue_key=$1),record_revision)
		where addressed_issue=$1 and kind=$2 and state='open' and not (source_id=any($3::text[]))
		returning obligation_id::text`, issue.Key, kind, workList(sources))
	if err != nil {
		return err
	}
	cancelled, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range cancelled {
		architect := engineevent.WorkObligationCancelledArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		architect.Payload.ObligationID, architect.Payload.Reason = id, "premise_stale"
		architect.Payload.Detail = "The pull request is no longer unbound on this issue."
		engine := engineevent.WorkObligationCancelledEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		engine.Payload.ObligationID = id
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationCancelled, architect, engine); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) reopenUnboundPullRequest(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, id, source string, revision int64) error {
	var owed, deadline time.Time
	err := tx.QueryRow(ctx, `with clock as (select clock_timestamp() as at)
		update work_obligations set state='open',cancel_reason=null,owed_since=clock.at,
		deadline=clock.at+interval '15 minutes',record_revision=$2 from clock
		where obligation_id=$1 and state='cancelled' and cancel_reason='premise_stale'
		returning owed_since,deadline`, id, revision).Scan(&owed, &deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	architect := engineevent.WorkObligationOpenedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	architect.Payload.ObligationID, architect.Payload.Kind = id, "pull_request_unbound"
	architect.Payload.SourceKind, architect.Payload.SourceID = "pull_request", source
	architect.Payload.OwedSince, architect.Payload.Deadline = workTime(owed), workTime(deadline)
	engine := engineevent.WorkObligationOpenedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.ObligationID, engine.Payload.OwedSince, engine.Payload.Deadline = id, architect.Payload.OwedSince, architect.Payload.Deadline
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationOpened, architect, engine)
}
