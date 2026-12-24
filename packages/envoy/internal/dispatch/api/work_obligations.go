package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

func (s *server) postWorkSessionObligation(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineObligationRequest](r)
	_, owedErr := time.Parse(time.RFC3339Nano, in.OwedSince)
	_, deadlineErr := time.Parse(time.RFC3339Nano, in.Deadline)
	if in.Kind != "session_state" || !validWorkUUID(in.RequestID) || in.SourceID == "" || owedErr != nil || deadlineErr != nil {
		writeError(w, r, apicode.InvalidJSON, "Name the session state source, when it became owed, and its deadline.")
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "obligation", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision, PublishEngineAnswer: true}
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, nil, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		var revision int64
		if err := tx.QueryRow(ctx, `
			select coalesce((select record_revision from work_records where issue_key = $1), 0)
		`, issue.Key).Scan(&revision); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		id, err := s.openWorkObligation(ctx, tx, issue, actor, &engineevent.EngineWorkObligation{
			Kind: in.Kind, SourceKind: in.Kind, SourceID: in.SourceID, SubjectIssue: in.SubjectIssue,
			OwedSince: in.OwedSince, Deadline: in.Deadline, RecordRevision: revision,
		})
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		return committedWorkFactAnswer(engineevent.EngineRequestObligationResult{ObligationID: id, AddressedIssue: issue.Key})
	})
}

func (s *server) openWorkObligation(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, obligation *engineevent.EngineWorkObligation) (string, error) {
	obligation.AddressedIssue = issue.Key
	inserted, err := workrecord.OpenObligation(ctx, tx, obligation)
	if err != nil || !inserted {
		return obligation.ObligationID, err
	}
	architect, engine := events.WorkObligationOpened(obligation, issue.Mode, issue.RunEpoch, issue.ModeEpoch)
	return obligation.ObligationID, s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationOpened, architect, engine)
}

func readWorkRecordObligations(ctx context.Context, q queryer, key string) ([]engineevent.EngineWorkObligation, error) {
	rows, err := q.Query(ctx, `
		select obligation_id::text, addressed_issue, kind, source_kind, source_id, subject_issue,
		       owed_since, deadline, state, cancel_reason, record_revision
		from work_obligations where addressed_issue = $1 order by owed_since, obligation_id
	`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (engineevent.EngineWorkObligation, error) {
		var obligation engineevent.EngineWorkObligation
		var owed, deadline time.Time
		err := row.Scan(&obligation.ObligationID, &obligation.AddressedIssue, &obligation.Kind,
			&obligation.SourceKind, &obligation.SourceID, &obligation.SubjectIssue, &owed, &deadline,
			&obligation.State, &obligation.CancelReason, &obligation.RecordRevision)
		if err == nil {
			obligation.OwedSince = owed.UTC().Format(time.RFC3339Nano)
			obligation.Deadline = deadline.UTC().Format(time.RFC3339Nano)
		}
		return obligation, err
	})
}
