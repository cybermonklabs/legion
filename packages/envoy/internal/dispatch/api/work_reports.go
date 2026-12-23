package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	workReportAwaiting = "awaiting_receipt"
	workReportCredited = "credited"
	workReportLate     = "late"
)

func (s *server) postWorkReport(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineWorkReportRequest](r)
	if !validWorkUUID(in.RequestID) || !validWorkUUID(in.SessionRequestID) ||
		(in.SessionAttempt != nil && !validWorkUUID(*in.SessionAttempt)) || in.WorkRound < 1 ||
		(in.Outcome != "pass" && in.Outcome != "fail" && in.Outcome != "done") {
		writeError(w, r, apicode.InvalidJSON, "Name the report request, the session request, the work round and the outcome.")
		return
	}
	key := r.PathValue("key")
	req := engineRequest{ID: in.RequestID, Kind: "report", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch,
		ExpectedRevision: in.ExpectedRevision}
	caller, resolved := s.brokerCredentialActor(r)
	credential := caller.Credential
	if !resolved || caller.ID == "" || caller.Project == nil || *caller.Project != legionProjectOf(key) ||
		credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.Delegated ||
		credential.Holds(model.ScopeLegionStatus) || credential.Holds(model.ScopePerson) || credential.Holds(legionRuntimeScope) {
		WriteJSON(w, http.StatusForbidden, engineRequesterRefusal(req, engineIssue{}, "writer_not_permitted"))
		return
	}
	var proof workReportProof
	s.commitEngineRequest(w, r, key, req, func(ctx context.Context, tx pgx.Tx, issue engineIssue, _ model.Actor) (string, error) {
		if issue.Mode != "a2" {
			return "writer_not_permitted", nil
		}
		var err error
		proof, err = readWorkReportProof(ctx, tx, issue, in, caller.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "writer_not_permitted", nil
		}
		return "", err
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		return s.recordWorkReport(ctx, tx, issue, actor, in, proof)
	})
}

type workReportProof struct {
	task, agent, state string
}

func readWorkReportProof(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineWorkReportRequest, session string) (workReportProof, error) {
	if in.SessionAttempt == nil {
		return readSubOwnerReportProof(ctx, tx, issue, in, session)
	}
	var proof workReportProof
	var requestState string
	var current, ran bool
	var runEpoch, modeEpoch int64
	// The daemon's first bound receipt, not the report body, proves the launch identity.
	err := tx.QueryRow(ctx, `
		select r.task_id, r.state, r.run_epoch, r.mode_epoch,
		       coalesce(r.current_attempt = $3::text::uuid and r.session_id = $4, false),
		       coalesce(f.proves_running, false),
		       coalesce(f.agent_key, case when r.current_attempt = $3::text::uuid then r.agent_key end, '')
		from work_session_requests r
		left join lateral (
		    select f.payload, f.agent_key, f.proves_running
		    from issue_session_facts f
		    where f.issue_key = r.issue_key and f.run_epoch = r.run_epoch
		      and f.payload->>'request_id' = $2 and f.payload->>'session_attempt' = $3
		      and f.payload->>'role' = r.role and (f.proves_running or f.payload->>'state' = 'starting')
		      and nullif(f.payload->>'session_id', '') is not null
		    order by f.proves_running desc, `+newestSessionReservation+`
		    limit 1
		) f on true
		where r.issue_key = $1 and r.request_id = $2::text::uuid and r.role <> 'architect'
		  and coalesce(f.payload->>'session_id', case when r.current_attempt = $3::text::uuid then r.session_id end) = $4
		  and (r.task_issue_key is null or exists (
		      select 1 from live_work_task_claims c
		      where c.source_issue = r.owning_issue and c.task_id = r.task_id and c.claimant_issue = r.issue_key
		  ))
		for update of r
	`, issue.Key, in.SessionRequestID, *in.SessionAttempt, session).Scan(&proof.task, &requestState, &runEpoch, &modeEpoch, &current, &ran, &proof.agent)
	if err != nil {
		return workReportProof{}, err
	}
	switch {
	case requestState != "wanted" || runEpoch != issue.RunEpoch || modeEpoch != issue.ModeEpoch:
		proof.state = workReportLate
	case current && ran:
		proof.state = workReportCredited
	case ran || in.ModeEpoch != issue.ModeEpoch:
		proof.state = workReportLate
	default:
		proof.state = workReportAwaiting
	}
	if proof.agent == "" {
		proof.agent = in.SessionRequestID
	}
	return proof, nil
}

func readSubOwnerReportProof(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineWorkReportRequest, session string) (workReportProof, error) {
	var proof workReportProof
	var state string
	err := tx.QueryRow(ctx, `
		select r.task_id, coalesce((
		    select f.agent_key from issue_session_facts f
		    where f.issue_key = c.key and f.run_epoch = c.run_epoch and f.payload->>'role' = 'architect'
		      and f.payload->>'session_id' = $3 and f.payload->>'state' = 'running'
		    order by f.recorded_at desc, f.fact_id desc limit 1
		), r.request_id::text), r.state
		from work_session_requests r
		join issues c on c.key = r.sub_owner_issue and c.parent_key = r.issue_key
		where r.issue_key = $1 and r.request_id = $2::text::uuid
		  and r.run_epoch = $4 and r.mode_epoch = $5 and r.session_id is null
		  and r.state in ('wanted', 'reported')
		  and c.claimed_by->>'kind' = 'session' and c.claimed_by->>'id' = $3
		for no key update of r for share of c
	`, issue.Key, in.SessionRequestID, session, issue.RunEpoch, issue.ModeEpoch).Scan(&proof.task, &proof.agent, &state)
	if err != nil {
		return workReportProof{}, err
	}
	proof.state = workReportCredited
	if state == "reported" {
		proof.state = workReportLate
	}
	return proof, nil
}

func (s *server) recordWorkReport(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, in engineevent.EngineWorkReportRequest, proof workReportProof) (engineevent.EngineHTTPAnswer, error) {
	var report engineevent.EngineWorkReport
	if in.SessionAttempt != nil {
		err := tx.QueryRow(ctx, `
			select payload from work_reports
			where issue_key = $1 and session_request_id = $2::text::uuid and session_attempt = $3::text::uuid
		`, issue.Key, in.SessionRequestID, in.SessionAttempt).Scan(&report)
		if err == nil {
			return workReportAnswer(report)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	report = engineevent.EngineWorkReport{
		ReportID: in.RequestID, TaskID: proof.task, RequestID: in.SessionRequestID, SessionAttempt: in.SessionAttempt,
		Outcome: in.Outcome, WorkRound: in.WorkRound, RecordedAt: now.UTC().Format(time.RFC3339Nano),
		Late: proof.state == workReportLate, Author: engineevent.EngineWorkReportAuthor{Session: actor.ID, AgentKey: proof.agent},
		Summary: in.Summary, Evidence: in.Evidence, Attests: in.Attests, FailedTasks: in.FailedTasks, Rating: in.Rating,
	}
	if _, err := tx.Exec(ctx, `
		insert into work_reports (issue_key, report_id, task_id, session_request_id, session_attempt, state, payload, task_issue_key)
		select $1, $2::text::uuid, $3, $4::text::uuid, $5::text::uuid, $6, $7::jsonb, r.task_issue_key
		from work_session_requests r where r.request_id = $4::text::uuid
	`, issue.Key, report.ReportID, report.TaskID, report.RequestID, report.SessionAttempt, proof.state, report); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	switch proof.state {
	case workReportCredited:
		if err := s.creditWorkReport(ctx, tx, issue, actor, &report); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	case workReportLate:
		if err := s.appendWorkReportRecorded(ctx, tx, issue, actor, report); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	return workReportAnswer(report)
}

func workReportAnswer(report engineevent.EngineWorkReport) (engineevent.EngineHTTPAnswer, error) {
	return committedWorkFactAnswer(engineevent.EngineRequestReportResult{
		ReportID: report.ReportID, Late: report.Late, ObligationID: report.ObligationID,
	})
}

func (s *server) resolveHeldWorkReport(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineSessionFactRequest) error {
	if issue.Mode != "a2" {
		return nil
	}
	var report engineevent.EngineWorkReport
	err := tx.QueryRow(ctx, `
		select payload from work_reports
		where issue_key = $1 and session_request_id = $2::text::uuid and session_attempt = $3::text::uuid
		  and state = 'awaiting_receipt' and payload->'author'->>'session' = $4
	`, issue.Key, *in.RequestIDOfSession, in.SessionAttempt, *in.SessionID).Scan(&report)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if in.AgentKey != nil && *in.AgentKey != "" {
		report.Author.AgentKey = *in.AgentKey
	} else {
		report.Author.AgentKey = report.RequestID
	}
	actor := model.Actor{Kind: "session", ID: report.Author.Session, Proven: true}
	return s.creditWorkReport(ctx, tx, issue, actor, &report)
}

func (s *server) creditWorkReport(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report *engineevent.EngineWorkReport) error {
	var revision int64
	var taskIssue *string
	if err := tx.QueryRow(ctx, `select w.record_revision, r.task_issue_key
		from work_records w join work_session_requests r on r.issue_key = w.issue_key
		where w.issue_key = $1 and r.request_id = $2::text::uuid`, issue.Key, report.RequestID).Scan(&revision, &taskIssue); err != nil {
		return err
	}
	id, _, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
		AddressedIssue: issue.Key, Kind: "report", SourceKind: "report", SourceID: report.ReportID, RecordRevision: revision,
		SubjectIssue: taskIssue,
	})
	if err != nil {
		return err
	}
	report.ObligationID = &id
	if _, err := tx.Exec(ctx, `
		with credited as (
		    update work_reports set state = 'credited', payload = $3::jsonb
		    where issue_key = $1 and report_id = $2::text::uuid
		), finished as (
		    update work_session_requests set state = 'reported'
		    where issue_key = $1 and request_id = $4::text::uuid
		      and (sub_owner_issue is null or $6::boolean)
		)
		update work_tasks set last_movement_at = clock_timestamp()
		where issue_key = (select owning_issue from work_session_requests where request_id = $4::text::uuid) and task_id = $5
	`, issue.Key, report.ReportID, *report, report.RequestID, report.TaskID, report.Outcome == "pass"); err != nil {
		return err
	}
	if err := s.appendWorkReportRecorded(ctx, tx, issue, actor, *report); err != nil {
		return err
	}
	return s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor)
}

func (s *server) appendWorkReportRecorded(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport) error {
	recorded := engineevent.WorkReportRecordedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	p := &recorded.Payload
	p.ObligationID, p.RequestID, p.SessionAttempt = report.ObligationID, report.RequestID, report.SessionAttempt
	p.Outcome, p.WorkRound, p.Late = report.Outcome, report.WorkRound, report.Late
	p.ReportID, p.TaskID, p.Summary = report.ReportID, report.TaskID, report.Summary
	if err := tx.QueryRow(ctx, `select task_issue_key from work_session_requests where request_id=$1`, report.RequestID).Scan(&p.TaskIssueKey); err != nil {
		return err
	}
	p.Author = report.Author
	p.Attests, p.FailedTasks = report.Attests, report.FailedTasks
	if report.Rating != nil {
		p.Rating = (*struct {
			Score  int64  `json:"score"`
			Reason string `json:"reason"`
		})(report.Rating)
	}
	p.Evidence.StartCommit, p.Evidence.EndCommit, p.Evidence.Link = report.Evidence.StartCommit, report.Evidence.EndCommit, report.Evidence.Link
	p.Evidence.PullRequests = make([]struct {
		Repo   engineevent.RepositoryKey `json:"repo"`
		Number int64                     `json:"number"`
		Head   engineevent.CommitKey     `json:"head"`
	}, len(report.Evidence.PullRequests))
	for i, pr := range report.Evidence.PullRequests {
		p.Evidence.PullRequests[i] = pr
	}
	engine := engineevent.WorkReportRecordedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.ObligationID, engine.Payload.RequestID, engine.Payload.SessionAttempt = p.ObligationID, p.RequestID, p.SessionAttempt
	engine.Payload.Outcome, engine.Payload.WorkRound, engine.Payload.Late = p.Outcome, p.WorkRound, p.Late
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkReportRecorded, recorded, engine)
}

func readWorkRecordReports(ctx context.Context, q queryer, key string) ([]engineevent.EngineWorkReport, error) {
	rows, err := q.Query(ctx, `
		select payload from work_reports
		where issue_key = $1 and state <> 'awaiting_receipt'
		order by (payload->>'recorded_at')::timestamptz, report_id
	`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[engineevent.EngineWorkReport])
}
