package deliverystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowPullsRead = store.NewStatement("delivery.windowPullsRead", `
	with window_ci_candidates as materialized (
		select c.repo, c.number, c.head_sha, c.settlement, c.unread, mode.serving as event_source
		from pull_request_window_checks c cross join ci_lane_serving mode
		where not mode.serving and c.repo = $1 and exists (
			select from pull_request_heads h where lower(h.repo) = lower($1) and h.state = 'open'
				and h.number = c.number and h.head_sha = c.head_sha)
		union all
		select c.repo, c.number, c.head_sha, c.settlement, c.unread, mode.serving as event_source
		from pull_request_event_window_checks c cross join ci_lane_serving mode
		where mode.serving and c.repo = $1 and exists (
			select from pull_request_heads h where lower(h.repo) = lower($1) and h.state = 'open'
				and h.number = c.number and h.head_sha = c.head_sha)
	), window_ci_checks as materialized (
		select c.repo, c.number, c.head_sha, c.settlement, c.unread
		from window_ci_candidates c
		where case when c.event_source then ci_window_evidence_current(c.repo, c.head_sha, c.settlement) else true end
	)
	select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.state, h.issue_key, h.attribution_source, h.title, h.url,
		h.checked_at, exists (select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number),
		f.head_sha, f.draft, coalesce(f.queued, false), coalesce(f.queue_head, ''),
		f.queue_request is not null or coalesce(f.queued and f.queue_head <> h.head_sha, false),
		coalesce(f.queued and f.queue_head = h.head_sha and f.queue_request is null and $2 = any(f.unread)
			and (h.base_ref = w.default_branch or (f.stack_head = h.head_sha and f.stack_base = h.base_ref
				and f.stack_number is not null and f.stack_base_ref = w.default_branch)), false),
		coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.unread_causes, f.cross_repository,
		coalesce(f.closed_head = f.head_sha, false),
		case when f.conflicting_head = h.head_sha and f.conflicting_base_ref = h.base_ref then $3::text
			when f.mergeable_head = h.head_sha and f.mergeable_base_ref = h.base_ref then $4::text else $5::text end, f.mergeable_read_at,
		c.head_sha, c.settlement, coalesce(c.unread, true), mode.serving,
		case when $6 and h.issue_key is null then merge_bot_linked_issue(h.url) end,
		case when $7 then merge_bot_claimed_issue(h) end,
		$7 and exists (select from merge_bot_pull_request_claims k where k.repo = h.repo and k.number = h.number and k.body_issue_key <> ''),
		f.approval_check_head, f.approval_check_name, f.approval_check_run_id, f.approval_check_app_id,
		f.approval_check_conclusion, f.approval_check_completed_at, coalesce(f.approval_check_answered, 0),
		case when f.review_decision_head = h.head_sha then coalesce(f.review_decision, '') else '' end, f.labels,
		case when f.github_readiness->>'head' = h.head_sha and f.github_readiness->>'base_ref' = h.base_ref then
			case when w.default_branch = h.base_ref and f.github_readiness->>'base' is distinct from w.base_sha
				then f.github_readiness || jsonb_build_object('conflict', 'UNKNOWN', 'merge_checks', null) else f.github_readiness end end
	from pull_request_heads h
	left join pull_request_window_facts f on f.repo = $1 and f.number = h.number
	left join merge_window_repositories w on w.repo = f.repo
	cross join ci_lane_serving mode
	left join window_ci_checks c on c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha
	where lower(h.repo) = lower($1) and h.state = 'open' order by h.number`, store.Read)

// ReadWindowPullRequests reads every open pull request of repo with its window facts, serving CI
// settlement, and optional linked or claimed issue keys in one query.
// Read-time staleness rules: Mergeable falls back to unknown unless the stored conflict or
// affirmative answer matches the current head and base; ReviewDecision clears unless read at the
// current head; GitHubReadiness is omitted unless head and base ref match, and downgrades conflict
// and merge checks when the default branch's base_sha has moved.
// Raw CI candidates are materialized before freshness checks so malformed historical or
// unselected payloads cannot fail a current head's read. A second materialization keeps the
// selected projection and its freshness checks from being produced again during outer rescans.
func ReadWindowPullRequests(ctx context.Context, db any, repo string, linked, claims bool) ([]deliverydata.WindowPullRequestRow, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowPullsRead, repo, mergewindow.UnreadQueue, mergewindow.MergeableConflicting, mergewindow.MergeableYes, mergewindow.MergeableUnknown, linked, claims)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowPullRequestRow, error) {
		var r deliverydata.WindowPullRequestRow
		var f deliverydata.WindowFacts
		p := &r.Pull
		var checkHead, checkName, checkConclusion *string
		var checkRun, checkApp *int64
		var checkCompleted, mergeableReadAt *time.Time
		err := row.Scan(&p.Head.Repo, &p.Head.Number, &p.Head.HeadSHA, &p.Head.HeadRef, &p.Head.BaseRef, &p.Head.State,
			&p.Head.IssueKey, &p.Head.AttributionSource, &p.Head.Title, &p.Head.URL, &p.Head.CheckedAt, &p.LinkReadOwed,
			&r.FactsHead, &f.Draft, &f.Queued, &f.QueueHead, &r.QueueWaits, &f.QueueStay,
			&f.StackHead, &f.StackBase, &f.StackNumber, &f.StackBaseRef, &f.Unread, &r.Causes, &p.Cross, &p.ClosedRead,
			&f.Mergeable, &mergeableReadAt, &r.ChecksHead, &r.Settlement, &r.ChecksUnread, &f.EventCIEvidence,
			&p.LinkedFrom, &p.ClaimIssue, &p.ClaimDeclared, &checkHead, &checkName, &checkRun, &checkApp, &checkConclusion,
			&checkCompleted, &f.ApprovalCheckAnswered, &f.ReviewDecision, &f.Labels, &f.GitHubReadiness)
		if err != nil {
			return r, err
		}
		if r.FactsHead == nil {
			return r, nil
		}
		f.HeadSHA = *r.FactsHead
		if mergeableReadAt != nil {
			f.MergeableReadAt = *mergeableReadAt
		}
		if checkHead != nil && checkName != nil {
			f.ApprovalCheck = &deliverydata.WindowApprovalCheckRead{Head: *checkHead, Name: *checkName}
			if checkRun != nil && checkApp != nil {
				run := &mergewindow.ApprovalCheckRun{Head: *checkHead, AppID: *checkApp, ID: *checkRun}
				if checkConclusion != nil && checkCompleted != nil {
					run.Conclusion, run.CompletedAt = *checkConclusion, *checkCompleted
				}
				f.ApprovalCheck.Run = run
			}
		}
		p.Facts = &f
		return r, nil
	})
}
