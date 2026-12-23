package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareReportStanding) }

type reportStandingRow struct {
	check           engineevent.EngineWorkCheck
	head, base      *string
	active, revoked bool
	number          int64
}

func reportStandingRows(ctx context.Context, q queryer, issue string) ([]reportStandingRow, error) {
	rows, err := q.Query(ctx, `select e.evidence_id::text,e.task_id,e.work_round,e.repo,e.number,e.commit_sha,e.standing,e.receipt_revision,
		h.head_sha,h.base_ref,e.run_epoch=i.run_epoch and e.mode_epoch=i.mode_epoch,e.revoked from work_report_evidence e
		join issues i on i.key=e.issue_key
		left join work_pr_bindings b on b.issue_key=i.key and b.repo=e.repo and b.number=e.number and b.task_id=e.task_id
		left join lateral (select head_sha,base_ref from pull_request_heads h where lower(h.repo)=b.repo and h.number=b.number
			and h.read_via is null and h.state in ('open','merged') order by (h.repo=b.repo) desc,h.repo limit 1) h on true
		where e.issue_key=$1 order by e.task_id,e.repo,e.number,e.receipt_revision,e.evidence_id`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reportStandingRow, error) {
		var r reportStandingRow
		e := &r.check
		err := row.Scan(&e.EvidenceID, &e.TaskID, &e.WorkRound, &e.Repo, &r.number, &e.Commit, &e.Standing, &e.ReceiptRevision, &r.head, &r.base, &r.active, &r.revoked)
		e.State, e.CheckID = "yes", e.EvidenceID
		e.PullRequest = &r.number
		return r, err
	})
}

func readWorkReportChecks(ctx context.Context, tx pgx.Tx, record *engineevent.EngineWorkRecord) error {
	rows, err := reportStandingRows(ctx, tx, record.IssueKey)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !r.active {
			r.check.Standing = "stale"
		} else if r.head == nil {
			r.check.Standing = "unread"
		}
		if r.revoked {
			r.check.Standing = "stale"
		}
		record.Checks = append(record.Checks, r.check)
	}
	return nil
}

func prepareReportStanding(ctx context.Context, c *checkStatesSettler, key string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	if c.standing == nil {
		return nil, nil
	}
	rows, err := reportStandingRows(ctx, c.pool, key)
	if err != nil {
		return nil, err
	}
	type change struct {
		row  reportStandingRow
		next string
	}
	var changes []change
	for _, row := range rows {
		if !row.active || row.revoked {
			continue
		}
		next := c.standing.acceptanceStandingOf(ctx, key, row.check.Repo, row.head, row.base, &row.check.Commit)
		if next == "unread" && c.standing.worker != nil {
			computed.retry = true
		}
		if next != row.check.Standing {
			changes = append(changes, change{row, next})
		}
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		var published []model.Event
		for _, move := range changes {
			r, e := move.row, move.row.check
			changed, err := tx.Exec(ctx, `update work_report_evidence e set standing=$2
				where evidence_id=$1 and not revoked and standing=$3 and run_epoch=$4 and mode_epoch=$5
				and array[$6::text,$7::text] = coalesce((select array[h.head_sha,h.base_ref]
					from work_pr_bindings b join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number
					where b.issue_key=e.issue_key and b.task_id=e.task_id and b.repo=e.repo and b.number=e.number
					and h.read_via is null and h.state in ('open','merged') order by (h.repo=e.repo) desc,h.repo limit 1),
					array[null::text,null::text])`,
				e.EvidenceID, move.next, e.Standing, issue.RunEpoch, issue.ModeEpoch, r.head, r.base)
			if err != nil {
				return nil, err
			}
			if changed.RowsAffected() == 0 {
				continue
			}
			payload := evidenceStandingPayload("check_result", e.EvidenceID, move.next, e.TaskID, e.WorkRound, e.Repo, e.Commit, e.ReceiptRevision, new(true))
			fact, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventEvidenceStandingChanged, model.CheckStatesActor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
			if err != nil {
				return nil, err
			}
			stored, err := c.events.Append(ctx, tx, fact)
			if err != nil {
				return nil, err
			}
			published = append(published, stored)
		}
		return published, nil
	}, nil
}
