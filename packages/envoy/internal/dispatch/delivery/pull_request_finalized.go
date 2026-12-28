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

func finalizedWithEligibilityNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]model.Event, error) {
	var blockers []string
	for _, event := range finalized {
		if event.Payload.(PullRequestFinalizedEventPayload).Protected {
			blockers = append(blockers, *event.IssueKey)
		}
	}
	notices, err := events.IssueEligibilityNotices(ctx, tx, blockers, FinalizedEventActor)
	if err != nil {
		return nil, err
	}
	return append(finalized, notices...), nil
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
	finalized, err = finalizedWithEligibilityNotices(ctx, tx, finalized)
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
		return nil
	}); err != nil {
		return nil, err
	}
	return finalized, nil
}
