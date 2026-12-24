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
	check                     engineevent.EngineWorkCheck
	head, base, standingHead  *string
	active, revoked, gateOnly bool
	sourceIssue               string
	number                    int64
}

func reportStandingRows(ctx context.Context, q queryer, issue string) ([]reportStandingRow, error) {
	rows, err := q.Query(ctx, `select e.evidence_id::text,e.task_id,e.work_round,e.repo,e.number,e.commit_sha,e.standing,e.receipt_revision,
		h.head_sha,h.base_ref,e.run_epoch=i.run_epoch and e.mode_epoch=i.mode_epoch,e.revoked,e.gate_only,e.standing_head,
		coalesce(case when e.task_id=r.task_id then r.task_issue_key end,r.issue_key) as source_issue
		from work_report_evidence e join issues i on i.key=e.issue_key
		join work_reports r on r.issue_key=e.issue_key and r.report_id=e.report_id
		left join lateral (select head_sha,base_ref from pull_request_heads h where lower(h.repo)=e.repo and h.number=e.number
			and h.read_via is null and h.state in ('open','merged') and exists (
				select 1 from work_pr_implementation_tasks b
				where b.source_issue=coalesce(case when e.task_id=r.task_id then r.task_issue_key end,r.issue_key)
				and b.repo=e.repo and b.number=e.number and b.task_id=e.task_id)
			order by (h.repo=e.repo) desc,h.repo limit 1) h on true
		where e.issue_key=$1 order by e.task_id,e.repo,e.number,e.receipt_revision,e.evidence_id`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reportStandingRow, error) {
		var r reportStandingRow
		e := &r.check
		err := row.Scan(&e.EvidenceID, &e.TaskID, &e.WorkRound, &e.Repo, &r.number, &e.Commit, &e.Standing, &e.ReceiptRevision,
			&r.head, &r.base, &r.active, &r.revoked, &r.gateOnly, &r.standingHead, &r.sourceIssue)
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
		if r.gateOnly {
			continue
		}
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
		if next == "unread" && row.head != nil && c.standing.worker != nil {
			computed.retry = true
		}
		if next != row.check.Standing || !sameOptionalText(row.head, row.standingHead) {
			changes = append(changes, change{row, next})
		}
	}
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		var published []model.Event
		ctx = context.WithValue(ctx, engineCommitEventsKey{}, &published)
		for _, move := range changes {
			r, e := move.row, move.row.check
			changed, err := tx.Exec(ctx, `update work_report_evidence e set standing=$2,standing_head=$6
				where evidence_id=$1 and not revoked and standing=$3 and run_epoch=$4 and mode_epoch=$5
				and standing_head is not distinct from $8::text
				and array[$6::text,$7::text] = coalesce((select array[h.head_sha,h.base_ref]
					from pull_request_heads h where lower(h.repo)=e.repo and h.number=e.number
					and h.read_via is null and h.state in ('open','merged') and exists (
						select 1 from work_pr_implementation_tasks b where b.source_issue=$9
						and b.task_id=e.task_id and b.repo=e.repo and b.number=e.number)
					order by (h.repo=e.repo) desc,h.repo limit 1),array[null::text,null::text])`,
				e.EvidenceID, move.next, e.Standing, issue.RunEpoch, issue.ModeEpoch, r.head, r.base, r.standingHead, r.sourceIssue)
			if err != nil {
				return nil, err
			}
			if changed.RowsAffected() == 0 {
				continue
			}
			if err := oweIndependentDeliveryOwners(ctx, tx, issue.Key, r.sourceIssue, e.TaskID); err != nil {
				return nil, err
			}
			if r.gateOnly || move.next == e.Standing {
				continue
			}
			architect, engine := evidenceStandingEnvelopes(issue, "check_result", e.EvidenceID, move.next, e.TaskID, e.WorkRound, e.Repo, e.Commit, e.ReceiptRevision, new(true))
			fact := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventEvidenceStandingChanged, model.CheckStatesActor, nil), architect, engine)
			stored, err := c.events.Append(ctx, tx, fact)
			if err != nil {
				return nil, err
			}
			published = append(published, stored)
		}
		err := c.standing.s.recomputeIndependentPass(ctx, tx, issue, model.CheckStatesActor)
		return published, err
	}, nil
}

func sameOptionalText(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
