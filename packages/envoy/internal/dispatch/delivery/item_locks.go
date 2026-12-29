package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// queueCommitsAheadOfHead queues the value locks of a write of head. The write can bring two commits, its own and the one
// that a push replaced, in statements of their own, and changes the rows about the first before it asks for the second.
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

// lockRowsAheadOfDeliveries takes every lock from the head rows to the runs for the pull requests of repos and numbers,
// before the caller stores or deletes their deliveries or changes what their items are claimed by. Such a write takes the
// change log before the change of the keys reaches the item, its commits and the runs, and the first delivery reaches
// them too. A run without a number has the pull requests that its commit is or was the head of, and those of the merge group
// or the staging that made the commit. The runs are the last statement, which sees those that committed while the ones
// before it waited. No further run can be stored, since its stamp waits for the number, the item, the commit, the group or
// the staging.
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
	headsAheadOfDeliveries = `select 1 from pull_request_heads h join (` + movedPullRequests + `) moved
		on regexp_replace(lower(h.repo), '\.git$', '') = moved.repo and h.number = moved.number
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

// lockRowsAheadOfDeploys takes the locks that the stamps of deploys take on their commits and runs, for all of them
// before the first is stored. The deploys come in the order in which they were made, which is not that of the locks.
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
