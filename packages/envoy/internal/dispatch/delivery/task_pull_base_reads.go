package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const taskPullBaseOwed = `pull_request_heads.state = 'merged' and pull_request_heads.base_ref = ''
	and pull_request_heads.checked_at is not null and pull_request_heads.merge_commit_sha <> ''
	and pull_request_heads.attribution_source = 'task_binding' and pull_request_heads.attribution_complete
	and pull_request_heads.pull_repository_id > 0 and pull_request_heads.pull_request_id > 0
	and exists (
		select from workflow_task_pull_requests b
		where b.number = pull_request_heads.number
		  and b.issue_key = pull_request_heads.issue_key
		  and b.original_repository_id = pull_request_heads.pull_repository_id
		  and b.original_pull_request_id = pull_request_heads.pull_request_id)
	and pull_request_heads.repo = (
		select p.repo from pull_request_heads p
		where p.number = pull_request_heads.number and p.state = 'merged'
		  and p.pull_repository_id = pull_request_heads.pull_repository_id
		  and p.pull_request_id = pull_request_heads.pull_request_id
		  and p.attribution_source = 'task_binding'
		  and p.issue_key = pull_request_heads.issue_key and p.attribution_complete
		order by p.event_at desc nulls last, p.checked_at desc nulls last,
		         (p.base_ref <> '') desc, p.repo collate "C" limit 1)`

const reserveTaskPullBaseRead = `
	update pull_request_heads set task_base_refresh_after = $4
	where repo = $1 and number = $2 and (read_via is not null) = $5
	  and (task_base_refresh_after is null or task_base_refresh_after <= $3)
	  and attribution_rule >= $6
	  and (not $5 or read_inputs_digest is distinct from '' or checked_at <= $7)
	  and ` + taskPullBaseOwed + `
	returning issue_key, head_sha, merge_commit_sha, coalesce(read_via, ''),
	          pull_repository_id, pull_request_id, task_base_refresh_after,
	          checked_at, event_at, attribution_rule, unread_marks, held_repository_id`

const lockReservedTaskPullBase = `
	select true from pull_request_heads
	where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4
	  and merge_commit_sha = $5 and coalesce(read_via, '') = $6
	  and pull_repository_id = $7 and pull_request_id = $8 and task_base_refresh_after = $9
	  and checked_at = $10 and event_at is not distinct from $11 and attribution_rule = $12
	  and unread_marks = $13 and held_repository_id is not distinct from $14
	  and ` + taskPullBaseOwed + `
	for no key update of pull_request_heads`

type taskPullBaseRead struct {
	issue, head, merge, readVia string
	repositoryID, pullID        int64
	next, checkedAt             time.Time
	eventAt                     *time.Time
	attributionRule             int
	unreadMarks                 int64
	heldRepositoryID            *int64
}

func (r *Reconcile) readTaskPullBase(ctx context.Context, row PullRequestHead, now time.Time, period time.Duration, parent bool) (headRefresh, error) {
	read, err := r.reserveTaskPullBase(ctx, row, now, period, parent)
	if err != nil || read == nil {
		return headRefresh{}, err
	}
	return r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil,
		row.Repo, row.Number, now, headReadMode{ownPullRequest: true, taskBase: read})
}

func (r *Reconcile) reserveTaskPullBase(ctx context.Context, row PullRequestHead, now time.Time, period time.Duration, parent bool) (*taskPullBaseRead, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var read taskPullBaseRead
	err = tx.QueryRow(ctx, reserveTaskPullBaseRead, row.Repo, row.Number, now, now.Add(period), parent, AttributionRuleVersion, now.Add(-period)).Scan(
		&read.issue, &read.head, &read.merge, &read.readVia, &read.repositoryID, &read.pullID, &read.next,
		&read.checkedAt, &read.eventAt, &read.attributionRule, &read.unreadMarks, &read.heldRepositoryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reserve the base read of %s#%d: %w", row.Repo, row.Number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &read, nil
}

func (read *taskPullBaseRead) matches(head PullRequestHead) bool {
	return head.PullRepositoryID == read.repositoryID && head.PullRequestID == read.pullID &&
		head.State == "merged" && head.HeadSHA == read.head && head.MergeCommitSHA == read.merge &&
		head.attributionCheck != nil && head.attributionCheck.readVia == read.readVia &&
		(read.eventAt == nil || (head.EventAt != nil && !head.EventAt.Before(*read.eventAt)))
}

func (read *taskPullBaseRead) lock(ctx context.Context, tx pgx.Tx, repo string, number int) (bool, error) {
	locked, err := store.LockRows(ctx, tx, lockReservedTaskPullBase,
		repo, number, read.issue, read.head, read.merge, read.readVia, read.repositoryID, read.pullID, read.next,
		read.checkedAt, read.eventAt, read.attributionRule, read.unreadMarks, read.heldRepositoryID)
	return locked.RowsAffected() == 1, err
}

func taskMergeObservedAt(ctx context.Context, head PullRequestHead) *time.Time {
	if !head.FromEvent {
		return head.CheckedAt
	}
	if at := receivedAt(ctx); !at.IsZero() {
		return &at
	}
	return nil
}

func olderSettledTaskMergeObservation(ctx context.Context, tx pgx.Tx, head PullRequestHead) (bool, error) {
	if head.State != "merged" || head.MergeCommitSHA == "" ||
		head.PullRepositoryID <= 0 || head.PullRequestID <= 0 {
		return false, nil
	}
	formerRoute := ""
	if head.BaseRef == "" {
		if head.FromEvent || head.Before != "" || head.Reopened || head.attributionCheck == nil ||
			head.attributionCheck.readVia == "" || head.AttributionSource != string(sourceTaskBinding) ||
			!head.AttributionComplete || head.IssueKey == nil {
			return false, nil
		}
		formerRoute = head.attributionCheck.readVia
	}
	var stale bool
	err := tx.QueryRow(ctx, `
		select exists (
			select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'merged' and h.base_ref <> ''
				and h.attribution_source = 'task_binding' and h.task_base_route_event_at is not null
				and h.head_sha = $3 and h.merge_commit_sha = $4
				and h.pull_repository_id = $5 and h.pull_request_id = $6
				and ($10::text = '' or (h.issue_key = $11::text and coalesce(h.read_via, '') <> $10
					and exists (select from workflow_task_pull_requests b
						where b.number = h.number and b.issue_key = h.issue_key
							and b.original_repository_id = h.pull_repository_id and b.original_pull_request_id = h.pull_request_id)))
				and not coalesce(($8::timestamptz,
					case when $7::boolean then coalesce($9::timestamptz, clock_timestamp()) else $9::timestamptz end)
					> (h.task_base_route_event_at, h.task_base_route_read_at), false)
		)`, head.Repo, head.Number, head.HeadSHA, head.MergeCommitSHA, head.PullRepositoryID, head.PullRequestID,
		head.FromEvent, head.EventAt, taskMergeObservedAt(ctx, head), formerRoute, head.IssueKey).Scan(&stale)
	if err != nil {
		return false, err
	}
	return stale, nil
}

const acknowledgeSettledTaskMergeReplay = `
	with exact as materialized (
		select h.repo, h.number, h.read_via, h.held_repository_id, h.unread_marks,
			($8::boolean and (h.task_base_route_event_at is null
			 or ($4::timestamptz, coalesce($10::timestamptz, clock_timestamp())) > (h.task_base_route_event_at, h.task_base_route_read_at))) as direct,
			(h.task_base_route_event_at is null
			 or ($4::timestamptz, $10::timestamptz) > (h.task_base_route_event_at, h.task_base_route_read_at)) as fresh_route,
			(h.checked_at is null or h.attribution_rule < $12::integer) as needs_stamp
		from pull_request_heads h
		where h.repo = $1 and h.number = $2 and h.state = 'merged' and h.base_ref <> ''
			and h.head_sha = $3 and h.event_at <= $4::timestamptz and h.merge_commit_sha = $5
			and h.pull_repository_id = $6 and h.pull_request_id = $7
			and h.attribution_source = 'task_binding'
			and exists (
				select from workflow_task_pull_requests b
				where b.number = h.number and b.issue_key = h.issue_key
					and b.original_repository_id = h.pull_repository_id and b.original_pull_request_id = h.pull_request_id)
	), settled as (
		select e.*,
			(not $8::boolean and $9::boolean and $10::timestamptz is not null
			 and e.unread_marks <= $15
			 and ((coalesce(e.read_via, '') = $11::text
			           and (e.held_repository_id is null or e.held_repository_id = $14::bigint))
			      or (nullif($13::text, '') = $11::text and e.fresh_route
			          and (e.read_via is null or e.held_repository_id = $14::bigint)))) as accepted
		from exact e
	), routed as (
		select s.repo, s.number, s.accepted, s.accepted and s.needs_stamp as stamp,
			s.direct,
			(s.direct or (s.accepted and s.fresh_route)) as observes_route,
			case when s.direct then null
				when s.accepted then coalesce(nullif($13::text, ''), s.read_via) else s.read_via end as read_via,
			case when s.direct or s.accepted then case when $14::bigint > 0 then $14::bigint end
				else s.held_repository_id end as held_repository_id
		from settled s
	), updated as (
		update pull_request_heads h
		set checked_at = case when r.stamp then greatest(h.checked_at, $10::timestamptz) else h.checked_at end,
			facts_at = case when r.stamp then greatest(h.facts_at, $10::timestamptz) else h.facts_at end,
			attribution_rule = case when r.stamp then $12::integer else h.attribution_rule end,
			attribution_complete = h.attribution_complete or r.accepted,
			read_via = r.read_via, held_repository_id = r.held_repository_id,
			task_base_route_event_at = case when r.observes_route then $4 else h.task_base_route_event_at end,
			task_base_route_read_at = case when r.observes_route then coalesce($10::timestamptz, clock_timestamp())
				else h.task_base_route_read_at end
		from routed r
		where h.repo = r.repo and h.number = r.number
			and (r.stamp or r.observes_route or (r.accepted and not h.attribution_complete)
				or (h.read_via, h.held_repository_id) is distinct from (r.read_via, r.held_repository_id))
		returning 1
	)
	select exists (select from settled), exists (select from updated)`

func replaySettledTaskMerge(ctx context.Context, tx pgx.Tx, head PullRequestHead, left *string, overtaken bool) (settled, applied bool, err error) {
	if head.State != "merged" || head.BaseRef != "" || head.MergeCommitSHA == "" || head.EventAt == nil ||
		head.PullRepositoryID <= 0 || head.PullRequestID <= 0 || head.Before != "" || head.Reopened {
		return false, false, nil
	}
	check := head.attributionCheck
	if check != nil && !overtaken && (head.keptForID || head.owesRead ||
		(head.AttributionComplete && (!sameText(head.IssueKey, left) || head.AttributionSource != string(sourceTaskBinding)))) {
		return false, false, nil
	}
	accepted := check != nil && !overtaken && head.AttributionComplete &&
		head.AttributionSource == string(sourceTaskBinding) && sameText(head.IssueKey, left)
	readVia := head.ReadVia
	if accepted && readVia == "" {
		readVia = check.readVia
	}
	err = tx.QueryRow(ctx, acknowledgeSettledTaskMergeReplay, head.Repo, head.Number, head.HeadSHA, head.EventAt,
		head.MergeCommitSHA, head.PullRepositoryID, head.PullRequestID, head.FromEvent, accepted, taskMergeObservedAt(ctx, head),
		readVia, AttributionRuleVersion, head.ReadVia, head.HeldRepositoryID, head.unreadMarks).Scan(&settled, &applied)
	if err != nil {
		return false, false, err
	}
	return settled, applied, nil
}
