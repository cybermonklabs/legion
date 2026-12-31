package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MovedPostWritersBatch is the most rows that one transaction of CopyMovedPostWriters writes.
const MovedPostWritersBatch = 500

// missingWriterFacts is true where a message knows something about its writer or its recipient that its comment lacks.
func missingWriterFacts(message, comment string) string {
	var missing []string
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, "messages") {
		if strings.HasPrefix(column.Name, "writer_") || strings.HasPrefix(column.Name, "recipient_") {
			missing = append(missing, fmt.Sprintf("%[1]s.%[3]s is not null and %[2]s.%[3]s is distinct from %[1]s.%[3]s", message, comment, column.Name))
		}
	}
	return "(" + strings.Join(missing, " or ") + ")"
}

func movedPostsOwed() string {
	return `from public.comments post join public.messages sent on sent.id = post.id
		where post.direct_session_id is not null and not (` + RowSecurityClasses.unfilledRow("messages", "sent") + `) and ` + missingWriterFacts("sent", "post")
}

// movedAttemptsOwed finds the attempts that lack the author of their error, or a project or the mark of an unknown author that
// the message's attempt holds.
const movedAttemptsOwed = `from public.comment_deliveries attempt
		join public.message_deliveries held on held.message_id = attempt.comment_id and held.attempt = attempt.attempt and held.error = attempt.error
		join public.messages sent on sent.id = held.message_id and sent.target = attempt.target
		where (attempt.error_author is null and held.error_author is not null
			or not array_remove(held.copied_project_keys, null) <@ coalesce(attempt.copied_project_keys, '{}'))`

// CopyMovedPostWriters gives each direct post that was made from a message, and each attempt of one, what the message and its
// attempt say about who wrote them. The stamp of a comment does that for each post written after it, so only the older ones
// are left. It answers how many rows it wrote, and whether moved_post_writers_copy says done: no message, and no attempt of
// one, knows something that its comment or its attempt lacks, and every message has its comment. caught_up says the first half
// alone, for the last step of the direct posts: a message copied later gives its comment everything at once.
//
// An attempt that the key fill marked for want of an author loses the mark once the message's attempt names one, unless that
// attempt is marked itself or still has a key to get.
//
// It looks at each release and commits in batches. A run that stops leaves done false and the rest to the next one.
func CopyMovedPostWriters(ctx context.Context, pool *Pool) (copied int64, done bool, err error) {
	var after struct {
		at time.Time
		id string
	}
	after.id = "00000000-0000-0000-0000-000000000000"
	for {
		written, err := movedPostWritersBatch(ctx, pool, func(tx pgx.Tx) (written int64, err error) {
			err = tx.QueryRow(ctx, `
				with owed as materialized (
					select post.id, post.created_at `+movedPostsOwed()+` and (post.created_at, post.id) > ($2::timestamptz, $3::uuid)
					order by post.created_at, post.id limit $1 for update of post
				), changed as (
					update public.comments post set writer_recorded = null from owed where post.id = owed.id returning 1
				)
				select (select count(*) from changed), coalesce(last.created_at, $2::timestamptz), coalesce(last.id, $3::uuid)::text
				from (values (0)) one left join lateral (select owed.created_at, owed.id from owed order by owed.created_at desc, owed.id desc limit 1) last on true`,
				MovedPostWritersBatch, after.at, after.id).Scan(&written, &after.at, &after.id)
			return written, err
		})
		copied += written
		if err != nil {
			return copied, false, fmt.Errorf("copy what messages say about the writers of their comments: %w", err)
		}
		if written < MovedPostWritersBatch {
			break
		}
	}
	for {
		written, err := movedPostWritersBatch(ctx, pool, func(tx pgx.Tx) (int64, error) {
			changed, err := tx.Exec(ctx, `
				with owed as materialized (
					select attempt.comment_id, attempt.target, attempt.attempt, held.error_author, array_remove(held.copied_project_keys, null) as projects,
						held.error_author is null or held.copied_project_keys is null or array_position(held.copied_project_keys, null) is not null
							or '`+EveryProjectTarget+`' = any(held.copied_project_keys) as marked `+movedAttemptsOwed+`
					order by attempt.comment_id, attempt.target, attempt.attempt limit $1 for update of attempt
				)
				update public.comment_deliveries attempt set error_author = coalesce(attempt.error_author, owed.error_author),
					copied_project_keys = array(select distinct project from unnest(attempt.copied_project_keys || owed.projects) project
						where owed.marked or project is distinct from '`+EveryProjectTarget+`' order by project)
				from owed
				where attempt.comment_id = owed.comment_id and attempt.target = owed.target and attempt.attempt = owed.attempt`, MovedPostWritersBatch)
			return changed.RowsAffected(), err
		})
		copied += written
		if err != nil {
			return copied, false, fmt.Errorf("copy who wrote the errors of messages to the attempts of their comments: %w", err)
		}
		if written < MovedPostWritersBatch {
			break
		}
	}
	moved, err := everyMessageHasItsComment(ctx, pool)
	if err != nil {
		return copied, false, err
	}
	if err := pool.QueryRow(ctx, `update public.moved_post_writers_copy set caught_up = stands.whole, done = stands.whole and $1
		from (select not exists (select `+movedPostsOwed()+`) and not exists (select `+movedAttemptsOwed+`) as whole) stands
		returning done`, moved).Scan(&done); err != nil {
		return copied, false, fmt.Errorf("record whether every comment has what its message says about its writer: %w", err)
	}
	return copied, done, nil
}

// movedPostWritersBatch commits what write changes. The steps of the key fill that find the rows below a direct post, and the
// events with the text of an attempt's error, then begin again: a row that took a project from a changed comment or attempt
// before does not take the new one by itself.
func movedPostWritersBatch(ctx context.Context, pool *Pool, write func(pgx.Tx) (int64, error)) (written int64, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if written, err = write(tx); err != nil || written == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `update public.moved_post_writers_copy set done = false, caught_up = false where done or caught_up`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1::text[])`,
			[]string{directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep, errorReceiptsStep("comment_deliveries")})
		return err
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// everyMessageHasItsComment reads the record of the copy that makes the comments, which a database has once the release that
// stores messages as comments has migrated it.
func everyMessageHasItsComment(ctx context.Context, pool *Pool) (done bool, err error) {
	var recorded bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.moved_posts_copy') is not null`).Scan(&recorded); err != nil {
		return false, fmt.Errorf("look for the record of the messages' copy: %w", err)
	}
	if !recorded {
		return false, nil
	}
	if err := pool.QueryRow(ctx, `select exists (select from public.moved_posts_copy where done)`).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether every message has its comment: %w", err)
	}
	return done, nil
}
