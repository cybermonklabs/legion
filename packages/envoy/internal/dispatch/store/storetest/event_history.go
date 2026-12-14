package storetest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const eventHistoryTables = `array[
	'issues_history', 'issue_links_history', 'issue_external_links_history', 'issue_components_history',
	'projects_history', 'asks_history', 'ask_followers_history', 'comments_history', 'messages_history',
	'comment_deliveries_history', 'message_deliveries_history', 'artifacts_history'
]::text[]`

// ClearEventHistory belongs in the same fixture transaction as a full event-log reset: these
// tables have no foreign key to events, and their unique event IDs must be free before reuse.
// Older migration fixtures have none of them. Keep the original event lock/delete/truncate first.
const ClearEventHistory = `do $event_history$
declare history_name text;
begin
	foreach history_name in array ` + eventHistoryTables + ` loop
		if to_regclass('public.' || history_name) is not null then
			execute format('delete from public.%I', history_name);
		end if;
	end loop;
end
$event_history$;`

// DeleteEvents keeps a fixture's selective removal out of reads of history too, without clearing
// any other event's rows. statement is the original DELETE, ending in a RETURNING of the deleted
// events' ids. A pool opens one transaction; a transaction opens a savepoint, keeping the caller's
// commit boundary.
func DeleteEvents(ctx context.Context, database interface {
	Begin(context.Context) (pgx.Tx, error)
}, statement string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := pgx.BeginFunc(ctx, database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, statement, args...)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		tag = rows.CommandTag()
		if len(ids) == 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `select name from unnest(`+eventHistoryTables+`) name where to_regclass('public.' || name) is not null`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, `delete from public.`+pgx.Identifier{table}.Sanitize()+` where event_id = any($1)`, ids); err != nil {
				return fmt.Errorf("delete the removed events' %s rows: %w", table, err)
			}
		}
		return nil
	})
	return tag, err
}
