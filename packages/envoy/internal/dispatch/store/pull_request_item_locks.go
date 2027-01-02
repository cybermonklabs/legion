package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// NewItemLocksSQL renders the statement that takes the lock on the number of each pull request of items, a query of repo, a
// name in lower case, and number, that has no item yet. An open transaction that stored a row about such a number holds the
// lock on it until it ends, so the wait has a bound: 10 s for a writer whose message comes again, or the shorter one that
// its transaction has already. The statement leaves the transaction's own bound in force.
func NewItemLocksSQL(items string) string {
	return fmt.Sprintf(`with bound as materialized (
		select current_setting('lock_timeout') as before,
			set_config('lock_timeout', case when current_setting('lock_timeout') = '0' then '10s' else current_setting('lock_timeout') end, true) as during
	), locked as materialized (
		select pg_advisory_xact_lock(%d, missing.key) from bound cross join (
			select distinct %s as key from (%s) items
			where not exists (select from public.pull_request_items held where held.repo = items.repo and held.number = items.number)
			order by key
		) missing
	)
	select set_config('lock_timeout', bound.before, true) from (select count(*) from locked) waited cross join bound`,
		ValueLockNamespace, ValueLockKey("pull_request_items", "items.repo || '#' || items.number"), items)
}

var settledItemLocks = NewItemLocksSQL(`select $1::text as repo, $2::integer as number`)

// QueueItemSettlement queues the settlement of the marks of pull request number of repo, a name in lower case. The
// settlement stores the item, so the lock on its number comes ahead.
func QueueItemSettlement(batch *LockBatch, repo string, number int) {
	QueueLockWait(batch, "lock the head of the pull request", `select pg_advisory_xact_lock(`+PullRequestHeadLockKeyOf("$1")+`) from (values ($2::bigint)) pr(number)`, repo, number)
	QueueLockWait(batch, "lock the stored heads of the pull request", `select 1 from public.pull_request_heads h
		where regexp_replace(lower(h.repo), '\.git$', '') = $1 and h.number = $2 order by h.repo collate "C" for no key update`, repo, number)
	batch.QueueExec("lock the number of the pull request", settledItemLocks, repo, number)
	batch.QueueExec("settle the marks", `select public.settle_pull_request_item_claim_marks($1, $2)`, repo, number)
}

// LockItemsOfRows takes the locks that the stamps of rows about the pull requests numbers of repo take on their items. The
// writer of an item locks the item and then every stored row about it. So a transaction that changes a row about a pull
// request, and then stores another one, calls this before both: with the item's lock last, each of the two would wait for
// the other.
func LockItemsOfRows(ctx context.Context, tx pgx.Tx, repo string, numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	batch := &LockBatch{}
	QueueLockWait(batch, "lock the numbers of the pull requests", numbersOfRows, repo, numbers)
	QueueLockWait(batch, "lock the items of the pull requests", itemsOfRows, repo, numbers)
	return SendBatch(ctx, tx, batch)
}

var (
	numbersOfRows = fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, missing.key) from (
		select distinct %s as key from (select %s as repo, unnest($2::int[]) as number) named
		where not exists (select from public.pull_request_items held where held.repo = named.repo and held.number = named.number)
		order by key
	) missing`, ValueLockNamespace, ValueLockKey("pull_request_items", "named.repo || '#' || named.number"), ItemRepositorySQL("$1::text"))
	itemsOfRows = `select 1 from public.pull_request_items p where p.repo = ` + ItemRepositorySQL("$1::text") + ` and p.number = any($2::int[])
		order by p.number for key share`
)
