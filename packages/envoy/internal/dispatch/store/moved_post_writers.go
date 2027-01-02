package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// MovedPostWritersBatch is the most rows that one transaction of CopyMovedPostWriters writes. A comment that gets other keys
// passes them on to the rows of some twenty tables, which takes about ten milliseconds, and the batch is one statement with
// the time limit of every other.
const MovedPostWritersBatch = 50

// writerFactsDiffer is true where a comment does not say of its writer and its recipient what its message does. An empty
// column of a message that has its keys is an answer too: the agent had no project, for one. A message without keys gives such
// an answer once the column beside it says that the writer's project, or the recipient, has been looked up.
func writerFactsDiffer(message, comment string) string {
	lookedUp := map[string]string{
		"writer_project": "writer_project_known", "writer_person": "writer_project_known",
		"recipient_project": "recipient_decided", "recipient_person": "recipient_decided",
	}
	var differ []string
	for _, column := range slices.Concat(writerColumns, recipientDecisionColumns) {
		differ = append(differ, fmt.Sprintf("%[2]s.%[3]s is distinct from %[1]s.%[3]s and (%[1]s.%[4]s is not null or not (%[5]s))",
			message, comment, column.Name, cmp.Or(lookedUp[column.Name], column.Name), RowSecurityClasses.unfilledRow("messages", message)))
	}
	return "(" + strings.Join(differ, " or ") + ")"
}

func movedPostsOwed() string {
	return `from public.comments post join public.messages sent on sent.id = post.id
		where post.direct_session_id is not null and ` + writerFactsDiffer("sent", "post")
}

// errorProjectsOf are the projects that the message's attempt held names for its error, for the comment's attempt own. The mark of
// an unknown author says nothing where own names the author of the same error: an error that Dispatch wrote to the comment has
// its event under the comment's name, where the key fill does not look for a message's.
func errorProjectsOf(held, own string) string {
	named := "array_remove(" + held + ".copied_project_keys, null)"
	return "case when " + held + ".error_author is null and " + own + ".error_author is not null then array_remove(" + named + ", '" + EveryProjectTarget + "') else " + named + " end"
}

// movedAttemptsOwed finds the attempts that lack the author of their error, or a project or the mark of an unknown author that
// the message's attempt holds.
func movedAttemptsOwed() string {
	return `from public.comment_deliveries attempt
		join public.message_deliveries held on held.message_id = attempt.comment_id and held.attempt = attempt.attempt and held.error = attempt.error
		join public.messages sent on sent.id = held.message_id and sent.target = attempt.target
		where (attempt.error_author is null and held.error_author is not null
			or not (` + errorProjectsOf("held", "attempt") + `) <@ coalesce(attempt.copied_project_keys, '{}'))`
}

// MovedPostWriters is what a run of CopyMovedPostWriters did: how many rows it wrote, and whether nothing is left. Stuck names
// the comment, or the attempt, with which it met a time limit or a deadlock and stopped.
type MovedPostWriters struct {
	Copied int64
	Whole  bool
	Stuck  string
}

// CopyMovedPostWriters gives each direct post that was made from a message, and each attempt of one, what the message and its
// attempt say about who wrote them. The stamp of a comment does that for each post written after it, so only the older ones
// are left.
//
// It does not wait for the key fill. The comment of a message without keys gets what the message knows by now, and no keys.
//
// The row MovedPostWritersStep of key_fills has its done_at once no message, and no attempt of one, knows something that its
// comment or its attempt does not say. The key fill can teach a message more after that, and the step of comments, which comes
// after the one of messages, brings it. The last step of the direct posts waits for the row: a message copied later gives its
// comment everything at once. Its started_at stays null, since the key fill has not begun while no row has one.
//
// An attempt that the key fill marked for want of an author loses the mark once the message's attempt names one, unless that
// attempt is marked itself or still has a key to get.
//
// It looks at each release and commits in batches. A run that stops leaves the row open and the rest to the next one. So does
// one that meets a time limit or a deadlock with a single row: the release goes on without it. The next release meets the
// limit there again only if that row passes its keys on to more rows than fit into the limit.
//
// A later release drops the message tables, maybe while a server of this build runs the pass. Nothing is left to bring then,
// because the transaction of that drop compares each message with its comment, and one difference stops it.
func CopyMovedPostWriters(ctx context.Context, pool *Pool) (done MovedPostWriters, err error) {
	stored, err := storesMessages(ctx, pool)
	if err != nil {
		return done, err
	}
	if stored {
		done, err = bringMovedPostWriters(ctx, pool)
		if !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			return done, err
		}
		stored, readErr := storesMessages(ctx, pool)
		if readErr != nil {
			return done, readErr
		}
		if stored {
			return done, err
		}
	}
	done.Whole, err = recordMovedPostWriters(ctx, pool, "true")
	return done, err
}

func storesMessages(ctx context.Context, pool *Pool) (stored bool, err error) {
	if err := pool.QueryRow(ctx, `select to_regclass('public.messages') is not null and to_regclass('public.message_deliveries') is not null`).Scan(&stored); err != nil {
		return false, fmt.Errorf("look for the message tables: %w", err)
	}
	return stored, nil
}

func bringMovedPostWriters(ctx context.Context, pool *Pool) (done MovedPostWriters, err error) {
	type place struct {
		at time.Time
		id string
	}
	after := place{id: "00000000-0000-0000-0000-000000000000"}
	var reached place
	within, err := movedPostWritersInBatches(ctx, pool, &done.Copied, func(tx pgx.Tx, most int) (written int64, err error) {
		err = tx.QueryRow(ctx, `
			with owed as materialized (
				select post.id, post.created_at `+movedPostsOwed()+` and (post.created_at, post.id) > ($2::timestamptz, $3::uuid)
				order by post.created_at, post.id limit $1 for update of post
			), changed as (
				update public.comments post set writer_recorded = case when post.writer_recorded is null then false end from owed where post.id = owed.id returning 1
			)
			select (select count(*) from changed), coalesce(last.created_at, $2::timestamptz), coalesce(last.id, $3::uuid)::text
			from (values (0)) one left join lateral (select owed.created_at, owed.id from owed order by owed.created_at desc, owed.id desc limit 1) last on true`,
			most, after.at, after.id).Scan(&written, &reached.at, &reached.id)
		return written, err
	}, func() { after = reached })
	if err != nil {
		return done, fmt.Errorf("copy what messages say about the writers of their comments: %w", err)
	}
	if !within {
		return stopMovedPostWriters(ctx, pool, done, `select 'comment ' || post.id `+movedPostsOwed()+` and (post.created_at, post.id) > ($1::timestamptz, $2::uuid)
			order by post.created_at, post.id limit 1`, after.at, after.id)
	}
	within, err = movedPostWritersInBatches(ctx, pool, &done.Copied, func(tx pgx.Tx, most int) (int64, error) {
		changed, err := tx.Exec(ctx, `
			with owed as materialized (
				select attempt.comment_id, attempt.target, attempt.attempt, held.error_author, `+errorProjectsOf("held", "attempt")+` as projects,
					held.error_author is null or held.copied_project_keys is null or array_position(held.copied_project_keys, null) is not null
						or '`+EveryProjectTarget+`' = any(held.copied_project_keys) as marked `+movedAttemptsOwed()+`
				order by attempt.comment_id, attempt.target, attempt.attempt limit $1 for update of attempt
			)
			update public.comment_deliveries attempt set error_author = coalesce(attempt.error_author, owed.error_author),
				copied_project_keys = array(select distinct project from unnest(attempt.copied_project_keys || owed.projects) project
					where owed.marked or project is distinct from '`+EveryProjectTarget+`' order by project)
			from owed
			where attempt.comment_id = owed.comment_id and attempt.target = owed.target and attempt.attempt = owed.attempt`, most)
		return changed.RowsAffected(), err
	}, func() {})
	if err != nil {
		return done, fmt.Errorf("copy who wrote the errors of messages to the attempts of their comments: %w", err)
	}
	if !within {
		return stopMovedPostWriters(ctx, pool, done, `select 'attempt ' || attempt.attempt || ' of comment ' || attempt.comment_id || ' to ' || attempt.target `+movedAttemptsOwed()+`
			order by attempt.comment_id, attempt.target, attempt.attempt limit 1`)
	}
	done.Whole, err = recordMovedPostWriters(ctx, pool, `not exists (select `+movedPostsOwed()+`) and not exists (select `+movedAttemptsOwed()+`)`)
	return done, err
}

// stopMovedPostWriters opens the row of the pass and adds the name of the row that it met a limit with, which first reads.
func stopMovedPostWriters(ctx context.Context, pool *Pool, done MovedPostWriters, first string, args ...any) (MovedPostWriters, error) {
	if _, err := recordMovedPostWriters(ctx, pool, "false"); err != nil {
		return done, err
	}
	if err := pool.QueryRow(ctx, first, args...).Scan(&done.Stuck); err != nil && !errors.Is(err, pgx.ErrNoRows) && !metMovedPostWritersLimit(ctx, err) {
		return done, fmt.Errorf("read which row the pass met a time limit with: %w", err)
	}
	return done, nil
}

// movedPostWritersInBatches commits what write changes until a batch is not full, and calls committed after each one. A batch
// that meets a time limit of its statement or of a lock, or that PostgreSQL ends to break a deadlock, is tried again at half
// its size. It answers false where that happens to a single row.
func movedPostWritersInBatches(ctx context.Context, pool *Pool, copied *int64, write func(tx pgx.Tx, most int) (int64, error), committed func()) (within bool, err error) {
	for most := MovedPostWritersBatch; ; {
		written, err := movedPostWritersBatch(ctx, pool, func(tx pgx.Tx) (int64, error) { return write(tx, most) })
		switch {
		case err != nil && !metMovedPostWritersLimit(ctx, err):
			return false, err
		case err != nil && most == 1:
			return false, nil
		case err != nil:
			most /= 2
		default:
			*copied += written
			committed()
			if written < int64(most) {
				return true, nil
			}
		}
	}
}

func metMovedPostWritersLimit(ctx context.Context, err error) bool {
	return ctx.Err() == nil && ReadSQLState(err).Is(pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected, TransactionTimeout)
}

// recordMovedPostWriters closes the row MovedPostWritersStep where nothing, a condition in SQL, holds, and opens it otherwise, also
// where the condition meets a time limit. It answers whether the row is closed.
func recordMovedPostWriters(ctx context.Context, pool *Pool, nothing string) (closed bool, err error) {
	err = pool.QueryRow(ctx, `insert into public.key_fills (table_name, done_at)
		select $1::text, case when `+nothing+` then now() end
		on conflict (table_name) do update set done_at = excluded.done_at returning done_at is not null`, MovedPostWritersStep).Scan(&closed)
	if err != nil {
		if nothing != "false" && metMovedPostWritersLimit(ctx, err) {
			return recordMovedPostWriters(ctx, pool, "false")
		}
		return false, fmt.Errorf("record that every comment has what its message says about its writer: %w", err)
	}
	return closed, nil
}

// movedPostWritersBatch commits what write changes. The steps of the key fill that find the rows below a direct post, and the
// events with the text of an attempt's error, then begin again: a row that took a project from a changed comment or attempt
// before does not take the new one by itself.
func movedPostWritersBatch(ctx context.Context, pool *Pool, write func(pgx.Tx) (int64, error)) (written int64, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if written, err = write(tx); err != nil || written == 0 {
			return err
		}
		_, err := tx.Exec(ctx, `update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1::text[])`,
			[]string{MovedPostWritersStep, directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep, errorReceiptsStep("comment_deliveries")})
		return err
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}
