package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func workList[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func workTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func (s *server) getWorkRecord(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key = $1`, key))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, issue.Project) || actor.Project != nil && *actor.Project != issue.Project {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	person := human || actor.Credential.IsPerson()
	custodian := actor.Proven && credentialProvesSession(actor) && actor.ID == issue.Custodian &&
		!actor.Credential.Holds(model.ScopeLegionStatus) && (actor.Credential == nil || !actor.Credential.Delegated)
	if !person && !custodian && !workRuntimeActor(actor, issue.Project) {
		writeError(w, r, apicode.StatusWriteNotPermitted, "only the issue custodian, a person, or its project runtime may read the work record")
		return
	}
	record, err := readWorkRecord(ctx, tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, record)
}

func readWorkRecord(ctx context.Context, tx pgx.Tx, issue engineIssue) (engineevent.EngineWorkRecord, error) {
	key := issue.Key
	record := engineevent.EngineWorkRecord{
		IssueKey: key, RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch,
		Tasks: []engineevent.EngineWorkTask{}, SubOwnerOf: []engineevent.EngineWorkSubOwnerOf{},
		Decisions: []engineevent.EngineWorkDecision{}, SessionRequests: []engineevent.EngineWorkSessionRequest{},
		Reports: []engineevent.EngineWorkReport{}, Answers: []engineevent.EngineWorkAskAnswer{}, Checks: []engineevent.EngineWorkCheck{},
		Obligations: []engineevent.EngineWorkObligation{}, Finalized: []engineevent.EngineWorkFinalized{},
		SessionFacts: []engineevent.EngineWorkSessionFact{}, Acceptances: []engineevent.EngineAcceptanceStanding{},
		ReviewVerdicts: []engineevent.EngineReviewStanding{},
	}
	if issue.Custodian != "" {
		record.Custodian = &issue.Custodian
	}
	var adjuncts bool
	if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key = $1), 0),
		to_regclass('public.work_reports') is not null and to_regclass('public.work_obligations') is not null
		and to_regclass('public.issue_session_facts') is not null and to_regclass('public.work_pr_finalized') is not null`, key).
		Scan(&record.RecordRevision, &adjuncts); err != nil {
		return record, err
	}
	if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(payload order by record_revision), '[]'::jsonb)
		from work_decisions where issue_key = $1`, key).Scan(&record.Decisions); err != nil {
		return record, err
	}
	var set engineevent.EngineWorkDeliverySet
	err := tx.QueryRow(ctx, `select record_revision, verification_version, delivers, pull_requests, delivery_check,
		invalidated_at_revision is not null from work_delivery_sets where issue_key = $1`, key).
		Scan(&set.RecordRevision, &set.VerificationVersion, &set.Delivers, &set.PullRequests, &set.DeliveryCheck, &set.Obsolete)
	if err == nil {
		record.DeliverySet = &set
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return record, err
	}
	if adjuncts {
		if err := readWorkRecordFacts(ctx, tx, &record); err != nil {
			return record, err
		}
		acceptances, err := readWorkAcceptances(ctx, tx, key)
		if err != nil {
			return record, err
		}
		for _, row := range acceptances {
			record.Acceptances = append(record.Acceptances, row.Standing)
		}
		reviews, err := readReviewRounds(ctx, tx, key)
		if err != nil {
			return record, err
		}
		for _, row := range reviews {
			record.ReviewVerdicts = append(record.ReviewVerdicts, row.Standing)
		}
		if err := readWorkReportChecks(ctx, tx, &record); err != nil {
			return record, err
		}
		passes, err := readWorkIndependentPasses(ctx, tx, key)
		if err != nil {
			return record, err
		}
		if len(passes) != 0 {
			record.IndependentPasses = &passes
		}
	}
	if err := readWorkTasks(ctx, tx, &record); err != nil {
		return record, err
	}
	err = readWorkRequests(ctx, tx, &record)
	return record, err
}

func readWorkRecordFacts(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	key := record.IssueKey
	for _, source := range []struct {
		sql    string
		target any
	}{
		{`select coalesce(jsonb_agg(payload order by payload->>'recorded_at', report_id), '[]'::jsonb) from work_reports where issue_key = $1 and state <> 'awaiting_receipt'`, &record.Reports},
		{`select coalesce(jsonb_agg(payload order by recorded_at, fact_id), '[]'::jsonb) from issue_session_facts where issue_key = $1`, &record.SessionFacts},
		{`select coalesce(jsonb_agg(to_jsonb(o) order by o.owed_since, o.obligation_id), '[]'::jsonb) from (
			select obligation_id, addressed_issue, kind, source_kind, source_id, subject_issue,
			to_char(owed_since at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as owed_since,
			to_char(deadline at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as deadline, state, cancel_reason, record_revision
			from work_obligations where addressed_issue = $1) o`, &record.Obligations},
	} {
		if err := tx.QueryRow(ctx, source.sql, key).Scan(source.target); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `select repo, number, task_id, outcome, merged_commit, base_ref, protected_base, obligation_id::text
		from work_pr_finalized where issue_key = $1 order by repo, number`, key)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var finalized engineevent.EngineWorkFinalized
		if err := rows.Scan(&finalized.Repo, &finalized.Number, &finalized.TaskID, &finalized.Outcome,
			&finalized.MergedCommit, &finalized.BaseRef, &finalized.ProtectedBase, &finalized.ObligationID); err != nil {
			return err
		}
		if record.DeliverySet != nil && !record.DeliverySet.Obsolete {
			for _, member := range record.DeliverySet.PullRequests {
				if member.Repo == finalized.Repo && member.Number == finalized.Number {
					finalized.InDeliverySet = true
					break
				}
			}
		}
		record.Finalized = append(record.Finalized, finalized)
	}
	return rows.Err()
}

func readWorkTasks(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	rows, err := tx.Query(ctx, `select t.task_id, t.state, t.disposition, t.last_movement_at,
		coalesce((select jsonb_agg(jsonb_build_object('repo', b.repo, 'number', b.number) order by b.repo,b.number)
			from work_pr_bindings b where b.issue_key = t.issue_key and b.task_id = t.task_id), '[]'::jsonb)
		from work_tasks t where t.issue_key = $1 order by t.task_id`, record.IssueKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		task := engineevent.EngineWorkTask{Needs: []engineevent.EngineWorkTaskNeed{}, Steps: []engineevent.EngineWorkStep{}, OpenRequests: []engineevent.EngineWorkOpenRequest{}}
		var movement *time.Time
		if err := rows.Scan(&task.TaskID, &task.State, &task.Disposition, &movement, &task.PullRequests); err != nil {
			return err
		}
		if movement != nil {
			stamp := workTime(*movement)
			task.LastMovementAt = &stamp
		}
		record.Tasks = append(record.Tasks, task)
	}
	return rows.Err()
}

func readWorkRequests(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	rows, err := tx.Query(ctx, `select request_id::text, task_id, role, state, current_attempt::text, session_id, runtime_handle, agent_key, run_epoch, mode_epoch
		from work_session_requests where issue_key = $1 order by request_id`, record.IssueKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	tasks := make(map[string]*engineevent.EngineWorkTask, len(record.Tasks))
	for i := range record.Tasks {
		task := &record.Tasks[i]
		tasks[task.TaskID] = task
	}
	type attemptKey struct{ request, attempt string }
	states := make(map[attemptKey]*engineevent.EngineSessionState, len(record.SessionFacts))
	for i := range record.SessionFacts {
		fact := &record.SessionFacts[i]
		if fact.RequestID != nil {
			states[attemptKey{*fact.RequestID, fact.SessionAttempt}] = &fact.State
			states[attemptKey{request: *fact.RequestID}] = &fact.State
		}
	}
	reports := make(map[string]*engineevent.EngineWorkReport, len(record.Reports))
	for i := range record.Reports {
		report := &record.Reports[i]
		reports[report.RequestID] = report
	}
	for rows.Next() {
		var item engineevent.EngineWorkSessionRequest
		if err := rows.Scan(&item.RequestID, &item.TaskID, &item.Role, &item.State, &item.CurrentAttempt,
			&item.SessionID, &item.RuntimeHandle, &item.AgentKey, &item.RunEpoch, &item.ModeEpoch); err != nil {
			return err
		}
		item.State = workRequestState(item.State, item.RunEpoch == record.RunEpoch && item.ModeEpoch == record.ModeEpoch)
		record.SessionRequests = append(record.SessionRequests, item)
		task := tasks[item.TaskID]
		if task == nil {
			continue
		}
		step := engineevent.EngineWorkStep{Role: item.Role, AgentKey: item.AgentKey, RequestID: item.RequestID, RequestState: item.State, CurrentAttempt: item.CurrentAttempt}
		attempt := attemptKey{request: item.RequestID}
		if item.CurrentAttempt != nil {
			attempt.attempt = *item.CurrentAttempt
		}
		step.LastSessionState = states[attempt]
		if report := reports[item.RequestID]; report != nil {
			step.LastReport = &engineevent.EngineWorkLastReport{ReportID: report.ReportID, Outcome: report.Outcome, Late: report.Late, RecordedAt: report.RecordedAt}
		}
		task.Steps = append(task.Steps, step)
		if item.State == "open" {
			task.OpenRequests = append(task.OpenRequests, engineevent.EngineWorkOpenRequest{
				RequestID: item.RequestID, Role: item.Role, State: item.State, CurrentAttempt: item.CurrentAttempt, SessionID: item.SessionID,
			})
		}
	}
	return rows.Err()
}

func workRequestState(state string, current bool) string {
	switch state {
	case "cancelled", "stale", "done":
		return state
	case "reported", "ended", "failed", "lost":
		return "done"
	}
	if !current {
		return "stale"
	}
	return "open"
}
