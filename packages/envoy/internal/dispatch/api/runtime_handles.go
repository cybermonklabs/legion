package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const legionRuntimeScope = cipheroauth.ScopeLegionRuntime

var legionRuntimeScopes = []string{legionRuntimeScope}

func workRuntimeActor(actor model.Actor, project string) bool {
	return project != "" && actor.Proven && credentialProvesSession(actor) &&
		actor.ID == cipheroauth.LegionRuntimeSessionPrefix+project && projectOfWorkActor(actor) == project &&
		actor.Credential.Holds(legionRuntimeScope)
}

func (s *server) getRuntimeHandle(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	project := projectOfWorkActor(actor)
	if !workRuntimeActor(actor, project) {
		writeError(w, r, apicode.StatusWriteNotPermitted, "only the project runtime may resolve a runtime handle")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	result, failed, err := readRuntimeHandle(ctx, tx, project, r.PathValue("handle"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_ = tx.Rollback(ctx)
	failures, err := s.ciFailureInputs(ctx, failed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result.Inputs = append(result.Inputs, failures...)
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, result)
}

func readRuntimeHandle(ctx context.Context, tx pgx.Tx, project, handle string) (engineevent.EngineRuntimeHandle, []failedCICheck, error) {
	result := engineevent.EngineRuntimeHandle{RuntimeHandle: handle, Inputs: []engineevent.EngineRuntimeInput{}}
	var state string
	var current bool
	var requested []string
	err := tx.QueryRow(ctx, `select w.issue_key, w.request_id::text, w.task_id, w.role, w.model, w.brief, w.checkout, w.inputs,
		w.run_epoch, w.mode_epoch, w.state, w.run_epoch = i.run_epoch and w.mode_epoch = i.mode_epoch,
		(select jsonb_build_object('round_id',v.round_id,'pull_requests',v.pull_requests) from work_review_rounds v where v.request_id=w.request_id)
		from work_session_requests w join issues i on i.key = w.issue_key
		where w.runtime_handle = $1 and i.project_key = $2`, handle, project).
		Scan(&result.IssueKey, &result.RequestID, &result.TaskID, &result.Role, &result.Model, &result.Brief, &result.Checkout,
			&requested, &result.RunEpoch, &result.ModeEpoch, &state, &current, &result.ReviewRound)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil, errorf(apicode.NotFound, "runtime handle not found")
	}
	if err != nil {
		return result, nil, err
	}
	if !current {
		result.State = "stale"
		return result, nil, nil
	}
	result.State = workRequestState(state, true)
	if result.State == "done" {
		result.State = "cancelled"
	}
	if result.State != "open" {
		return result, nil, nil
	}
	var reportsReady bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.work_reports') is not null`).Scan(&reportsReady); err != nil {
		return result, nil, err
	}
	if reportsReady {
		err = tx.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object(
			'report_id', report_id, 'evidence_link', payload->'evidence'->'link')
			order by payload->>'recorded_at', report_id), '[]'::jsonb)
			from work_reports where issue_key = $1 and state = 'credited'
			and (task_id = $2 or report_id::text = any($3))`, result.IssueKey, result.TaskID, requested).Scan(&result.Inputs)
		if err != nil {
			return result, nil, err
		}
	}
	failed, err := readFailedCIChecks(ctx, tx, result.IssueKey, result.TaskID)
	return result, failed, err
}
