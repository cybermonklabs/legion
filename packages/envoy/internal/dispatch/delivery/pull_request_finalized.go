package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const FinalizedEventType = "pull_request.finalized"

var FinalizedEventActor = model.Actor{Kind: "system", ID: "pull-request-finalized"}

const creditedFinishedPullRequest = `h.attribution_complete and h.issue_key is not null and h.state in ('merged', 'closed')`

const finalizedColumns = `
	select h.repo, h.number, h.issue_key, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, coalesce(h.base_ref, ''),
		judged.protected
`

var finalizedConditions = `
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
	where ` + creditedFinishedPullRequest + `
		and not exists (
			select 1 where previous.protected = judged.protected::text)`

var finalizedRowsQuery = finalizedColumns + ` from pull_request_heads h ` + finalizedConditions

var predictedFinalizedHead = finalizedColumns + `
	from (values ($1::text, $2::integer, $3::text, $4::text, $5::text, $6::text, $7::text, $8::boolean, $9::bigint))
		h(repo, number, issue_key, head_sha, merge_commit_sha, state, base_ref, attribution_complete, pull_repository_id)
	` + finalizedConditions

type finalizationOwnersChanged struct{ owners []store.Owner }

func (e *finalizationOwnersChanged) Error() string {
	return "the finalized pull request's event owners changed while its write waited"
}

// FinalizationOwnersChanged reports whether a write needs owners that its caller did not lock before its rows.
func FinalizationOwnersChanged(err error) bool {
	var changed *finalizationOwnersChanged
	return errors.As(err, &changed)
}

const finalizationOwnerAttempts = 3

func retryFinalizationOwners(ctx context.Context, write func([]store.Owner) error) error {
	var ahead []store.Owner
	for range finalizationOwnerAttempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := write(ahead)
		var changed *finalizationOwnersChanged
		if !errors.As(err, &changed) {
			return err
		}
		for _, owner := range changed.owners {
			if !slices.Contains(ahead, owner) {
				ahead = append(ahead, owner)
			}
		}
	}
	return fmt.Errorf("finalized event owners changed at each of %d attempts", finalizationOwnerAttempts)
}

func finalizedEventOwners(changes []model.Event) []store.Owner {
	var owners []store.Owner
	for _, event := range changes {
		if event.IssueKey != nil {
			owner := store.IssueOwner(*event.IssueKey)
			if !slices.Contains(owners, owner) {
				owners = append(owners, owner)
			}
		}
	}
	return owners
}

func requireFinalizationOwners(held []store.Owner, changes []model.Event) error {
	return requirePreparedOwners(held, finalizedEventOwners(changes))
}

func requirePreparedOwners(held, needed []store.Owner) error {
	var missing []store.Owner
	for _, owner := range needed {
		if !slices.Contains(held, owner) {
			missing = append(missing, owner)
		}
	}
	if len(missing) != 0 {
		return &finalizationOwnersChanged{owners: missing}
	}
	return nil
}

func predictedFinalizationOwners(ctx context.Context, tx pgx.Tx, head PullRequestHead, credit storedCredit) ([]store.Owner, error) {
	if head.State == "open" || credit.complete && credit.state == head.State && sameText(credit.issue, head.IssueKey) {
		return nil, nil
	}
	finalized, err := readFinalizedEvents(ctx, tx, predictedFinalizedHead,
		head.Repo, head.Number, head.IssueKey, head.HeadSHA, head.MergeCommitSHA, head.State, head.BaseRef, head.AttributionComplete, head.PullRepositoryID)
	if err != nil || len(finalized) == 0 {
		return nil, err
	}
	finalized, _, err = predictedEligibilityNotices(ctx, tx, finalized)
	return finalizedEventOwners(finalized), err
}

func predictedStoredFinalizationOwners(ctx context.Context, tx pgx.Tx, judged []storedJudgement) ([]store.Owner, error) {
	var repos []string
	var numbers []int
	var issues []*string
	for _, j := range judged {
		if j.write == writeMoveHead {
			issue, _ := j.verdict()
			repos, numbers, issues = append(repos, j.head.repo), append(numbers, j.number), append(issues, issue)
		}
	}
	if len(repos) == 0 {
		return nil, nil
	}
	finalized, err := readFinalizedEvents(ctx, tx, finalizedColumns+`
		from (select stored.repo, stored.number, given.issue_key, stored.head_sha, stored.merge_commit_sha,
				stored.state, stored.base_ref, stored.attribution_complete, stored.pull_repository_id
			from unnest($1::text[], $2::int[], $3::text[]) given(repo, number, issue_key)
			join pull_request_heads stored using (repo, number)) h `+finalizedConditions, repos, numbers, issues)
	if err != nil || len(finalized) == 0 {
		return nil, err
	}
	finalized, _, err = predictedEligibilityNotices(ctx, tx, finalized)
	return finalizedEventOwners(finalized), err
}

// TaskPullFinalizationOwners returns the owners that binding terminal heads can notify, under the stored-head authority.
// These keys are for locking only and must not be included in a request's answer or log.
func TaskPullFinalizationOwners(ctx context.Context, tx pgx.Tx, issue string, heads []PullRequestHead) ([]store.Owner, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	var owners []store.Owner
	err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		var repos []string
		var numbers []int
		for _, head := range heads {
			repos, numbers = append(repos, head.Repo), append(numbers, head.Number)
		}
		finalized, err := readFinalizedEvents(ctx, tx, finalizedColumns+`
			from (select h.repo, h.number, $3::text as issue_key, h.head_sha, h.merge_commit_sha, h.state, h.base_ref,
					true as attribution_complete, h.pull_repository_id
				from unnest($1::text[], $2::int[]) given(repo, number)
				join pull_request_heads h on lower(h.repo) = lower(given.repo) and h.number = given.number) h `+
			finalizedConditions, repos, numbers, issue)
		if err != nil {
			return err
		}
		for _, head := range heads {
			if head.HeadSHA == "" {
				continue
			}
			head.IssueKey, head.AttributionComplete = &issue, true
			predicted, err := readFinalizedEvents(ctx, tx, predictedFinalizedHead,
				head.Repo, head.Number, head.IssueKey, head.HeadSHA, head.MergeCommitSHA, head.State, head.BaseRef, true, head.PullRepositoryID)
			if err != nil {
				return err
			}
			finalized = append(finalized, predicted...)
		}
		if len(finalized) == 0 {
			return nil
		}
		finalized, _, err = predictedEligibilityNotices(ctx, tx, finalized)
		owners = finalizedEventOwners(finalized)
		return err
	})
	return owners, err
}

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

const finalizedChanges = `with changed as (select * from jsonb_to_recordset($1::jsonb)
			as c(issue text, repository text, number int, head text, merge text, base text, state text))`

const predictedHeads = `, heads as not materialized (
			select h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha, h.issue_key, h.merged_at,
				h.attribution_rule, h.pull_repository_id, h.pull_request_id, h.attribution_complete
			from pull_request_heads h
			where not exists (select from changed c where c.repository = h.repo and c.number = h.number)
			union all
			select h.repo, h.number, c.base, c.head, c.state, c.merge, c.issue, h.merged_at,
				h.attribution_rule, h.pull_repository_id, h.pull_request_id, true
			from changed c join pull_request_heads h on h.repo = c.repository and h.number = c.number)`

func joinedFinalizationBlockers(ctx context.Context, tx pgx.Tx, finalized []model.Event, predicted bool) ([]string, error) {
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
	headRows := "pull_request_heads"
	overlay := ""
	if predicted {
		headRows, overlay = "heads", predictedHeads
	}
	rows, err := tx.Query(ctx, finalizedChanges+overlay+`
		select distinct h.issue_key
		from changed
		join `+headRows+` h on lower(h.repo) = lower(changed.repository) and h.base_ref = changed.base
		`+strings.ReplaceAll(store.AttributedPullRequestMergeTargetJoin, "pull_request_heads", headRows)+`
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

func finalizedWithEligibilityNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]model.Event, []string, error) {
	return finalizationNotices(ctx, tx, finalized, false)
}

func predictedEligibilityNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event) ([]model.Event, []string, error) {
	return finalizationNotices(ctx, tx, finalized, true)
}

func finalizationNotices(ctx context.Context, tx pgx.Tx, finalized []model.Event, predicted bool) ([]model.Event, []string, error) {
	joined, err := joinedFinalizationBlockers(ctx, tx, finalized, predicted)
	if err != nil {
		return nil, nil, fmt.Errorf("read blockers delivered by the finalized pull requests: %w", err)
	}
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

func appendStoredFinalized(ctx context.Context, tx pgx.Tx, broker *events.Broker, judged []storedJudgement, heldOwners []store.Owner) ([]model.Event, error) {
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
	return appendFinalizedEvents(ctx, tx, broker, finalizedWrittenHeads, []any{repos, numbers}, heldOwners)
}

func appendFinalizedEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, query string, args []any, heldOwners ...[]store.Owner) ([]model.Event, error) {
	finalized, err := readFinalizedEvents(ctx, tx, query, args...)
	if err != nil || len(finalized) == 0 {
		return nil, err
	}
	finalized, joined, err := finalizedWithEligibilityNotices(ctx, tx, finalized)
	if err != nil {
		return nil, err
	}
	if len(heldOwners) == 0 {
		if err := broker.LockOwners(ctx, tx, finalized...); err != nil {
			return nil, fmt.Errorf("lock the owners of finalized pull requests: %w", err)
		}
	} else if err := requireFinalizationOwners(heldOwners[0], finalized); err != nil {
		return nil, err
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
