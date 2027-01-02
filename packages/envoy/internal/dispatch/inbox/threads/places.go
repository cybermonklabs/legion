package threads

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Place gives a person a place in a thread of an issue, read up to now, unless they have one.
func Place(ctx context.Context, tx pgx.Tx, login, thread, issue string) error {
	_, err := tx.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values (user_threads_login($1), $2, 'comment', (select project_key from issues where key = $3), $3, clock_timestamp())
		on conflict (login, thread_id) do nothing`, login, thread, issue)
	return err
}

// ForgetDocument takes the threads of a removed document out of every Inbox.
func ForgetDocument(ctx context.Context, tx pgx.Tx, artifact string) error {
	_, err := tx.Exec(ctx, `delete from user_threads where artifact_id = $1`, artifact)
	return err
}
