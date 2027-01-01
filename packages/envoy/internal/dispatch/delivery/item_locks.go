package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockHeadCommits(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	batch := &store.LockBatch{}
	store.QueueLockWait(batch, "lock the head rows before the item's commits", headsAheadOfHead, head.Repo, head.Number)
	return sendCommitLocks(ctx, tx, batch, head)
}

func lockMovedCommits(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if _, err := store.LockRows(ctx, tx, headsAheadOfHead, repo, number); err != nil {
		return fmt.Errorf("lock the head rows before the item's commits: %w", err)
	}
	return sendCommitLocks(ctx, tx, &store.LockBatch{}, PullRequestHead{Repo: repo, Number: number})
}

func sendCommitLocks(ctx context.Context, tx pgx.Tx, batch *store.LockBatch, head PullRequestHead) error {
	commits, branches := []string{head.HeadSHA}, []string{head.HeadRef}
	if head.Before != "" {
		commits, branches = append(commits, head.Before), append(branches, "")
	}
	batch.QueueExec("lock the commits that the head brings", commitsAheadOfHead, head.Repo, head.Number, commits, branches, head.ReadVia)
	batch.Queue(store.EndNewItemLocksBound)
	return store.SendBatch(ctx, tx, batch)
}

const headsAheadOfHead = `select 1 from pull_request_heads h
	where regexp_replace(lower(h.repo), '\.git$', '') = lower($1::text) and h.number = $2
		and lower($1::text) = regexp_replace(lower($1::text), '\.git$', '')
	order by h.repo collate "C" for no key update`

var commitsAheadOfHead = store.NewItemLocksSQL(
	`select regexp_replace(lower($1::text), '\.git$', '') as repo, $2::integer as number`,
	`select items.repo, items.number, lower(named.head_sha) as head_sha, named.head_ref, regexp_replace(lower($5::text), '\.git$', '') as read_via
		from items cross join unnest($3::text[], $4::text[]) named(head_sha, head_ref) where named.head_sha <> ''`)

const movedPullRequests = `select regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number from unnest($1::text[], $2::int[]) given(repo, number)`

const (
	headsAheadOfDeliveries = `select 1 from pull_request_heads h join unnest($1::text[], $2::int[]) given(repo, number)
		on regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(given.repo), '\.git$', '') and h.number = given.number
			and (lower(h.repo) = lower(given.repo) or lower(given.repo) = regexp_replace(lower(given.repo), '\.git$', ''))
		order by h.repo collate "C", h.number for no key update of h`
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

func lockRowsAheadOfDeploys(ctx context.Context, tx pgx.Tx, repo string, deploys []model.Deploy) error {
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
