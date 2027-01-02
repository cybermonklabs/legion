package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const FinalizedEventType = "pull_request.finalized"

var FinalizedEventActor = model.Actor{Kind: "system", ID: "pull-request-finalized"}

const creditedFinishedPullRequest = `h.attribution_complete and h.issue_key is not null and h.state in ('merged', 'closed')`

var finalizedRowsQuery = `
	select h.repo, h.number, h.issue_key, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, coalesce(h.base_ref, ''),
		judged.protected
	from pull_request_heads h
	` + store.PullRequestDefaultBranchJoins + `
	cross join lateral (select ` + store.ProtectedPullRequestMerge + ` as protected) judged
	left join lateral (
		select e.payload->>'protected' as protected, e.payload
		from events e
		where e.issue_key = h.issue_key and e.type = '` + FinalizedEventType + `'
			and lower(e.payload->>'repository') = lower(h.repo) and e.payload->>'number' = h.number::text
			and e.payload->>'state' = h.state
		order by e.seq desc limit 1
	) previous on true
	where ` + creditedFinishedPullRequest + `
		and not exists (
			select 1 where previous.protected = judged.protected::text
				and (not judged.protected or previous.payload @> jsonb_build_object(
					'head', h.head_sha, 'merge', h.merge_commit_sha, 'base', h.base_ref)))`

const finalizedOrder = ` order by h.repo collate "C", h.number`

var finalizedWrittenHeads = finalizedRowsQuery + `
	and (h.repo, h.number) in (select * from unnest($1::text[], $2::int[]))` + finalizedOrder

var finalizedCorrections = finalizedRowsQuery + `
		and lower(h.repo) = lower($1) and h.number > $2 and h.number <= $3 and previous.protected is not null
	order by h.number`

func finalizedEvents(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) ([]model.Event, error) {
	return readFinalizedEvents(ctx, tx, finalizedWrittenHeads, repos, numbers)
}

func readFinalizedEvents(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]model.Event, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the finalized pull requests owed an event: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var payload model.PullRequestFinalizedEventPayload
		var issue string
		if err := row.Scan(&payload.Repository, &payload.Number, &issue, &payload.Head, &payload.Merge, &payload.State,
			&payload.Base, &payload.Protected); err != nil {
			return model.Event{}, fmt.Errorf("read the finalized pull requests owed an event: %w", err)
		}
		return model.PullRequestFinalized.New(model.Event{IssueKey: &issue}, FinalizedEventActor, payload), nil
	})
}

func joinedFinalizationBlockers(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]string, error) {
	type finalizedOccurrence struct {
		Issue string `json:"issue"`
		model.PullRequestFinalizedEventPayload
	}
	var merges []finalizedOccurrence
	for _, event := range finalized {
		pull, err := model.PullRequestFinalized.Payload(event)
		if err != nil {
			return nil, err
		}
		if pull.State == "merged" && pull.Merge != "" {
			merges = append(merges, finalizedOccurrence{Issue: *event.IssueKey, PullRequestFinalizedEventPayload: pull})
		}
	}
	if len(merges) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		select distinct h.issue_key
		from jsonb_to_recordset($1::jsonb) as changed(issue text, repository text, number int, head text, merge text, base text)
		join pull_request_heads h on lower(h.repo) = lower(changed.repository) and h.base_ref = changed.base
		`+store.AttributedPullRequestMergeTargetJoin+`
		where landed.issue_key = changed.issue and landed.repo = changed.repository and landed.number = changed.number
		  and h.issue_key <> landed.issue_key
		  and landed.head_sha = changed.head and landed.merge_commit_sha = changed.merge
		  and exists (select from issue_links l where l.kind = 'blocked_by' and l.target_key = h.issue_key)
		order by h.issue_key`, merges)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Ordering a joiner's base can complete a delivery whose protected evidence already exists.
func joinedBaseOrderBlockers(ctx context.Context, tx pgx.Tx, repo string, number int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		select distinct h.issue_key
		from pull_request_heads changed
		join pull_request_heads h on lower(h.repo) = lower(changed.repo) and h.base_ref = changed.base_ref
			and h.pull_repository_id = changed.pull_repository_id
		`+store.AttributedPullRequestMergeTargetJoinThrough("changed.repo", "changed.number")+`
		where changed.repo = $1 and changed.number = $2 and changed.state = 'merged' and not changed.base_sha_unordered
		  and exists (select from issue_links l where l.kind = 'blocked_by' and l.target_key = h.issue_key)
		  and (select final.payload @> jsonb_build_object('head', landed.head_sha, 'merge', landed.merge_commit_sha,
		                   'base', landed.base_ref, 'protected', true)
		       from events final
		       where final.issue_key = landed.issue_key and final.type = '`+FinalizedEventType+`'
		         and lower(final.payload->>'repository') = lower(landed.repo)
		         and final.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
		       order by final.seq desc limit 1)
		order by h.issue_key`, repo, number)
	if err != nil {
		return nil, fmt.Errorf("read blockers delivered through ordered merge %s#%d: %w", repo, number, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func finalizedWithEligibilityNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event, newlyOrdered []string) ([]model.Event, []string, error) {
	joined, err := joinedFinalizationBlockers(ctx, tx, finalized)
	if err != nil {
		return nil, nil, fmt.Errorf("read blockers delivered by the finalized pull requests: %w", err)
	}
	joined = append(joined, newlyOrdered...)
	blockers := append([]string(nil), joined...)
	for _, event := range finalized {
		pull, err := model.PullRequestFinalized.Payload(event)
		if err != nil {
			return nil, nil, err
		}
		if pull.Protected {
			blockers = append(blockers, *event.IssueKey)
		}
	}
	notices, err := events.IssueEligibilityNotices(ctx, tx, blockers, FinalizedEventActor)
	if err != nil {
		return nil, nil, err
	}
	return append(finalized, notices...), joined, nil
}

func queueJoinedDeliveryRankWakes(batch *store.WriteBatch, joined []string) {
	if len(joined) != 0 {
		batch.Queue("stage the joined delivery rank wakes", `
			insert into delivery_rank_order_wakes (project_key)
			select delivery_rank_order_projects($1::text[]) where issue_planned_blocker_delivery_enabled()
			on conflict do nothing`, joined)
	}
}

func appendStoredFinalized(ctx context.Context, tx pgx.Tx, broker *events.Broker, judged []storedJudgement) ([]model.Event, error) {
	if broker == nil {
		return nil, nil
	}
	var repos []string
	var numbers []int
	for _, j := range judged {
		if j.write == writeMoveHead {
			repos, numbers = append(repos, j.head.repo), append(numbers, j.number)
		}
	}
	if len(repos) == 0 {
		return nil, nil
	}
	return appendFinalizedEvents(ctx, tx, broker, finalizedWrittenHeads, repos, numbers)
}

func appendFinalizedEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, query string, args ...any) ([]model.Event, error) {
	finalized, err := readFinalizedEvents(ctx, tx, query, args...)
	if err != nil || len(finalized) == 0 {
		return nil, err
	}
	finalized, joined, err := finalizedWithEligibilityNotices(ctx, tx, finalized, nil)
	if err != nil {
		return nil, err
	}
	if err := broker.LockOwners(ctx, tx, finalized...); err != nil {
		return nil, fmt.Errorf("lock the owners of finalized pull requests: %w", err)
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range finalized {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { finalized[i] = written }); err != nil {
				return fmt.Errorf("record a finalized pull request: %w", err)
			}
		}
		queueJoinedDeliveryRankWakes(batch, joined)
		return nil
	}); err != nil {
		return nil, err
	}
	return finalized, nil
}
