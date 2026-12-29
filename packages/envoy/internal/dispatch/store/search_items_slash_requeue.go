package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SlashNamesRequeuePass is the pass of release_pass_receipts whose one row records that the search
// items named with a '/' were queued again (RequeueSlashNamedSearchItems), and by which build.
const SlashNamesRequeuePass = "search-names-split-at-slash"

// slashNamesRequeueTimeout bounds each statement of the requeue, the read of its receipt included,
// well inside the startup announcer's bound of its whole transaction (3 s).
const slashNamesRequeueTimeout = "1s"

// slashNamedSearchItemsQuery queues every issue whose title holds a '/' and every document whose name
// or slug holds one. It reads issues and artifacts alone: the worker's write leaves a search item whose
// name it would not change as it is (upsertSearchItemsQuery), so a row queued for an item already named
// as this build names it costs the worker its read and the lock its upsert takes on the row, and writes
// no new version of the row.
const slashNamedSearchItemsQuery = `
	insert into search_items_queue (kind, item_id)
	select 'issue', i.key from issues i where strpos(i.title, '/') > 0
	union all
	select 'document', a.id::text from artifacts a
	 where a.kind = 'doc' and (strpos(a.name, '/') > 0 or strpos(a.slug, '/') > 0)`

// RequeueSlashNamedSearchItems queues, once, every issue and document whose search item a build before
// this one could have named with a '/' in a word. Such a build split a name at '-', '_', '.' and white
// space alone (SearchNameWords), so a title word written between slashes, the legion of
// "Dispatch/Legion/Envoy", was no word of the name, and no title search found it. The search items
// worker writes each queued item again with this build's name, in its own batches under the search
// items lock (api.RunSearchItemsWorker); the requeue writes no row of search_items and does not take
// that lock. The queue is taken in the order it was written, so a write committed after the requeue
// waits for the worker to write every requeued item first, once.
//
// cmd/dispatch runs it in the startup announcer's transaction once every live server process serves
// this build (startup.Deps.Agreed). No live worker of a build before this one is left to take the
// rows and write the old names again, as one would during a roll, and the names such a worker wrote
// during the roll are queued with the rest. That transaction holds the announcer's lock, so no two
// processes run it at once. A row of release_pass_receipts under SlashNamesRequeuePass, written with
// the queue rows, makes each later call a read of that key: a build before this one that serves
// again after a rollback writes its names again, and those wait until their item is written.
//
// Every statement of the requeue, the read of the receipt first, runs in a savepoint of tx, and
// slashNamesRequeueTimeout bounds each one. A requeue that fails rolls the savepoint back, which
// restores tx's statement_timeout, and answers its error, so tx goes on without it; the caller's
// next call tries again.
func RequeueSlashNamedSearchItems(ctx context.Context, tx pgx.Tx, build string) (queued int64, err error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("set the savepoint of the requeue of the search items named with a '/': %w", err)
	}
	if queued, err = requeueSlashNamedSearchItems(ctx, savepoint, build); err != nil {
		if rollback := savepoint.Rollback(ctx); rollback != nil {
			err = errors.Join(err, fmt.Errorf("roll the requeue's savepoint back: %w", rollback))
		}
		return 0, err
	}
	if err := savepoint.Commit(ctx); err != nil {
		return 0, fmt.Errorf("release the savepoint of the requeue of the search items named with a '/': %w", err)
	}
	return queued, nil
}

func requeueSlashNamedSearchItems(ctx context.Context, tx pgx.Tx, build string) (int64, error) {
	// Each statement is sent alone, not in one pgx batch: sent in a batch with the read of the receipt,
	// set_config left that read under the transaction's statement_timeout, 7 s in
	// TestASlashRequeueThatTheBoundEndsLeavesTheTransactionToGoOn, and not slashNamesRequeueTimeout.
	var previous string
	if err := tx.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&previous); err != nil {
		return 0, fmt.Errorf("read statement_timeout before the requeue of the search items named with a '/': %w", err)
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, slashNamesRequeueTimeout); err != nil {
		return 0, fmt.Errorf("bound the requeue of the search items named with a '/': %w", err)
	}
	var done bool
	if err := tx.QueryRow(ctx, `select exists (select from release_pass_receipts where pass = $1)`, SlashNamesRequeuePass).Scan(&done); err != nil {
		return 0, fmt.Errorf("read whether the search items named with a '/' were queued again: %w", err)
	}
	var queued int64
	if !done {
		written, err := tx.Exec(ctx, slashNamedSearchItemsQuery)
		if err != nil {
			return 0, fmt.Errorf("queue the search items named with a '/': %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into release_pass_receipts (pass, build) values ($1, $2) on conflict do nothing`, SlashNamesRequeuePass, build); err != nil {
			return 0, fmt.Errorf("record the requeue of the search items named with a '/': %w", err)
		}
		queued = written.RowsAffected()
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, previous); err != nil {
		return 0, fmt.Errorf("restore statement_timeout after the requeue of the search items named with a '/': %w", err)
	}
	return queued, nil
}
