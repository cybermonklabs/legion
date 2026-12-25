package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FinalizedEventType is the event a head write appends on a pull request's issue once the pull
// request's row is attributed to that issue by a complete read (attribution_complete) and stands
// merged or closed: the write that merges or closes an attributed row, and the write that
// attributes a row already merged or closed. Each issue holds at most one such event for each
// repository, pull request and final state, so a row written again appends nothing.
const FinalizedEventType = "pull_request.finalized"

// FinalizedEventActor writes every pull_request.finalized: a system actor, since GitHub's merge or
// close of the pull request, and no person or session, decided it.
var FinalizedEventActor = model.Actor{Kind: "system", ID: "pull-request-finalized"}

// PullRequestFinalizedEventPayload is a pull_request.finalized event's payload: the fields and
// meaning of the issue workflow snapshot's pull request (workflowstore.TaskPull). Merge is the
// merge commit, "" for a pull request closed without merging. Protected is whether the pull
// request merged into its repository's default branch with a merge commit.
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
		coalesce(r.default_branch = h.base_ref, false) and h.state = 'merged' and coalesce(h.merge_commit_sha, '') <> ''
	from pull_request_heads h
	join unnest($1::text[], $2::int[]) as written(repo, number) on h.repo = written.repo and h.number = written.number
	left join merge_window_repositories r on r.repo = lower(h.repo)
	where h.attribution_complete and h.issue_key is not null and h.state in ('merged', 'closed')
		and not exists (
			select 1 from events e
			where e.issue_key = h.issue_key and e.type = $3
				and lower(e.payload->>'repository') = lower(h.repo) and e.payload->>'number' = h.number::text
				and e.payload->>'state' = h.state)
	order by h.repo collate "C", h.number`

func finalizedEvents(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) ([]model.Event, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, finalizedRowsQuery, repos, numbers, FinalizedEventType)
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
	finalized, err := finalizedEvents(ctx, tx, repos, numbers)
	if err != nil || len(finalized) == 0 {
		return nil, err
	}
	if err := broker.LockOwners(ctx, tx, finalized...); err != nil {
		return nil, fmt.Errorf("record the finalized pull requests a stored attribution reached: %w", err)
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range finalized {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { finalized[i] = written }); err != nil {
				return fmt.Errorf("record the finalized pull requests a stored attribution reached: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return finalized, nil
}
