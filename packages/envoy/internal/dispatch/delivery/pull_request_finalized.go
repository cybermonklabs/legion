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

type PullRequestFinalizedEventPayload struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

const finalizedRowsQuery = `
	select h.repo, h.number, h.issue_key, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, coalesce(h.base_ref, ''),
		judged.protected
	from pull_request_heads h
	` + store.PullRequestDefaultBranchJoins + `
	cross join lateral (select ` + store.ProtectedPullRequestMerge + ` as protected) judged
	left join lateral (
		select e.payload->>'protected' as protected
		from events e
		where e.issue_key = h.issue_key and e.type = '` + FinalizedEventType + `'
			and lower(e.payload->>'repository') = lower(h.repo) and e.payload->>'number' = h.number::text
			and e.payload->>'state' = h.state
		order by e.seq desc limit 1
	) previous on true
	where h.attribution_complete and h.issue_key is not null and h.state in ('merged', 'closed')
		and not exists (
			select 1 where previous.protected = judged.protected::text)`

const finalizedOrder = ` order by h.repo collate "C", h.number`

const finalizedWrittenHeads = finalizedRowsQuery + `
	and (h.repo, h.number) in (select * from unnest($1::text[], $2::int[]))` + finalizedOrder

const finalizedCorrections = `
	select distinct on (lower(repo), number, issue_key, state) *
	from (` + finalizedRowsQuery + `
		and lower(h.repo) = lower($1) and previous.protected is not null) corrections
	order by lower(repo), number, issue_key, state, repo collate "C"`

func finalizedEvents(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) ([]model.Event, error) {
	return readFinalizedEvents(ctx, tx, finalizedWrittenHeads, repos, numbers)
}

func readFinalizedEvents(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]model.Event, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the finalized pull requests owed an event: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var payload PullRequestFinalizedEventPayload
		var issue string
		if err := row.Scan(&payload.Repository, &payload.Number, &issue, &payload.Head, &payload.Merge, &payload.State,
			&payload.Base, &payload.Protected); err != nil {
			return model.Event{}, fmt.Errorf("read the finalized pull requests owed an event: %w", err)
		}
		return model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: payload}, nil
	})
}

func joinedFinalizationBlockers(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]string, error) {
	type finalizedOccurrence struct {
		Issue string `json:"issue"`
		PullRequestFinalizedEventPayload
	}
	var merges []finalizedOccurrence
	for _, event := range finalized {
		pull := event.Payload.(PullRequestFinalizedEventPayload)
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

const landedThrough = `
	with recursive landed as (
		select bound.repo, bound.number, coalesce(nullif(bound.base, ''), h.base_ref) as base_ref,
			coalesce(nullif(bound.head, ''), h.head_sha) as head_sha, null::text as issue_key, 0 as depth
		from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[]) as bound(repo, number, state, base, head)
		left join pull_request_heads h on lower(h.repo) = lower(bound.repo) and h.number = bound.number
		where coalesce(nullif(bound.state, ''), h.state) = 'merged' and not exists (
			select from workflow_task_pull_requests task where task.repo = bound.repo and task.number = bound.number)
		union
		select h.repo, h.number, h.base_ref, h.head_sha, h.issue_key, landed.depth + 1
		from landed
		join pull_request_heads h on lower(h.repo) = lower(landed.repo) and h.number <> landed.number
			and h.state = 'merged' and h.base_ref = landed.base_ref and h.merge_commit_sha = landed.head_sha
		where landed.depth < 8 and landed.head_sha <> ''
	)
	select distinct issue_key from landed where issue_key is not null order by issue_key`

// IssuesLandedThrough reads the issues whose pull requests merged into one of pulls, for a write that locks whom it
// tells before it credits pulls to its issue. It leaves out a pull request that a task holds already. A pull request
// that no read has stored yet carries its state, base and head itself.
func IssuesLandedThrough(ctx context.Context, tx pgx.Tx, pulls []PullRequestHead) ([]string, error) {
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	states, bases, heads := make([]string, len(pulls)), make([]string, len(pulls)), make([]string, len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i], states[i], bases[i], heads[i] = pull.Repo, pull.Number, pull.State, pull.BaseRef, pull.HeadSHA
	}
	rows, err := tx.Query(ctx, landedThrough, repos, numbers, states, bases, heads)
	if err != nil {
		return nil, fmt.Errorf("read the issues that landed through %v %v: %w", repos, numbers, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func finalizedWithEligibilityNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]model.Event, []string, error) {
	joined, err := joinedFinalizationBlockers(ctx, tx, finalized)
	if err != nil {
		return nil, nil, fmt.Errorf("read blockers delivered by the finalized pull requests: %w", err)
	}
	blockers := append([]string(nil), joined...)
	for _, event := range finalized {
		if event.Payload.(PullRequestFinalizedEventPayload).Protected {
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
	finalized, joined, err := finalizedWithEligibilityNotices(ctx, tx, finalized)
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
