package api

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) creditReportEvidence(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, revision int64, sourceIssue string) error {
	if report.Outcome != "pass" && report.Outcome != "fail" {
		return nil
	}
	var role string
	if err := tx.QueryRow(ctx, `select role from work_session_requests where request_id=$1`, report.RequestID).Scan(&role); err != nil {
		return err
	}
	attester := role == "tester" || role == "reviewer" || role == "attester"
	if report.Outcome == "fail" {
		if attester {
			return s.revokeReportEvidence(ctx, tx, issue, actor, report, sourceIssue)
		}
		return nil
	}
	if len(report.Evidence.PullRequests) == 0 || (!attester && role != "implementer") {
		return nil
	}
	if role == "implementer" || len(report.Attests) == 0 {
		return s.captureReportStanding(ctx, tx, issue, actor, &report, revision, sourceIssue, []string{report.TaskID}, true)
	}
	return s.captureReportStanding(ctx, tx, issue, actor, &report, revision, sourceIssue, report.Attests, false)
}

func (s *server) captureReportStanding(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report *engineevent.EngineWorkReport, revision int64, sourceIssue string, tasks []string, receiptOnly bool) error {
	settle := false
	for _, task := range tasks {
		taskIssue := reportEvidenceIssue(issue.Key, sourceIssue, report.TaskID, task)
		independent, err := independentOfImplementation(ctx, tx, taskIssue, task, report.Author.AgentKey)
		if err != nil {
			return err
		}
		for _, pr := range report.Evidence.PullRequests {
			var current, bound bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from pull_request_heads h
				where lower(h.repo)=$3 and h.number=$4 and h.head_sha=$5 and h.state in ('open','merged') and h.read_via is null),
				exists(select 1 from work_pr_implementation_tasks where source_issue=$1 and task_id=$2 and repo=$3 and number=$4)`,
				taskIssue, task, pr.Repo, pr.Number, pr.Head).Scan(&current, &bound); err != nil {
				return err
			}
			id, standing := uuid.NewString(), "unread"
			if current {
				standing = "holds"
			}
			gateOnly := receiptOnly || !independent || !bound
			row, err := tx.Exec(ctx, `insert into work_report_evidence(evidence_id,issue_key,report_id,task_id,work_round,repo,number,commit_sha,
				run_epoch,mode_epoch,receipt_revision,standing,standing_head,gate_only)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,case when $12='holds' then $8 end,$13)
				on conflict do nothing`,
				id, issue.Key, report.ReportID, task, report.WorkRound, pr.Repo, pr.Number, pr.Head, issue.RunEpoch, issue.ModeEpoch, revision, standing, gateOnly)
			if err != nil {
				return err
			}
			if row.RowsAffected() == 0 {
				continue
			}
			settle = settle || bound && !current
			if gateOnly {
				continue
			}
			architect, engine := evidenceStandingEnvelopes(issue, "check_result", id, standing, task, report.WorkRound, pr.Repo, pr.Head, revision, &independent)
			if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
				return err
			}
		}
	}
	if settle {
		_, err := tx.Exec(ctx, `select check_states_owe($1)`, issue.Key)
		return err
	}
	return nil
}

func (s *server) revokeReportEvidence(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, sourceIssue string) error {
	for _, task := range report.FailedTasks {
		if !slices.Contains(report.Attests, task) {
			continue
		}
		taskIssue := reportEvidenceIssue(issue.Key, sourceIssue, report.TaskID, task)
		independent, err := independentOfImplementation(ctx, tx, taskIssue, task, report.Author.AgentKey)
		if err != nil {
			return err
		}
		if !independent {
			continue
		}
		rows, err := tx.Query(ctx, `update work_report_evidence e set revoked=true,standing='stale'
			from work_reports r join work_session_requests source on source.request_id=r.session_request_id,
			work_session_requests failed
			where e.issue_key=$1 and e.task_id=$2 and e.run_epoch=$3 and e.mode_epoch=$4 and not e.revoked
			  and r.issue_key=e.issue_key and r.report_id=e.report_id and failed.request_id=$5
			  and source.owning_issue=failed.owning_issue and source.task_id=failed.task_id and source.role=failed.role
			  and (jsonb_array_length($6::jsonb)=0 or exists (
			    select 1 from jsonb_to_recordset($6::jsonb) as pr(repo text,number bigint,head text)
			    where pr.repo=e.repo and pr.number=e.number and (pr.head=e.commit_sha or exists (
			      select 1 from work_pr_implementation_tasks b join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number
			      where b.source_issue=$7 and b.task_id=e.task_id and b.repo=e.repo and b.number=e.number
			        and h.head_sha=pr.head and h.state in ('open','merged') and h.read_via is null))))
			returning e.evidence_id::text,e.repo,e.commit_sha,e.work_round,e.receipt_revision`,
			issue.Key, task, issue.RunEpoch, issue.ModeEpoch, report.RequestID, workList(report.Evidence.PullRequests), taskIssue)
		if err != nil {
			return err
		}
		revoked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
			ID, Repo, Commit string
			Round, Revision  int64
		}])
		if err != nil {
			return err
		}
		if err := oweIndependentDeliveryOwners(ctx, tx, issue.Key, taskIssue, task); err != nil {
			return err
		}
		for _, item := range revoked {
			architect, engine := evidenceStandingEnvelopes(issue, "check_result", item.ID, "stale", task, item.Round, item.Repo, item.Commit, item.Revision, &independent)
			if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
				return err
			}
		}
	}
	return nil
}

func reportEvidenceIssue(issuingIssue, sourceIssue, assignedTask, attestedTask string) string {
	if attestedTask == assignedTask {
		return sourceIssue
	}
	return issuingIssue
}

func independentOfImplementation(ctx context.Context, tx pgx.Tx, issue, task, agent string) (bool, error) {
	var independent bool
	err := tx.QueryRow(ctx, `select not exists(select 1 from work_session_requests w
		where w.owning_issue=$1 and w.task_id=$2 and w.role='implementer' and (
		  (w.agent_key=$3 and w.current_attempt is not null) or exists (
		    select 1 from issue_session_facts f where f.issue_key=w.issue_key and f.payload->>'request_id'=w.request_id::text
		      and f.proves_running and f.agent_key=$3) or exists (
		    select 1 from work_reports r where r.session_request_id=w.request_id and r.state='credited'
		      and r.payload->'author'->>'agent_key'=$3)))`, issue, task, agent).Scan(&independent)
	return independent, err
}
