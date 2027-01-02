package marks

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MuteThreads dismisses each thread that still stands at the version the person saw, and keeps it dismissed and read
// whatever somebody else writes in it. It answers the project of each row that moved. takes is the condition on the row t
// of the person $1 under which a thread takes a mute.
func MuteThreads(ctx context.Context, tx pgx.Tx, login, takes string, threads []SeenThread) ([]string, error) {
	ids, projects, versions := seenColumns(threads)
	return projectsMoved(ctx, tx, `
		update user_threads t
		set dismissed_at = coalesce(t.dismissed_at, now()),
		    read_through = greatest(t.read_through, t.replied_at, now()),
		    muted = true
		from unnest($2::uuid[], $3::text[], $4::bigint[]) as seen(thread_id, project_key, version)
		where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
		  and not t.muted and t.version = seen.version and `+store.ProjectThreadPartSQL("t")+`
		  and (t.replied_at is not null or t.dismissed_at is not null)
		  and `+takes+`
		returning t.project_key`, login, ids, projects, versions)
}

// UnmuteThread ends the person's mute of the thread, which stays dismissed, and answers if there was one.
func UnmuteThread(ctx context.Context, tx pgx.Tx, login, thread, project string) (bool, error) {
	ended, err := tx.Exec(ctx, `
		update user_threads set muted = false
		where login = $1 and thread_id = $2 and project_key = $3 and muted`, login, thread, project)
	return ended.RowsAffected() > 0, err
}
