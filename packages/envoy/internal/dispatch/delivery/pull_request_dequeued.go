package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pullRequestDequeue(ctx context.Context, payload map[string]string) *string {
	if deliveryIDOf(ctx) == "" || payload["action"] != "dequeued" || payload["reason"] == "MERGE" || payload["merged"] == "true" {
		return nil
	}
	return new(payload["reason"])
}

func dequeuedPullEvent(ctx context.Context, tx pgx.Tx, head PullRequestHead) ([]model.Event, error) {
	issue, err := authorizedDequeuedIssue(ctx, tx, head)
	if err != nil || issue == "" {
		return nil, err
	}
	return []model.Event{{
		IssueKey: &issue,
		Type:     report.PullRequestDequeuedEvent,
		Actor:    model.Actor{Kind: "system", ID: report.PullRequestDequeuedActor},
		Payload:  report.PullRequestDequeued{Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Reason: *head.dequeue},
	}}, nil
}

func authorizedDequeuedIssue(ctx context.Context, q store.Queryer, head PullRequestHead) (string, error) {
	if head.dequeue == nil || head.State != "open" || !commitid.Valid(head.HeadSHA) || commitid.Zero(head.HeadSHA) ||
		head.PullRepositoryID <= 0 || head.PullRequestID <= 0 {
		return "", nil
	}
	var issue string
	err := q.QueryRow(ctx, `
		select owner.issue_key
		from pull_request_heads h
		left join workflow_task_pull_requests b on b.repo = lower(h.repo) and b.number = h.number
		cross join lateral (select coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end) as issue_key) owner
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $3
		  and h.pull_repository_id = $4 and h.pull_request_id = $5 and owner.issue_key is not null
		  and (greatest(h.closed_at, h.opened_at) is null or $6::timestamptz > greatest(h.closed_at, h.opened_at))
		  and not exists (
		    select 1 from merge_window_events e
		    where lower(e.repo) = lower(h.repo) and e.number = h.number and e.head = h.head_sha
		      and e.source = 'github' and e.kind in ('added_to_merge_queue', 'removed_from_merge_queue')
		      and e.event_at > $6::timestamptz)
		order by h.repo limit 1`,
		head.Repo, head.Number, head.HeadSHA, head.PullRepositoryID, head.PullRequestID, head.EventAt).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the issue owed the dequeue of %s#%d: %w", head.Repo, head.Number, err)
	}
	held, _, err := RepositoryIDHeld(ctx, q, issue, head.PullRepositoryID)
	if err != nil || !held {
		return "", err
	}
	return issue, nil
}
