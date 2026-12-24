package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) postWorkSessionObligation(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineObligationRequest](r)
	_, owedErr := time.Parse(time.RFC3339Nano, in.OwedSince)
	_, deadlineErr := time.Parse(time.RFC3339Nano, in.Deadline)
	if in.Kind != "session_state" && in.Kind != "overdue_child" || !validWorkUUID(in.RequestID) || in.SourceID == "" || owedErr != nil || deadlineErr != nil {
		writeError(w, r, apicode.InvalidJSON, "Name the obligation source, when it became owed, and its deadline.")
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "obligation", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision, PublishEngineAnswer: true}
	req.OverdueChild = in.Kind == "overdue_child"
	req.LocksWorkTree = req.OverdueChild
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, nil, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		if req.OverdueChild {
			return s.openOverdueChild(ctx, tx, issue, actor, in)
		}
		var revision int64
		if err := tx.QueryRow(ctx, `
			select coalesce((select record_revision from work_records where issue_key = $1), 0)
		`, issue.Key).Scan(&revision); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		id, _, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
			AddressedIssue: issue.Key, Kind: in.Kind, SourceKind: in.Kind, SourceID: in.SourceID, SubjectIssue: in.SubjectIssue,
			OwedSince: in.OwedSince, Deadline: in.Deadline, RecordRevision: revision,
		})
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		return committedWorkFactAnswer(engineevent.EngineRequestObligationResult{ObligationID: id, AddressedIssue: issue.Key})
	})
}

func (s *server) openWorkObligation(ctx context.Context, tx pgx.Tx, actor model.Actor, obligation engineevent.EngineWorkObligation) (string, model.Event, error) {
	id, event, err := s.deps.Events.OpenWorkObligation(ctx, tx, actor, obligation)
	if err == nil && event.ID != 0 {
		if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
			*pending = append(*pending, event)
		}
	}
	return id, event, err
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
