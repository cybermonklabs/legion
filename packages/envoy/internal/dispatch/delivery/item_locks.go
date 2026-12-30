package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func queueLocksAheadOfHead(ctx context.Context, batch *pgx.Batch, head PullRequestHead, dropped ...string) {
	store.QueueLockWait(batch, "lock the head rows before the item's commits", headsAheadOfHead, head.Repo, head.Number)
	queueCommitsAheadOfHead(ctx, batch, head)
	queueSourcesAheadOfHead(batch, head, dropped)
}

const headsAheadOfHead = `select 1 from pull_request_heads h
	where regexp_replace(lower(h.repo), '\.git$', '') = lower($1::text) and h.number = $2
		and lower($1::text) = regexp_replace(lower($1::text), '\.git$', '')
	order by h.repo for no key update`

func lockAheadOfHead(ctx context.Context, tx pgx.Tx, head PullRequestHead, dropped string) error {
	batch := &pgx.Batch{}
	queueLocksAheadOfHead(ctx, batch, head, dropped)
	return tx.SendBatch(ctx, batch).Close()
}

func queueSourcesAheadOfHead(batch *pgx.Batch, head PullRequestHead, dropped []string) {
	var words AttributionInputs
	if head.itemEvidence != nil {
		words = head.itemEvidence.inputs
	}
	var commits commitKeys
	if head.commitKeys != nil {
		commits = head.commitKeys.commitKeys
	}
	keys := slices.Concat(words.TitleOnlyKeys, words.TitleKeys, words.BranchKeys, words.CommitKeys, words.BodyTrailerKeys,
		words.CommitTrailerKeys, commits.keys, commits.trailerKeys, []string{head.windowClaimKey})
	store.QueueLockWait(batch, "lock the issues and links that the pull request names before they are stored", sourcesAheadOfHead,
		append([]string{head.Repo}, dropped...), head.Number, keys, words.CitedIssues, head.HeadRef, head.Title)
}

var sourcesAheadOfHead = fmt.Sprintf(`with item as materialized (
	select distinct regexp_replace(lower(repo), '\.git$', '') as repo, $2::integer as number from unnest($1::text[]) repo
), heads as materialized (
	select h.* from item join public.pull_request_heads h
		on regexp_replace(lower(h.repo), '\.git$', '') = item.repo and h.number = item.number
), deliveries as materialized (
	select d.* from item join public.delivery_pull_requests d
		on regexp_replace(lower(d.repo), '\.git$', '') = item.repo and d.number = item.number
), saved as materialized (
	select parsed.* from item join public.pull_request_items i using (repo, number)
	cross join lateral jsonb_to_record(i.own_inputs->'inputs') as parsed(
		"TitleOnlyKeys" text[], "TitleKeys" text[], "BranchKeys" text[], "CommitKeys" text[],
		"BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "CitedIssues" text[])
), keys as (
	select unnest($3::text[]) as value
	union
	select unnest(coalesce(s."TitleOnlyKeys", '{}') || coalesce(s."TitleKeys", '{}') || coalesce(s."BranchKeys", '{}')
		|| coalesce(s."CommitKeys", '{}') || coalesce(s."BodyTrailerKeys", '{}') || coalesce(s."CommitTrailerKeys", '{}'))
	from saved s
	union
	select unnest(coalesce(a.title_keys, '{}') || coalesce(a.branch_keys, '{}')
		|| coalesce(h.commit_keys, '{}') || coalesce(h.commit_trailer_keys, '{}'))
	from heads h cross join lateral public.attribution_keys(h.repo, h.head_ref, h.title, '', array[]::text[]) a
	union
	select c.body_issue_key from item join public.merge_bot_pull_request_claims c
		on regexp_replace(lower(c.repo), '\.git$', '') = item.repo and c.number = item.number
	union
	select unnest(coalesce(d.attribution_title_keys, '{}') || coalesce(d.attribution_branch_keys, '{}')
		|| coalesce(d.attribution_commit_keys, '{}') || coalesce(d.attribution_body_trailer_keys, '{}')
		|| coalesce(d.attribution_commit_trailer_keys, '{}') || coalesce(d.attribution_title_only_keys, '{}'))
	from deliveries d
	union
	select unnest(coalesce(a.title_keys, '{}') || coalesce(a.branch_keys, '{}'))
	from item cross join lateral public.attribution_keys(item.repo, $5::text, $6::text, '', array[]::text[]) a
), addresses as (
	select lower(unnest($4::text[])) as value
	union
	select lower(unnest(s."CitedIssues")) from saved s
	union
	select lower(unnest(d.attribution_cited_issues)) from deliveries d
), missing as (
	select 0 as place, %s as key from keys
	where value <> '' and not exists (select from public.issues i where i.key = keys.value)
	union
	select 1, %s from addresses
	where value <> '' and not exists (select from public.issue_external_links l where lower(l.url) = addresses.value)
)
select pg_advisory_xact_lock_shared(%d, ordered.key) from (select distinct place, key from missing order by place, key) ordered`,
	store.ValueLockKey("issues", "value"), store.ValueLockKey("issue_external_links", "value"), store.ValueLockNamespace)

func queueCommitsAheadOfHead(ctx context.Context, batch *pgx.Batch, head PullRequestHead) {
	commits, branches := []string{head.HeadSHA}, []string{head.HeadRef}
	if head.Before != "" {
		commits, branches = append(commits, head.Before), append(branches, "")
	}
	store.QueueExec(batch, "lock the commits that the head brings", commitsAheadOfHead, head.Repo, head.Number, commits, branches, head.ReadVia)
	queueEndOfItemLocksBound(ctx, batch)
}

var commitsAheadOfHead = store.NewItemLocksSQL(
	`select regexp_replace(lower($1::text), '\.git$', '') as repo, $2::integer as number`,
	`select items.repo, items.number, lower(named.head_sha) as head_sha, named.head_ref, regexp_replace(lower($5::text), '\.git$', '') as read_via
		from items cross join unnest($3::text[], $4::text[]) named(head_sha, head_ref) where named.head_sha <> ''`)

func lockRowsAheadOfDeliveries(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	batch := &pgx.Batch{}
	queueRowsAheadOfDeliveries(ctx, batch, repos, numbers)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("lock the rows of the pull requests from their heads to their runs: %w", err)
	}
	return nil
}

func queueRowsAheadOfDeliveries(ctx context.Context, batch *pgx.Batch, repos []string, numbers []int) {
	restore := store.QueueLiftDefaultStatementTimeout(batch)
	batch.Queue(headsAheadOfDeliveries, repos, numbers)
	restore()
	batch.Queue(numbersAheadOfDeliveries, repos, numbers)
	queueEndOfItemLocksBound(ctx, batch)
	restore = store.QueueLiftDefaultStatementTimeout(batch)
	batch.Queue(itemsAheadOfDeliveries, repos, numbers)
	batch.Queue(commitsAheadOfDeliveries, repos, numbers)
	batch.Queue(groupsAheadOfDeliveries, repos, numbers)
	batch.Queue(stagingsAheadOfDeliveries, repos, numbers)
	batch.Queue(runsAheadOfDeliveries, repos, numbers)
	restore()
}

const movedPullRequests = `select regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number from unnest($1::text[], $2::int[]) given(repo, number)`

const (
	headsAheadOfDeliveries = `select 1 from pull_request_heads h join unnest($1::text[], $2::int[]) given(repo, number)
		on regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(given.repo), '\.git$', '') and h.number = given.number
			and (lower(h.repo) = lower(given.repo) or lower(given.repo) = regexp_replace(lower(given.repo), '\.git$', ''))
		order by h.repo, h.number for no key update of h`
	itemsAheadOfDeliveries = `select 1 from pull_request_items i join (` + movedPullRequests + `) moved on i.repo = moved.repo and i.number = moved.number
		order by i.repo, i.number for update of i`
	commitsAheadOfDeliveries = `select 1 from pull_request_item_heads c join (` + movedPullRequests + `) moved on c.repo = moved.repo and c.number = moved.number
		order by c.repo, c.number, c.head_sha, c.head_ref, c.read_via for update of c`
)

var (
	numbersAheadOfDeliveries = store.NewItemLocksSQL(movedPullRequests,
		`select null::text as repo, null::integer as number, '' as head_sha, '' as head_ref, '' as read_via where false`)
	groupsAheadOfDeliveries   = store.MergeGroupLocksSQL(movedPullRequests)
	stagingsAheadOfDeliveries = store.StagingLocksSQL(movedPullRequests)
	runsAheadOfDeliveries     = store.RunLocksSQL(movedPullRequests)
)

func lockRowsAheadOfDeploys(ctx context.Context, tx pgx.Tx, repo string, deploys []displaymodel.Deploy) error {
	commits, runs := make([]string, len(deploys)), make([]*int64, len(deploys))
	for index, deploy := range deploys {
		commits[index], runs[index] = deploy.Commit, deploy.RunID
	}
	batch := &pgx.Batch{}
	store.QueueLockWait(batch, "lock the commits of the deploys", commitsAheadOfDeploys, commits)
	store.QueueLockWait(batch, "lock the retained commits of the deploys", retainedAheadOfDeploys, repo, commits)
	store.QueueLockWait(batch, "lock the runs of the deploys", runsAheadOfDeploys, repo, runs)
	return tx.SendBatch(ctx, batch).Close()
}

var commitsAheadOfDeploys = fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, named.key) from (
	select distinct %s as key from unnest($1::text[]) commit_sha order by key
) named where named.key is not null`, store.ValueLockNamespace, store.ValueLockKey("pull_request_item_heads", "commit_sha"))

const (
	retainedAheadOfDeploys = `select 1 from pull_request_item_heads p
		where p.head_sha = any($2::text[]) and (p.repo = lower($1) or p.read_via <> '' and p.read_via = lower($1))
		order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share`
	runsAheadOfDeploys = `select 1 from delivery_runs p where p.repo = $1 and p.run_id = any($2::bigint[]) order by p.repo, p.run_id for key share`
)
