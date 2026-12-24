package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

func (s *server) getWorkRecord(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	record, err := readWorkRecord(r.Context(), s.deps.Store.Pool, r.PathValue("key"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, record)
}

func readWorkRecord(ctx context.Context, q queryer, key string) (engineevent.EngineWorkRecord, error) {
	record := engineevent.EngineWorkRecord{
		Decisions: []engineevent.EngineWorkDecision{}, SessionRequests: []engineevent.EngineWorkSessionRequest{},
		Reports: []engineevent.EngineWorkReport{}, Obligations: []engineevent.EngineWorkObligation{},
		Finalized: []engineevent.EngineWorkFinalized{},
	}
	issue, err := workrecord.ScanIssue(q.QueryRow(ctx, `select `+workrecord.IssueColumns+`, i.last_seq,
			coalesce(w.record_revision, 0),
			(select h.session from issue_role_session_holders h where h.issue_key = i.key and h.role = 'architect'
			 order by h.recorded_at desc, h.session limit 1)
		from issues i`+workrecord.IssueJoin+` left join work_records w on w.issue_key = i.key
		where i.key = $1`, key), &record.Revision, &record.RecordRevision, &record.Custodian)
	if err != nil {
		return record, err
	}
	record.IssueKey, record.RunEpoch, record.Mode, record.ModeEpoch = issue.Key, issue.RunEpoch, issue.Mode, issue.ModeEpoch
	if err := collectInto(ctx, q, &record.Decisions, `select payload from work_decisions where issue_key = $1 order by record_revision`, key); err != nil {
		return record, err
	}
	if err := collectInto(ctx, q, &record.SessionRequests, `select jsonb_build_object(
			'request_id', a.action_id, 'decision_id', a.decision_id, 'record_revision', d.record_revision,
			'task_id', a.payload->'task_id', 'role', a.payload->'role', 'model', a.payload->'model',
			'work_label', a.payload->'work_label', 'agent_key', a.payload->'agent_key',
			'runtime_handle', a.runtime_handle, 'run_epoch', a.run_epoch, 'mode_epoch', a.mode_epoch,
			'reported', exists (`+creditedReportOf+`),
			'holder', (select jsonb_build_object('session', h.session, 'attempt', h.attempt, 'state', h.state,
					'recorded_at', h.recorded_at)
				from issue_role_session_holders h where h.issue_key = a.issue_key and h.request_id = a.action_id
				order by h.recorded_at desc limit 1))
		from work_actions a join work_decisions d on d.decision_id = a.decision_id
		where a.issue_key = $1 and a.kind = 'session_request' order by d.record_revision, a.action_id`, key); err != nil {
		return record, err
	}
	reports, err := readWorkReports(ctx, q, key, nil)
	if err != nil {
		return record, err
	}
	record.Reports = reports
	if err := collectInto(ctx, q, &record.Obligations, `select jsonb_build_object(
			'obligation_id', obligation_id, 'kind', kind, 'source_kind', source_kind, 'source_id', source_id,
			'owed_since', owed_since, 'state', state, 'record_revision', record_revision)
		from work_obligations where issue_key = $1 order by owed_since, obligation_id`, key); err != nil {
		return record, err
	}
	var set engineevent.EngineWorkDeliverySet
	err = q.QueryRow(ctx, `select record_revision, verification_version, delivers, pull_requests, invalidated_at_revision is not null
		from work_delivery_sets where issue_key = $1`, key).
		Scan(&set.RecordRevision, &set.VerificationVersion, &set.Delivers, &set.PullRequests, &set.Obsolete)
	switch {
	case err == nil:
		record.DeliverySet = &set
	case !errors.Is(err, pgx.ErrNoRows):
		return record, err
	}
	if err := collectInto(ctx, q, &record.Finalized, `select jsonb_build_object(
			'repo', payload->'repo', 'number', payload->'number', 'outcome', payload->'outcome',
			'merged_commit', payload->'merged_commit', 'base_ref', payload->'base_ref',
			'protected_base', payload->'protected_base', 'in_delivery_set', payload->'in_delivery_set',
			'obligation_id', payload->'obligation_id', 'finalized_at', created_at)
		from events where issue_key = $1 and type = $2 order by seq`, key, engineevent.EventPullRequestFinalized); err != nil {
		return record, err
	}
	var basis engineevent.EngineCloseBasis
	err = q.QueryRow(ctx, `select holds, basis_revision, work_record_revision, verification_version, unmet
		from issue_close_basis where issue_key = $1`, key).
		Scan(&basis.Holds, &basis.BasisRevision, &basis.WorkRecordRevision, &basis.VerificationVersion, &basis.Unmet)
	switch {
	case err == nil:
		record.CloseBasis = &basis
	case !errors.Is(err, pgx.ErrNoRows):
		return record, err
	}
	return record, nil
}

func collectInto[T any](ctx context.Context, q queryer, into *[]T, query string, args ...any) error {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) {
		var raw []byte
		var value T
		if err := row.Scan(&raw); err != nil {
			return value, err
		}
		return value, json.Unmarshal(raw, &value)
	})
	if err != nil {
		return err
	}
	*into = append(*into, collected...)
	return nil
}

func readWorkReports(ctx context.Context, q queryer, key string, ids []string) ([]engineevent.EngineWorkReport, error) {
	reports := []engineevent.EngineWorkReport{}
	err := collectInto(ctx, q, &reports, `select jsonb_build_object(
			'handoff_id', h.id, 'phase', h.phase, 'request_id', h.session_request_id, 'attempt', h.attempt,
			'outcome', h.outcome, 'author', h.author->>'id', 'recorded_at', h.created_at,
			'credited', o.obligation_id is not null, 'obligation_id', o.obligation_id, 'evidence', h.evidence)
		from handoffs h
		left join work_obligations o on o.issue_key = h.issue_key and o.source_kind = 'handoff' and o.source_id = h.id::text
		where h.issue_key = $1 and h.session_request_id is not null and ($2::text[] is null or h.id::text = any($2))
		order by h.created_at, h.id`, key, ids)
	return reports, err
}

func (s *server) putWorkDeliverySet(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineDeliverySetRequest](r)
	req := engineRequest{kind: "delivery_set", runEpoch: body.RunEpoch, modeEpoch: body.ModeEpoch, expectedRecordRevision: body.ExpectedRecordRevision, actor: body.Actor}
	s.commitEngineRequest(w, r, req, func(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, _ model.Actor, _ string, _ int64) (engineCommit, error) {
		revision, err := advanceWorkRecord(ctx, tx, issue.Key)
		if err != nil {
			return engineCommit{}, err
		}
		_, err = tx.Exec(ctx, `insert into work_delivery_sets (issue_key, record_revision, verification_version, delivers, pull_requests)
			values ($1, $2, $3, $4, $5)
			on conflict (issue_key) do update set record_revision = excluded.record_revision,
				verification_version = excluded.verification_version, delivers = excluded.delivers,
				pull_requests = excluded.pull_requests, invalidated_at_revision = null`,
			issue.Key, revision, body.VerificationVersion, body.Delivers, nonNilList(body.PullRequests))
		return engineCommit{result: engineevent.EngineDeliverySetResult{VerificationVersion: body.VerificationVersion}}, err
	}, nil)
}

func (s *server) getRuntimeHandle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var handle engineevent.EngineRuntimeHandle
	var raw []byte
	err = s.deps.Store.Pool.QueryRow(ctx, `select a.issue_key, a.action_id::text, a.run_epoch, a.mode_epoch, a.payload
		from work_actions a where a.runtime_handle = $1`, r.PathValue("handle")).
		Scan(&handle.IssueKey, &handle.RequestID, &handle.RunEpoch, &handle.ModeEpoch, &raw)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !provesIssueDaemon(actor.Credential, handle.IssueKey) {
		writeError(w, r, apicode.IssueNotFound, "no such runtime handle")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var action engineevent.EngineSessionRequestAction
	if err := json.Unmarshal(raw, &action); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	handle.RuntimeHandle = r.PathValue("handle")
	handle.TaskID, handle.Role, handle.Model, handle.WorkLabel = action.TaskID, action.Role, action.Model, action.WorkLabel
	handle.AgentKey, handle.Brief, handle.Checkout = action.AgentKey, action.Brief, action.Checkout
	handle.Inputs = []engineevent.EngineWorkReport{}
	if len(action.Inputs) > 0 {
		if handle.Inputs, err = readWorkReports(ctx, s.deps.Store.Pool, handle.IssueKey, action.Inputs); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, handle)
}
