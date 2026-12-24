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
	result, err := readRuntimeHandle(ctx, tx, project, r.PathValue("handle"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, result)
}

func readRuntimeHandle(ctx context.Context, tx pgx.Tx, project, handle string) (engineevent.EngineRuntimeHandle, error) {
	result := engineevent.EngineRuntimeHandle{RuntimeHandle: handle, Inputs: []engineevent.EngineRuntimeInput{}}
	var state string
	var current bool
	var requested []string
	err := tx.QueryRow(ctx, `select w.issue_key, w.request_id::text, w.task_id, w.role, w.model, w.brief, w.checkout, w.inputs,
		w.run_epoch, w.mode_epoch, w.state, w.run_epoch = i.run_epoch and w.mode_epoch = i.mode_epoch
			and not exists(select 1 from work_review_rounds v where v.request_id=w.request_id and v.state='superseded'),
		(select jsonb_build_object('round_id',v.round_id,'pull_requests',v.pull_requests) from work_review_rounds v where v.request_id=w.request_id),
		w.task_issue_key,
		(select d.definition from work_plans p cross join lateral jsonb_array_elements(p.roles) as d(definition)
		     where p.issue_key=w.issue_key and d.definition->>'name'=w.role limit 1)
		from work_session_requests w join issues i on i.key = w.issue_key
		where w.runtime_handle = $1 and i.project_key = $2`, handle, project).
		Scan(&result.IssueKey, &result.RequestID, &result.TaskID, &result.Role, &result.Model, &result.Brief, &result.Checkout,
			&requested, &result.RunEpoch, &result.ModeEpoch, &state, &current, &result.ReviewRound, &result.TaskIssueKey, &result.RoleDefinition)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, errorf(apicode.NotFound, "runtime handle not found")
	}
	if err != nil {
		return result, err
	}
	if !current {
		result.State = "stale"
		return result, nil
	}
	result.State = workRequestState(state, true)
	if result.State == "done" {
		result.State = "cancelled"
	}
	if result.State != "open" {
		return result, nil
	}
	var reportsReady bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.work_reports') is not null`).Scan(&reportsReady); err != nil {
		return result, err
	}
	if reportsReady {
		err = tx.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object(
			'report_id', r.report_id, 'evidence_link', r.payload->'evidence'->'link')
			order by r.payload->>'recorded_at', r.report_id), '[]'::jsonb)
			from work_reports r join work_session_requests original on original.request_id=r.session_request_id
			where r.state='credited' and ((original.owning_issue = coalesce($4,$1) and r.task_id=$2)
			      or (r.issue_key=$1 and r.report_id::text=any($3)))`, result.IssueKey, result.TaskID, requested, result.TaskIssueKey).
			Scan(&result.Inputs)
		if err != nil {
			return result, err
		}
	}
	var failures []engineevent.EngineRuntimeInput
	if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('check_id',f.check_id,'failure_link',f.failure_link)
		order by f.observed_at,f.source_id),'[]'::jsonb) from work_ci_failures f
		where f.issue_key=$1 and f.task_id=$2 and f.run_epoch=$3 and f.mode_epoch=$4
		and exists (select 1 from work_pr_bindings b join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number
		    where b.issue_key=f.issue_key and b.task_id=f.task_id and b.repo=f.repo
		      and h.head_sha=f.head and h.state='open' and h.read_via is null)`,
		result.IssueKey, result.TaskID, result.RunEpoch, result.ModeEpoch).Scan(&failures); err != nil {
		return result, err
	}
	result.Inputs = append(result.Inputs, failures...)
	return result, nil
}
