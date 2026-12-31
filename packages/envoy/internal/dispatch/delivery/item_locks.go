package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func queueLocksAheadOfHead(ctx context.Context, batch *store.LockBatch, head PullRequestHead, dropped ...string) {
	store.QueueLockWait(batch, "lock the head rows before the item's commits", headsAheadOfHead, head.Repo, head.Number)
	queueCommitsAheadOfHead(ctx, batch, head)
	queueSourcesAheadOfHead(batch, head, dropped)
}

const headsAheadOfHead = `select 1 from pull_request_heads h
	where regexp_replace(lower(h.repo), '\.git$', '') = lower($1::text) and h.number = $2
		and lower($1::text) = regexp_replace(lower($1::text), '\.git$', '')
	order by h.repo for no key update`

func lockAheadOfHead(ctx context.Context, tx pgx.Tx, head PullRequestHead, dropped string) error {
	batch := &store.LockBatch{}
	queueLocksAheadOfHead(ctx, batch, head, dropped)
	return store.SendBatch(ctx, tx, batch)
}

func queueSourcesAheadOfHead(batch *store.LockBatch, head PullRequestHead, dropped []string) {
	var read []AttributionInputs
	if head.attributionCheck != nil {
		read = append(read, attributionInputsFrom(head.attributionCheck.facts))
	}
	if head.itemEvidence != nil {
		read = append(read, head.itemEvidence.inputs)
	}
	keys, cited := []string{head.windowClaimKey}, []string{}
	if head.commitKeys != nil {
		keys = slices.Concat(keys, head.commitKeys.keys, head.commitKeys.trailerKeys)
	}
	for _, words := range read {
		keys = slices.Concat(keys, words.TitleOnlyKeys, words.TitleKeys, words.BranchKeys, words.CommitKeys, words.BodyTrailerKeys, words.CommitTrailerKeys)
		cited = append(cited, words.CitedIssues...)
	}
	store.QueueLockWait(batch, "lock the issues and links that the pull request names before they are stored", sourcesAheadOfHead,
		append([]string{head.Repo}, dropped...), head.Number, keys, cited, head.HeadRef, head.Title)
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
	select distinct %s as value from (
		select unnest($4::text[])
		union all select unnest(s."CitedIssues") from saved s
		union all select unnest(d.attribution_cited_issues) from deliveries d
	) cited(url)
), missing as (
	select 0 as place, %s as key from keys
	where value <> '' and not exists (select from public.issues i where i.key = keys.value)
	union
	select 1, %s from addresses
	where exists (select from item where not exists (select from public.pull_request_items i
		where i.repo = item.repo and i.number = item.number and addresses.value = any(i.cited_addresses)))
)
select pg_advisory_xact_lock_shared(%d, ordered.key) from (select distinct place, key from missing order by place, key) ordered`,
	store.GitHubItemNamed("cited.url"), store.ValueLockKey("issues", "value"), store.ValueLockKey("issue_external_links", "value"), store.ValueLockNamespace)

func queueCommitsAheadOfHead(ctx context.Context, batch *store.LockBatch, head PullRequestHead) {
	commits, branches := []string{head.HeadSHA}, []string{head.HeadRef}
	if head.Before != "" {
		commits, branches = append(commits, head.Before), append(branches, "")
	}
	batch.QueueExec("lock the commits that the head brings", commitsAheadOfHead, head.Repo, head.Number, commits, branches, head.ReadVia)
	queueEndOfItemLocksBound(ctx, batch)
}

var commitsAheadOfHead = store.NewItemLocksSQL(
	`select regexp_replace(lower($1::text), '\.git$', '') as repo, $2::integer as number`,
	`select items.repo, items.number, lower(named.head_sha) as head_sha, named.head_ref, regexp_replace(lower($5::text), '\.git$', '') as read_via
		from items cross join unnest($3::text[], $4::text[]) named(head_sha, head_ref) where named.head_sha <> ''`)

func lockRowsAheadOfDeliveries(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	batch := &store.LockBatch{}
	queueRowsAheadOfDeliveries(ctx, batch, repos, numbers)
	if err := store.SendBatch(ctx, tx, batch); err != nil {
		return fmt.Errorf("lock the rows of the pull requests from their heads to their runs: %w", err)
	}
	return nil
}

func queueRowsAheadOfDeliveries(ctx context.Context, batch *store.LockBatch, repos []string, numbers []int) {
	store.QueueLockWait(batch, "", headsAheadOfDeliveries, repos, numbers)
	batch.Queue(numbersAheadOfDeliveries, repos, numbers)
	queueEndOfItemLocksBound(ctx, batch)
	for _, rows := range []string{itemsAheadOfDeliveries, commitsAheadOfDeliveries, groupsAheadOfDeliveries, stagingsAheadOfDeliveries, runsAheadOfDeliveries} {
		store.QueueLockWait(batch, "", rows, repos, numbers)
	}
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
	batch := &store.LockBatch{}
	store.QueueLockWait(batch, "lock the commits of the deploys", commitsAheadOfDeploys, commits)
	store.QueueLockWait(batch, "lock the retained commits of the deploys", retainedAheadOfDeploys, repo, commits)
	store.QueueLockWait(batch, "lock the runs of the deploys", runsAheadOfDeploys, repo, runs)
	return store.SendBatch(ctx, tx, batch)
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
