package api

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) creditReportEvidence(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, revision int64) error {
	if len(report.Attests) == 0 || len(report.Evidence.PullRequests) == 0 || (report.Outcome != "pass" && report.Outcome != "fail") {
		return nil
	}
	var role string
	if err := tx.QueryRow(ctx, `select role from work_session_requests where request_id=$1`, report.RequestID).Scan(&role); err != nil {
		return err
	}
	if role != "tester" && role != "reviewer" && role != "attester" {
		return nil
	}
	for _, task := range report.Attests {
		if report.Outcome == "fail" && !slices.Contains(report.FailedTasks, task) {
			continue
		}
		for _, pr := range report.Evidence.PullRequests {
			if !commitid.Valid(pr.Head) {
				continue
			}
			pr.Repo, pr.Head = strings.ToLower(pr.Repo), strings.ToLower(pr.Head)
			var current, independent bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from work_pr_bindings b join pull_request_heads h
				on lower(h.repo)=b.repo and h.number=b.number where b.issue_key=$1 and b.task_id=$2 and b.repo=$3 and b.number=$4
				and h.head_sha=$5 and h.state in ('open','merged') and h.read_via is null),
				not exists(select 1 from work_reports r join work_session_requests w on w.request_id=r.session_request_id
				where r.issue_key=$1 and r.task_id=$2 and r.state='credited' and w.role='implementer'
				and r.payload->'author'->>'agent_key'=$6)`, issue.Key, task, pr.Repo, pr.Number, pr.Head, report.Author.AgentKey).
				Scan(&current, &independent); err != nil {
				return err
			}
			if !independent {
				continue
			}
			if report.Outcome == "fail" {
				if !current {
					continue
				}
				rows, err := tx.Query(ctx, `update work_report_evidence set revoked=true,standing='stale' where issue_key=$1
					and task_id=$2 and repo=$3 and number=$4 and work_round=$5 and run_epoch=$6 and mode_epoch=$7 and not revoked
					returning evidence_id::text,commit_sha,receipt_revision`, issue.Key, task, pr.Repo, pr.Number, report.WorkRound, issue.RunEpoch, issue.ModeEpoch)
				if err != nil {
					return err
				}
				revoked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
					ID, Commit string
					Revision   int64
				}])
				if err != nil {
					return err
				}
				for _, item := range revoked {
					if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged,
						evidenceStandingPayload("check_result", item.ID, "stale", task, report.WorkRound, pr.Repo, item.Commit, item.Revision, &independent)); err != nil {
						return err
					}
				}
				if len(revoked) != 0 {
					if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventPullRequestIndependentPassChanged,
						independentPassPayload(task, pr, "failed", "attester_failed")); err != nil {
						return err
					}
				}
				continue
			}
			var bound bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from work_pr_bindings where issue_key=$1 and task_id=$2 and repo=$3 and number=$4)`,
				issue.Key, task, pr.Repo, pr.Number).Scan(&bound); err != nil {
				return err
			}
			if !bound {
				continue
			}
			id, standing := uuid.NewString(), "unread"
			if current {
				standing = "holds"
			}
			row, err := tx.Exec(ctx, `insert into work_report_evidence(evidence_id,issue_key,report_id,task_id,work_round,repo,number,commit_sha,
				run_epoch,mode_epoch,receipt_revision,standing) values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) on conflict do nothing`,
				id, issue.Key, report.ReportID, task, report.WorkRound, pr.Repo, pr.Number, pr.Head, issue.RunEpoch, issue.ModeEpoch, revision, standing)
			if err != nil {
				return err
			}
			if row.RowsAffected() == 0 {
				continue
			}
			if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged,
				evidenceStandingPayload("check_result", id, standing, task, report.WorkRound, pr.Repo, pr.Head, revision, &independent)); err != nil {
				return err
			}
			if current {
				if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventPullRequestIndependentPassChanged,
					independentPassPayload(task, pr, "holds", "attester_passed")); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func independentPassPayload(task string, pr engineevent.EnginePullRequestHead, state, reason string) any {
	payload := engineevent.PullRequestIndependentPassChangedArchitect{}.Payload
	payload.Repo, payload.Number, payload.Head, payload.TaskID, payload.State, payload.Reason = pr.Repo, pr.Number, pr.Head, &task, state, reason
	return payload
}
