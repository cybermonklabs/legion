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
	actor, _, err := s.optionalActor(r)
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
	_, person := personLogin(actor)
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
	architectKind := "root"
	if issue.Parent != nil {
		architectKind = "child"
	}
	record := engineevent.EngineWorkRecord{
		IssueKey: key, RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch,
		ArchitectKind: &architectKind,
		Tasks:         []engineevent.EngineWorkTask{}, SubOwnerOf: []engineevent.EngineWorkSubOwnerOf{},
		AuthorityEpoch: issue.AuthorityEpoch,
		Decisions:      []engineevent.EngineWorkDecision{}, SessionRequests: []engineevent.EngineWorkSessionRequest{},
		Reports: []engineevent.EngineWorkReport{}, Answers: []engineevent.EngineWorkAskAnswer{}, Checks: []engineevent.EngineWorkCheck{},
		Obligations: []engineevent.EngineWorkObligation{}, Finalized: []engineevent.EngineWorkFinalized{},
		SessionFacts: []engineevent.EngineWorkSessionFact{}, Acceptances: []engineevent.EngineAcceptanceStanding{},
		ReviewVerdicts: []engineevent.EngineReviewStanding{},
	}
	experiment, err := readIssueAdmissionExperiment(ctx, tx, key)
	if err != nil {
		return record, err
	}
	if experiment != nil {
		record.Experiment, err = encodeJSON(experiment)
		if err != nil {
			return record, err
		}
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
	err = tx.QueryRow(ctx, `select record_revision, verification_version, delivers, pull_requests, delivery_check,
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
	if err := readWorkPlan(ctx, tx, &record); err != nil {
		return record, err
	}
	err = readWorkRequests(ctx, tx, &record)
	return record, err
}

func readWorkPlan(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	var plan engineevent.EngineWorkPlan
	var selected []engineevent.EnginePlanSelectionTask
	var roles []engineevent.EnginePlanRole
	err := tx.QueryRow(ctx, `select plan_revision, source, document_ref, tasks, roles from work_plans where issue_key = $1`, record.IssueKey).
		Scan(&plan.PlanRevision, &plan.Source, &plan.DocumentRef, &selected, &roles)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		plan.SelectedTasks, plan.Roles = &selected, &roles
		record.Plan = &plan
		tasks := make(map[string]*engineevent.EngineWorkTask, len(record.Tasks))
		for i := range record.Tasks {
			tasks[record.Tasks[i].TaskID] = &record.Tasks[i]
		}
		for _, task := range selected {
			if view := tasks[task.TaskID]; view != nil {
				view.Merges = task.Merges
				for _, need := range task.Needs {
					view.Needs = append(view.Needs, engineevent.EngineWorkTaskNeed{IssueKey: need.IssueKey, TaskID: need.TaskID, NeededState: "done"})
				}
			}
		}
	}
	rows, err := tx.Query(ctx, `select r.issue_key, r.task_id, r.request_id::text
		from work_session_requests r join issues c on c.key = r.sub_owner_issue and c.parent_key = r.issue_key
		join issues p on p.key = c.parent_key and r.run_epoch = p.run_epoch and r.mode_epoch = p.mode_epoch
		where c.key = $1 and r.state = 'wanted' order by r.issue_key, r.task_id`, record.IssueKey)
	if err != nil {
		return err
	}
	record.SubOwnerOf, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineWorkSubOwnerOf])
	return err
}

func readWorkRecordFacts(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	key := record.IssueKey
	for _, source := range []struct {
		sql    string
		target any
	}{
		{`select coalesce(jsonb_agg(payload order by payload->>'recorded_at', report_id), '[]'::jsonb) from work_reports
			where (issue_key = $1 or task_issue_key = $1) and state <> 'awaiting_receipt'`, &record.Reports},
		{`select coalesce(jsonb_agg(f.payload order by f.recorded_at, f.fact_id), '[]'::jsonb)
			from (select payload, recorded_at, fact_id from issue_session_facts where issue_key=$1
			      union all
			      select f.payload, f.recorded_at, f.fact_id from work_session_requests r
			      join issue_session_facts f on f.issue_key=r.issue_key and f.payload->>'request_id'=r.request_id::text
			      where r.owning_issue=$1 and r.issue_key<>$1) f`, &record.SessionFacts},
		{`select coalesce(jsonb_agg(jsonb_build_object(
			'ask_id', answer.ask_id, 'asker_session', answer.asker_session, 'obligation_id', answer.obligation_id,
			'answered_at', answer.answered_at) order by answer.seq), '[]'::jsonb)
			from (select distinct on (payload->>'ask_id') payload->>'ask_id' ask_id, payload->>'asker_session' asker_session,
				payload->>'obligation_id' obligation_id, payload->'answer'->>'at' answered_at, seq
				from events where issue_key = $1 and type = 'ask.answered' and payload ? 'obligation_id'
				order by payload->>'ask_id', seq desc) answer`, &record.Answers},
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
	rows, err := tx.Query(ctx, `select repo, number, task_id, outcome, merged_commit, base_ref, protected_base, obligation_id::text, unread_reason
		from work_pr_finalized where issue_key = $1 order by repo, number`, key)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var finalized engineevent.EngineWorkFinalized
		if err := rows.Scan(&finalized.Repo, &finalized.Number, &finalized.TaskID, &finalized.Outcome,
			&finalized.MergedCommit, &finalized.BaseRef, &finalized.ProtectedBase, &finalized.ObligationID, &finalized.UnreadReason); err != nil {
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
	rows, err := tx.Query(ctx, `select r.request_id::text, r.task_id, r.role, r.state, r.current_attempt::text, r.session_id,
		r.runtime_handle,r.agent_key,r.run_epoch,r.mode_epoch,r.sub_owner_issue,r.task_issue_key,
		r.run_epoch=i.run_epoch and r.mode_epoch=i.mode_epoch, r.post_plan_role is not null
		from work_session_requests r join issues i on i.key=r.issue_key
		where r.issue_key=$1 or r.owning_issue=$1 order by r.request_id`, record.IssueKey)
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
		var child *string
		var current, postPlan bool
		if err := rows.Scan(&item.RequestID, &item.TaskID, &item.Role, &item.State, &item.CurrentAttempt,
			&item.SessionID, &item.RuntimeHandle, &item.AgentKey, &item.RunEpoch, &item.ModeEpoch, &child, &item.TaskIssueKey, &current, &postPlan); err != nil {
			return err
		}
		item.State = workRequestState(item.State, current)
		record.SessionRequests = append(record.SessionRequests, item)
		if item.TaskIssueKey != nil && *item.TaskIssueKey != record.IssueKey {
			continue
		}
		task := tasks[item.TaskID]
		if task == nil {
			continue
		}
		if child != nil {
			if item.State == "open" || item.State == "done" {
				task.SubOwner = &engineevent.EngineWorkSubOwner{ChildIssue: *child, RequestID: item.RequestID}
			}
			if item.State == "open" {
				task.OpenRequests = append(task.OpenRequests, engineevent.EngineWorkOpenRequest{RequestID: item.RequestID, Role: item.Role, State: item.State})
			}
			continue
		}
		if item.State == "open" {
			task.OpenRequests = append(task.OpenRequests, engineevent.EngineWorkOpenRequest{
				RequestID: item.RequestID, Role: item.Role, State: item.State, CurrentAttempt: item.CurrentAttempt, SessionID: item.SessionID,
			})
		}
		if postPlan {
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
