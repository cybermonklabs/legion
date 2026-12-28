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

// slashNamesRequeueTimeout bounds each statement of the requeue, well inside the startup announcer's
// bound of its whole transaction (3 s), so a requeue that runs long fails alone.
const slashNamesRequeueTimeout = "1s"

// slashNamedSearchItemsQuery queues the issues and documents whose search item holds a '/' in its
// name. It reads the sources' titles, names and slugs, and the search item of each one that holds a
// '/' through its primary key, so it reads no other row of search_items.
const slashNamedSearchItemsQuery = `
	insert into search_items_queue (kind, item_id)
	select 'issue', i.key
	  from issues i
	  join search_items s on s.kind = 'issue' and s.id = i.key
	 where strpos(i.title, '/') > 0 and strpos(s.name, '/') > 0
	union all
	select 'document', a.id::text
	  from artifacts a
	  join search_items s on s.kind = 'document' and s.id = a.id::text
	 where a.kind = 'doc' and (strpos(a.name, '/') > 0 or strpos(a.slug, '/') > 0) and strpos(s.name, '/') > 0`

// RequeueSlashNamedSearchItems queues, once, every issue and document whose search item a build before
// this one named with a '/' in a word. Such a build split a name at '-', '_', '.' and white space
// alone (SearchNameWords), so a title word written between slashes, the legion of
// "Dispatch/Legion/Envoy", was no word of the name, and no title search found it. The search items
// worker writes each queued item again with this build's name, in its own batches under the search
// items lock (api.RunSearchItemsWorker); the requeue writes no row of search_items and does not take
// that lock.
//
// cmd/dispatch runs it in the startup announcer's transaction once every live server process serves
// this build (startup.Deps.Agreed). No live worker of a build before this one is left to take the
// rows and write the old names again, as one would during a roll, and the names such a worker wrote
// during the roll are queued with the rest. That transaction holds the announcer's lock, so no two
// processes run it at once. A row of release_pass_receipts under SlashNamesRequeuePass, written with
// the queue rows, makes each later call one read of that key: a build before this one that serves
// again after a rollback writes its names again, and those wait until their item is written.
//
// The requeue runs in a savepoint of tx, and slashNamesRequeueTimeout bounds each of its statements.
// A requeue that fails rolls the savepoint back and answers its error, so tx goes on without it, and
// the next call tries again. Only a failed read of the receipt leaves tx failed.
func RequeueSlashNamedSearchItems(ctx context.Context, tx pgx.Tx, build string) (queued int64, err error) {
	var done bool
	if err := tx.QueryRow(ctx, `select exists (select from release_pass_receipts where pass = $1)`, SlashNamesRequeuePass).Scan(&done); err != nil {
		return 0, fmt.Errorf("read whether the search items named with a '/' were queued again: %w", err)
	}
	if done {
		return 0, nil
	}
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
	var previous string
	if err := tx.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&previous); err != nil {
		return 0, fmt.Errorf("read statement_timeout before the requeue of the search items named with a '/': %w", err)
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, slashNamesRequeueTimeout); err != nil {
		return 0, fmt.Errorf("bound the requeue of the search items named with a '/': %w", err)
	}
	queued, err := tx.Exec(ctx, slashNamedSearchItemsQuery)
	if err != nil {
		return 0, fmt.Errorf("queue the search items named with a '/': %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into release_pass_receipts (pass, build) values ($1, $2) on conflict do nothing`, SlashNamesRequeuePass, build); err != nil {
		return 0, fmt.Errorf("record the requeue of the search items named with a '/': %w", err)
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, previous); err != nil {
		return 0, fmt.Errorf("restore statement_timeout after the requeue of the search items named with a '/': %w", err)
	}
	return queued.RowsAffected(), nil
}
