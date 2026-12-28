package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// newItemLockKeysSQL renders the query of the value locks that a write of items takes alone, in the one order of every
// writer about a pull request (packages/envoy/ARCHITECTURE.md, "takes its locks in one order"): the key of each number
// that has no item, then the key of each commit that the write brings and no item retains. A new item or commit changes
// every row that looked for it, so a writer that can bring one while it holds a later lock of that order takes these
// ahead. items is a query of repo and number. given is a query of the commits that the write names, as
// pull_request_item_heads holds them, and can read items.
func newItemLockKeysSQL(items, given string) string {
	return fmt.Sprintf(`with items as materialized (%s), given as materialized (%s), vias as materialized (
		select repo, number, read_via from given where read_via <> ''
		union
		select items.repo, items.number, regexp_replace(lower(h.read_via), '\.git$', '') from items
		join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = items.repo and h.number = items.number
		where coalesce(h.read_via, '') <> ''
	), brought as (
		select repo, number, head_sha, head_ref, read_via from given
		union all
		select stored.* from items cross join lateral (
			%s
		) stored(repo, number, head_sha, head_ref, read_via)
		where not exists (select from public.pull_request_items held where held.repo = items.repo and held.number = items.number)
		union all
		select held.repo, held.number, held.head_sha, held.head_ref, vias.read_via from vias
		join public.pull_request_item_heads held on held.repo = vias.repo and held.number = vias.number
	)
	select distinct looked.place, looked.key from (
		select 0 as place, %s as key from items
		where not exists (select from public.pull_request_items held where held.repo = items.repo and held.number = items.number)
		union all
		select 1, %s from brought
		where not exists (select from public.pull_request_item_heads held where held.repo = brought.repo and held.number = brought.number
			and held.head_sha = brought.head_sha and held.read_via = brought.read_via and (brought.head_ref = '' or held.head_ref = brought.head_ref))
	) looked where looked.key is not null order by looked.place, looked.key`, items, given, storedItemCommitsSQL("items.repo", "items.number"),
		store.ValueLockKey("pull_request_items", "items.repo || '#' || items.number"), store.ValueLockKey("pull_request_item_heads", "brought.head_sha"))
}

// takeNewItemLocksSQL renders the statement that takes those locks. An open transaction that stored a row about a number
// without an item holds the lock on it until it ends, so each wait has a bound of its own. The statement leaves its bound
// in force, and waitForLocks after it ends that.
func takeNewItemLocksSQL(items, given string) string {
	return fmt.Sprintf(`with bound as materialized (select set_config('lock_timeout', '10s', true))
	select pg_advisory_xact_lock(%d, missing.key) from bound cross join (%s) missing`, store.ValueLockNamespace, newItemLockKeysSQL(items, given))
}

// storedItemCommitsSQL renders the query of the commits that the heads and former heads of a pull request hold, as its
// item takes them.
func storedItemCommitsSQL(repo, number string) string {
	return `select distinct ` + repo + `, ` + number + `, lower(stored.head_sha), coalesce(stored.head_ref, ''),
        regexp_replace(lower(coalesce(stored.read_via, '')), '\.git$', '')
    from (
        select h.head_sha, h.head_ref, h.read_via
        from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = ` + repo + ` and h.number = ` + number + `
        union all
        select f.head_sha, null, (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)
        from public.pull_request_former_heads f
        where regexp_replace(lower(f.repo), '\.git$', '') = ` + repo + ` and f.number = ` + number + `
    ) stored
    where stored.head_sha <> '' and (stored.head_ref is not null or not exists (
        select from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = ` + repo + ` and h.number = ` + number + ` and lower(h.head_sha) = lower(stored.head_sha)))`
}

// queueCommitsAheadOfHead queues the value locks of a write of head. The write can bring two commits, its own and the one
// that a push replaced, in statements of their own, and changes the rows about the first before it asks for the second.
func queueCommitsAheadOfHead(batch *pgx.Batch, head PullRequestHead) {
	commits, branches := []string{head.HeadSHA}, []string{head.HeadRef}
	if head.Before != "" {
		commits, branches = append(commits, head.Before), append(branches, "")
	}
	store.QueueExec(batch, "lock the commits that the head brings", commitsAheadOfHead, head.Repo, head.Number, commits, branches, head.ReadVia)
	batch.Queue(waitForLocks)
}

var commitsAheadOfHead = takeNewItemLocksSQL(
	`select regexp_replace(lower($1::text), '\.git$', '') as repo, $2::integer as number`,
	`select items.repo, items.number, lower(named.head_sha) as head_sha, named.head_ref, regexp_replace(lower($5::text), '\.git$', '') as read_via
		from items cross join unnest($3::text[], $4::text[]) named(head_sha, head_ref) where named.head_sha <> ''`)

// lockRowsAheadOfDeliveries takes every lock from the head rows to the runs for the pull requests of repos and numbers,
// before the caller stores or deletes their deliveries or changes what their items are claimed by. Such a write takes the
// change log before the change of the keys reaches the item, its commits and the runs, and the first delivery reaches
// them too. A run without a number, as of a fork's pull request, takes its keys from the pull requests that its commit is
// or was the head of. The runs are the last statement, which sees those that committed while the ones before it waited.
// No further run can be stored, since its stamp waits for the number, the item or the commit.
func lockRowsAheadOfDeliveries(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	batch := &pgx.Batch{}
	queueRowsAheadOfDeliveries(batch, repos, numbers)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("lock the head, item, commit and run rows of the pull requests: %w", err)
	}
	return nil
}

func queueRowsAheadOfDeliveries(batch *pgx.Batch, repos []string, numbers []int) {
	restore := store.QueueLiftDefaultStatementTimeout(batch)
	batch.Queue(headsAheadOfDeliveries, repos, numbers)
	restore()
	batch.Queue(numbersAheadOfDeliveries, repos, numbers)
	batch.Queue(waitForLocks)
	restore = store.QueueLiftDefaultStatementTimeout(batch)
	batch.Queue(itemsAheadOfDeliveries, repos, numbers)
	batch.Queue(commitsAheadOfDeliveries, repos, numbers)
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
	runsAheadOfDeliveries = `with moved as materialized (` + movedPullRequests + `)
		select 1 from delivery_runs r where (r.repo, r.run_id) in (
			select named.repo, named.run_id from moved
			join delivery_runs named on lower(named.repo) = moved.repo and named.pr_number = moved.number
			union all
			select built.repo, built.run_id from moved
			join pull_request_item_heads head on head.repo = moved.repo and head.number = moved.number
			join delivery_runs built on built.head_sha = head.head_sha and built.pr_number is null and lower(built.repo) in (head.repo, head.read_via)
		)
		order by r.repo, r.run_id for update of r`
)

var numbersAheadOfDeliveries = takeNewItemLocksSQL(movedPullRequests,
	`select null::text as repo, null::integer as number, '' as head_sha, '' as head_ref, '' as read_via where false`)
