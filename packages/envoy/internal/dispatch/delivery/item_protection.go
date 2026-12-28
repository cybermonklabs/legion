package delivery

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemUse is what Dispatch's stored links and pull-request claims say of one item to a
// caller. It names no project or issue, so a caller can be answered from it about hidden records.
type GitHubItemUse struct {
	Hidden         bool
	UnobservedKind bool
}

// PullRequestItemUse includes claim projects only for an admitted identity. TargetProjectKeys
// carries EveryProjectTarget while unread words require an every-project reader. Observed says that
// Dispatch holds a record of the pull request, and says it of an admitted one alone, so it tells no
// caller a hidden pull request from one that Dispatch never saw.
type PullRequestItemUse struct {
	GitHubItemUse
	TargetProjectKeys []string
	Observed          bool
}

// ReadPullRequestItemUses reads all identities in one statement and keeps their input order.
// q must see every project's rows in the same snapshot that established projects and everyProject.
// Hidden and unknown-kind answers contain no claim projects.
func ReadPullRequestItemUses(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool) ([]PullRequestItemUse, error) {
	return ReadPullRequestItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, HeadAnswers{})
}

// ReadPullRequestItemUsesWithAnswers classifies the exact response-only head evidence without
// storing it. q and the viewer's grants must share one snapshot; only admitted targets leave it.
func ReadPullRequestItemUsesWithAnswers(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, answers HeadAnswers) ([]PullRequestItemUse, error) {
	return readItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, answers)
}

// ReadGitHubItemUse classifies an item of repository (owner/name) against projects, the ones its
// reader sees, and everyProject, whether those projects cover every current Dispatch project.
// kind is number, commit (a whole or an abbreviated id) or branch.
//
// q must see the rows of every project: read as the reader, a hidden claim would come back as no
// claim. The answer names no project or issue, so a reader can be answered from it.
func ReadGitHubItemUse(ctx context.Context, q store.Queryer, repository, kind, id string, projects []string, everyProject, open bool) (GitHubItemUse, error) {
	repository = refs.RepoKey(repository)
	var pulls []PullRequestKey
	switch kind {
	case "number":
		number, err := strconv.ParseInt(id, 10, 64)
		if err != nil || number < 1 || number > math.MaxInt32 {
			return GitHubItemUse{}, nil
		}
		pulls = []PullRequestKey{{Repo: repository, Number: int(number)}}
	case "commit", "branch":
		query := itemCommitQuery
		if kind == "branch" {
			query = itemBranchQuery
		}
		rows, err := q.Query(ctx, query, repository, id)
		if err != nil {
			return GitHubItemUse{}, fmt.Errorf("read the pull requests a %s of %s heads: %w", kind, repository, err)
		}
		if pulls, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey]); err != nil {
			return GitHubItemUse{}, fmt.Errorf("read the pull requests a %s of %s heads: %w", kind, repository, err)
		}
	default:
		return GitHubItemUse{}, fmt.Errorf("a GitHub item has no kind %q", kind)
	}
	uses, err := readItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, HeadAnswers{})
	if err != nil {
		return GitHubItemUse{}, err
	}
	for _, item := range uses {
		if item.Hidden || kind == "number" && item.UnobservedKind {
			return item.GitHubItemUse, nil
		}
	}
	return GitHubItemUse{}, nil
}

// QueueObservedPullRequest records an observed pull request so reconciliation can read its words.
// It never overwrites an existing record, and never records an issue as permanently not a PR.
// q may be a pool or a transaction with no pull-request row locks unless it already holds P.
func QueueObservedPullRequest(ctx context.Context, q windowDB, repository string, number int) error {
	owner, name, err := refs.ParseGitHubRepo(repository)
	if err != nil {
		return err
	}
	if number < 1 || number > math.MaxInt32 {
		return fmt.Errorf("invalid pull request number %d", number)
	}
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockHeadLinkReadOf(ctx, tx, owner+"/"+name, number); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into pull_request_items (repo, number, item_claims_unread, item_words_unread)
		values ($1, $2, true, true)
		on conflict (repo, number) do nothing`, owner+"/"+name, number)
	if err != nil {
		return fmt.Errorf("queue observed pull request %s/%s#%d: %w", owner, name, number, err)
	}
	return tx.Commit(ctx)
}

// ListObservedUnreadPullRequests returns up to limit observed pull requests whose words are still
// to be read: never read whole, or read whole at another head than the present one. One that waits
// for a retry comes after every other. Without everyWord it returns only those that no head row
// is stored of, since any other head is read by its events and the pass over the stale heads.
func ListObservedUnreadPullRequests(ctx context.Context, pool *store.Pool, limit int, now time.Time, everyWord bool) ([]PullRequestKey, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := pool.Query(ctx, `
		select i.repo, i.number
		from pull_request_items i
		where (i.item_claims_unread or i.own_words_owed_head is not null or $3 and i.item_words_unread)
			and ($3 or not exists (select from pull_request_heads h
				where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number))
			and (i.item_claims_retry_after is null or i.item_claims_retry_after <= $2)
		order by i.item_claims_retry_after nulls first, i.repo collate "C", i.number
		limit $1`, limit, now, everyWord)
	if err != nil {
		return nil, fmt.Errorf("list observed unread pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
}

const itemCommitQuery = `
	with heading (repo, number) as (
		select h.repo, h.number from pull_request_heads h
		where (lower(h.repo) = $1 or lower(h.read_via) = $1) and starts_with(lower(h.head_sha), lower($2))
		union
		select f.repo, f.number from pull_request_former_heads f
		where starts_with(lower(f.head_sha), lower($2)) and (lower(f.repo) = $1 or exists (
			select from pull_request_heads h
			where lower(h.repo) = lower(f.repo) and h.number = f.number and lower(h.read_via) = $1))
		union
		select ih.repo, ih.number from pull_request_item_heads ih
		where (ih.repo = $1 or ih.read_via = $1) and starts_with(ih.head_sha, lower($2))
	)
	select distinct lower(repo), number from heading`

const itemBranchQuery = `
	with heading (repo, number) as (
		select h.repo, h.number from pull_request_heads h
		where h.head_ref = $2 and (lower(h.read_via) = $1
			or (lower(h.repo) = $1 and h.read_via is null and pull_request_head_in_repo(h.repo, h.number)
				and not exists (select from delivery_pull_requests d
					where lower(d.repo) = $1 and d.number = h.number and lower(d.attribution_head_repo) <> $1)))
		union
		select ih.repo, ih.number from pull_request_item_heads ih
		where ih.head_ref = $2 and (ih.read_via = $1
			or (ih.repo = $1 and ih.read_via = '' and pull_request_head_in_repo(ih.repo, ih.number)
				and not exists (select from delivery_pull_requests d
					where lower(d.repo) = $1 and d.number = ih.number and lower(d.attribution_head_repo) <> $1)))
	)
	select distinct lower(repo), number from heading`

func readItemUsesWithAnswers(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, answers HeadAnswers) ([]PullRequestItemUse, error) {
	if len(pulls) == 0 {
		return nil, nil
	}
	repositories := make([]string, len(pulls))
	numbers := make([]int, len(pulls))
	for index, pull := range pulls {
		repositories[index], numbers[index] = refs.RepoKey(pull.Repo), pull.Number
	}
	relations, claimQuery, observed := "", "public.pull_request_item_current_claims(p.repo, p.number)", "c.observed"
	args := []any{repositories, numbers}
	if !answers.empty() {
		encoded, err := answers.itemArgs(ctx, q, pulls)
		if err != nil {
			return nil, fmt.Errorf("prepare response-only pull request evidence: %w", err)
		}
		args = append(args, encoded)
		relations = itemAnswerReadRelations + ", "
		claimQuery = itemAnswerClaimQuery
		observed = pullRequestItemObserved("c.repo", "c.number", "item_effective_heads", "item_effective_deliveries")
	}
	projectParam := fmt.Sprintf("$%d::text[]", len(args)+1)
	everyParam := fmt.Sprintf("$%d::boolean", len(args)+2)
	openParam := fmt.Sprintf("$%d::boolean", len(args)+3)
	args = append(args, projects, everyProject, open)
	decision := pullRequestItemDecisionQuery(observed, projectParam, everyParam, openParam, "true")
	rows, err := q.Query(ctx, `with recursive `+relations+`claims as materialized (
			select p.repo, p.number, p.place, c.*
			from unnest($1::text[], $2::integer[]) with ordinality as p(repo, number, place)
			cross join lateral `+claimQuery+` c
		), `+pullRequestItemNamedSQL(observed, projectParam)+`
		select d.hidden, d.unobserved_kind, d.target_project_keys, `+observed+`
		from claims c cross join lateral (`+decision+`) d
		order by c.place`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	uses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestItemUse, error) {
		var use PullRequestItemUse
		err := row.Scan(&use.Hidden, &use.UnobservedKind, &use.TargetProjectKeys, &use.Observed)
		if use.Hidden || use.UnobservedKind {
			use.TargetProjectKeys, use.Observed = nil, false
		}
		return use, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	return uses, nil
}
