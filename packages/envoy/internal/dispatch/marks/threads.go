// Package marks holds what each person read, dismissed, muted, put aside and pinned. It is the only writer of the tables
// user_threads, user_issue_state and user_document_reads.
package marks

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Thread is a thread, and the project in which the caller found the person's row.
type Thread struct{ ID, Project string }

// SeenThread is a thread at the version that the person's page showed.
type SeenThread struct {
	Thread
	Version int64
}

func threadColumns(threads []Thread) (ids, projects []string) {
	ids, projects = make([]string, 0, len(threads)), make([]string, 0, len(threads))
	for _, thread := range threads {
		ids, projects = append(ids, thread.ID), append(projects, thread.Project)
	}
	return ids, projects
}

// Enrolment holds one SQL expression for each value of a post.
type Enrolment struct{ Thread, Kind, IssueKey, ArtifactID, At, Write string }

// EnrolSQL is the insert that gives each person of the relation reached a part in the thread of the post. The relation
// has the columns login and project_key. A person who has a part keeps it as it is.
func EnrolSQL(reached string, post Enrolment) string {
	return `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id,
		                          read_through, replied_at, last_reply_id)
		select login, ` + post.Thread + `, ` + post.Kind + `, project_key, ` + post.IssueKey + `, ` + post.ArtifactID + `,
		       ` + post.At + ` - interval '1 microsecond', ` + post.At + `, ` + post.Write + `
		from ` + reached + `
		on conflict (login, thread_id) do update
		  set read_through = excluded.read_through, replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id
		  where user_threads.read_through is null`
}

// JoinThread gives the person a part in a comment thread of the issue, with every post so far read. A person who has a
// part keeps it as it is.
func JoinThread(ctx context.Context, tx pgx.Tx, login, thread, issueKey string) error {
	_, err := tx.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values (user_threads_login($1), $2, 'comment', (select project_key from issues where key = $3), $3, clock_timestamp())
		on conflict (login, thread_id) do nothing`, login, thread, issueKey)
	return err
}

// DeleteThreadsOf deletes each person's row of each thread that stands on the document $1.
const DeleteThreadsOf = `delete from user_threads where artifact_id = $1`

const lockThreads = `
	select 1 from user_threads t
	join unnest($2::uuid[], $3::text[]) as found(thread_id, project_key)
	  on t.thread_id = found.thread_id and t.project_key = found.project_key
	where t.login = $1
	order by t.thread_id
	for no key update of t`

// LockThreads takes the person's rows of the threads, in the order of their IDs. ReadThreads, DismissThreads and
// RestoreThreads follow it in one transaction.
func LockThreads(ctx context.Context, tx pgx.Tx, login string, threads []Thread) error {
	ids, projects := threadColumns(threads)
	if _, err := store.LockRows(ctx, tx, lockThreads, login, ids, projects); err != nil {
		return fmt.Errorf("lock the caller's threads: %w", err)
	}
	return nil
}

// ReadThreads marks the threads read up to through, and answers the project of each row that moved.
func ReadThreads(ctx context.Context, tx pgx.Tx, login, through string, threads []Thread) ([]string, error) {
	ids, projects := threadColumns(threads)
	return projectsMoved(ctx, tx, `
		update user_threads t set read_through = least($2::text::timestamptz, now())
		from unnest($3::uuid[], $4::text[]) as found(thread_id, project_key)
		where t.login = $1 and t.thread_id = found.thread_id and t.project_key = found.project_key
		  and t.read_through < least($2::text::timestamptz, now())
		returning t.project_key`, login, through, ids, projects)
}

var dismissThreads = `
	update user_threads t
	set dismissed_at = least($2::text::timestamptz, now()),
	    read_through = greatest(t.read_through, least($2::text::timestamptz, now()))
	from unnest($3::uuid[], $4::text[], $5::bigint[]) as seen(thread_id, project_key, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
	  and t.dismissed_at is null and t.version = seen.version and ` + store.ProjectThreadPartSQL("t") + `
	returning t.project_key`

// DismissThreads dismisses each thread that still stands at the version the person saw, and answers the project of each
// row that moved.
func DismissThreads(ctx context.Context, tx pgx.Tx, login string, through *string, threads []SeenThread) ([]string, error) {
	ids, projects, versions := seenColumns(threads)
	return projectsMoved(ctx, tx, dismissThreads, login, through, ids, projects, versions)
}

func seenColumns(threads []SeenThread) (ids, projects []string, versions []int64) {
	found, versions := make([]Thread, 0, len(threads)), make([]int64, 0, len(threads))
	for _, thread := range threads {
		found, versions = append(found, thread.Thread), append(versions, thread.Version)
	}
	ids, projects = threadColumns(found)
	return ids, projects, versions
}

var restoreThreads = `
	update user_threads t set dismissed_at = null
	from unnest($3::uuid[], $4::text[]) as found(thread_id, project_key)
	where t.login = $1 and t.thread_id = found.thread_id and t.project_key = found.project_key
	  and t.dismissed_at <= coalesce($2::text::timestamptz, 'infinity')
	  and ` + store.ProjectThreadPartSQL("t") + `
	returning t.project_key`

// RestoreThreads ends the dismissals of the threads, but for one that is later than through, and answers the project of
// each row that moved. Without through it ends each.
func RestoreThreads(ctx context.Context, tx pgx.Tx, login string, through *string, threads []Thread) ([]string, error) {
	ids, projects := threadColumns(threads)
	return projectsMoved(ctx, tx, restoreThreads, login, through, ids, projects)
}

func muteThreadsSQL(leaveOut string) string {
	return `
	update user_threads t
	set dismissed_at = coalesce(t.dismissed_at, least($2::text::timestamptz, now())),
	    read_through = greatest(t.read_through, t.replied_at, now()),
	    muted = true
	from unnest($3::uuid[], $4::text[], $5::bigint[]) as seen(thread_id, project_key, version)
	where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
	  and not t.muted and t.version = seen.version and ` + store.ProjectThreadPartSQL("t") + `
	  and (t.replied_at is not null or t.dismissed_at is not null)
	  and ` + leaveOut + `
	returning t.project_key`
}

// MuteThreads mutes each Reply thread that still stands at the version the person saw: it stays dismissed and read while
// later replies come. A thread that is dismissed keeps the time of its dismissal. leaveOut is a condition on the row t of
// user_threads, with the person's login as $1, that each thread to mute meets, such as inboxsql.ReplyIsNotOpenAskFor gives.
// It answers the project of each row that moved.
func MuteThreads(ctx context.Context, tx pgx.Tx, login string, through *string, threads []SeenThread, leaveOut string) ([]string, error) {
	ids, projects, versions := seenColumns(threads)
	return projectsMoved(ctx, tx, muteThreadsSQL(leaveOut), login, through, ids, projects, versions)
}

// UnmuteThread ends the person's mute of the thread, and answers if the row moved. The thread stays dismissed until a
// reply or a restore.
func UnmuteThread(ctx context.Context, tx pgx.Tx, login, thread, project string) (bool, error) {
	moved, err := tx.Exec(ctx, `
		update user_threads set muted = false
		where login = $1 and thread_id = $2 and project_key = $3 and muted and `+store.ProjectThreadPartSQL("user_threads"), login, thread, project)
	return moved.RowsAffected() > 0, err
}

func projectsMoved(ctx context.Context, tx pgx.Tx, update string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, update, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ThreadReadMovesSQL is the condition on user_threads under which ReadThread moves the row of the person $1 in the
// thread $2 to the time $3.
const ThreadReadMovesSQL = `login = $1 and thread_id = $2 and read_through < least($3::text::timestamptz, now())`

// ReadThread marks the thread read up to through, and answers if the row moved.
func ReadThread(ctx context.Context, tx pgx.Tx, login, thread, through, project string) (bool, error) {
	moved, err := tx.Exec(ctx, `
		update user_threads set read_through = least($3::text::timestamptz, now())
		where `+ThreadReadMovesSQL+` and project_key = $4`, login, thread, through, project)
	return moved.RowsAffected() > 0, err
}

var keepThreadRead = `
	update user_threads set read_through = greatest($3::timestamptz, now())
	where login = user_threads_login($1) and thread_id = $2::uuid and ` + store.ProjectThreadPartSQL("user_threads")

// KeepThreadRead sets how far the writer read the thread to the start of the transaction, or to prior where that is later.
func KeepThreadRead(b *store.WriteBatch, login, thread string, prior *time.Time) {
	b.Queue("keep the writer's read mark at the write's start", keepThreadRead, login, thread, prior)
}

const dismissOwnReply = `
	with dismissed as (
		update user_threads set dismissed_at = $3, read_through = greatest(read_through, now())
		where login = $1 and thread_id = $2 and replied_at is not null
		  and replied_at <= greatest(read_through, now())
		returning thread_id
	)
	select count(*) from dismissed d
	join user_threads prior on prior.login = $1 and prior.thread_id = d.thread_id
	where prior.dismissed_at is null`

// DismissOwnReply takes the thread out of the writer's Reply list, since the writer's own act at
// at answers what it held. dismissed receives how many threads left the list.
func DismissOwnReply(b *store.WriteBatch, login, thread string, at time.Time, dismissed func(int)) {
	b.Queue("dismiss the writer's Reply thread", dismissOwnReply, login, thread, at).QueryRow(func(row pgx.Row) error {
		var count int
		if err := row.Scan(&count); err != nil {
			return err
		}
		dismissed(count)
		return nil
	})
}
