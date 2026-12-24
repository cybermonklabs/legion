package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

const (
	finalizedMerged         = "merged"
	finalizedClosedUnmerged = "closed_unmerged"
	finalizedLeftQueue      = "left_queue"
)

func leftTheQueue(payload map[string]string) bool {
	return payload["action"] == "dequeued" && payload["reason"] != "MERGE" && payload["reason"] != "ALREADY_MERGED"
}

func finalizedOutcome(head PullRequestHead, before string) string {
	switch {
	case head.State == "merged" && before != "merged":
		return finalizedMerged
	case head.State == "closed" && before != "closed":
		return finalizedClosedUnmerged
	case head.leftQueue && head.State == "open":
		return finalizedLeftQueue
	}
	return ""
}

func finalizePullRequest(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, outcome string) ([]model.Event, error) {
	if broker == nil {
		return nil, nil
	}
	issue, err := workrecord.ScanIssue(tx.QueryRow(ctx, `select `+workrecord.IssueColumns+`
		from pull_request_heads h join issues i on i.key = h.issue_key`+workrecord.IssueJoin+`
		where h.repo = $1 and h.number = $2 and s.mode = 'a2'`, head.Repo, head.Number))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	payload := engineevent.PullRequestFinalizedPayload{
		RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch,
		Repo: head.Repo, Number: int64(head.Number), Outcome: outcome, BaseRef: head.BaseRef,
	}
	commit := head.HeadSHA
	if outcome == finalizedMerged && head.MergeCommitSHA != "" {
		payload.MergedCommit, commit = &head.MergeCommitSHA, head.MergeCommitSHA
	}
	if err := tx.QueryRow(ctx, `select
			exists (select 1 from repository_protected_bases where repo = lower($1) and base_ref = $2),
			exists (select 1 from work_delivery_sets s, jsonb_array_elements(s.pull_requests) pr
				where s.issue_key = $3 and lower(pr->>'repo') = lower($1) and (pr->>'number')::int = $4)`,
		head.Repo, head.BaseRef, issue.Key, head.Number).Scan(&payload.ProtectedBase, &payload.InDeliverySet); err != nil {
		return nil, err
	}
	source := fmt.Sprintf("%s#%d:%s:%s", head.Repo, head.Number, outcome, commit)
	if outcome == finalizedLeftQueue {
		source = fmt.Sprintf("%s:%d", source, receivedAt(ctx).UnixMilli())
	}
	id, opened, err := workrecord.OpenObligation(ctx, tx, broker, issue, workrecord.ObligationPullRequestFinalized, workrecord.SourcePullRequest, source)
	if err != nil || opened == nil {
		return nil, err
	}
	payload.ObligationID = &id
	event, err := workrecord.AppendEvent(ctx, tx, broker, issue, workrecord.Actor, engineevent.EventPullRequestFinalized, payload)
	if err != nil {
		return nil, err
	}
	return []model.Event{*opened, event}, nil
}
