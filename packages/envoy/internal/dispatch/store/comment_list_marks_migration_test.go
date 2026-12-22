package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// commentListMarksVersion is the migration that marks each comment in its list
// (comment_list_marks), guards the watermarks and the marks, and enables the five comment-list
// triggers always.
const commentListMarksVersion = 20261213074229

// 20261213074229 takes SHARE ROW EXCLUSIVE on comments, comment_mentions and comment_deliveries
// before comment_watermarks, the order a comment write takes them in, and bounds its own lock wait
// below deadlock_timeout. A write that started before the migration finishes beside it:
//
//   - A comment insert holds comments while the migration waits for it, and its commit then
//     writes comment_watermarks (the deferred trigger). While the migration waits for comments it
//     holds nothing on comment_watermarks that the commit waits behind, so no cycle forms. Had it
//     locked comment_watermarks first, as its guard's create trigger does, the two would close one.
//   - A mention written before its comment is edited takes the comment tables in another order
//     than the migration's: the migration holds comments and waits for comment_mentions while the
//     edit waits for comments. The migration gives up first, applying nothing, before Postgres's
//     deadlock check runs on either side; the write commits, and the runner's next attempt applies
//     the migration. Under pgmigrate.LockTimeout's five seconds the cycle aborts one side with 40P01,
//     which the runner does not retry.
//
// In both, the write commits and the runner applies the migration. The store runs under
// production's Timeout on a fake clock: the migration sets its own 500 ms, and the runner's pause
// before its next attempt runs on the store's clock, which the test moves past once the runner has
// given up an attempt (movePastThePause). A comment insert whose commit came later than 500 ms
// after the migration began to wait makes it give up too, with no cycle, so that row does not
// read whether it gave up.
//
//nolint:paralleltest // each row swaps the default logger (captureLogs, logtest.SetDefault) to read the line pgmigrate logs when the migration gives up an attempt.
func TestMigrateCommentListMarksFinishesBesideACommentWrite(t *testing.T) {
	for _, row := range []struct {
		name string
		// first is the write's statement before the migration starts, then queued is the table the
		// migration waits for, and then the write runs next, if any, and commits.
		first, queued, next string
		cycle               bool
	}{
		{
			name:   "a comment insert",
			first:  `insert into comments (issue_key, author, body, reply_to) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Written beside the migration.', $1::uuid)`,
			queued: "comments",
		},
		{
			name:   "a mention written before its comment is edited",
			first:  `insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1::uuid, 'session:s1', 'steer', 's1')`,
			queued: "comment_mentions",
			next:   `update comments set body = 'Edited beside the migration.' where id = $1::uuid`,
			cycle:  true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			store := openMigratedTestStore(t, migrationBefore(t, commentListMarksVersion))
			fake := underLocking(store, 0)
			logs := captureLogs(t)
			var comment string
			if _, err := store.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank)
					values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
			`); err != nil {
				t.Fatalf("seed an issue: %v", err)
			}
			if err := store.Pool.QueryRow(ctx, `
				insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Seeded.')
				returning id::text
			`).Scan(&comment); err != nil {
				t.Fatalf("seed a comment: %v", err)
			}
			writer, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write: %v", err)
			}
			defer writer.Rollback(ctx)
			if _, err := writer.Exec(ctx, row.first, comment); err != nil {
				t.Fatalf("the write's first statement: %v", err)
			}
			// The runner is given the set up to this migration and not the whole set: this database
			// is seeded at the migration before it, and the later ones are no part of the cycle under
			// test. It is the runner's own path either way (Store.Migrate is migrate over every
			// embedded file), so the lock timeout, the retry and the log line it is read for are the
			// same.
			through := migrationsThrough(t, commentListMarksVersion)
			migrated := make(chan error, 1)
			go func() { migrated <- store.migrate(ctx, through) }()
			waitForQueuedLock(t, store, row.queued, "ShareRowExclusiveLock")
			var guardFirst bool
			if err := store.Pool.QueryRow(ctx, `
				select exists(select 1 from pg_locks waiting join pg_locks held on held.pid = waiting.pid
					where waiting.relation = $1::regclass and waiting.mode = 'ShareRowExclusiveLock' and not waiting.granted
					and held.relation = 'comment_watermarks'::regclass and held.granted
					and held.mode in ('ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))
			`, row.queued).Scan(&guardFirst); err != nil {
				t.Fatalf("read pg_locks: %v", err)
			}
			if guardFirst {
				t.Fatalf("the migration waits for %s while it holds comment_watermarks, which a comment write's commit takes", row.queued)
			}
			if row.next != "" {
				if _, err := writer.Exec(ctx, row.next, comment); err != nil {
					t.Fatalf("the write's next statement failed while the migration waited for %s: %v", row.queued, err)
				}
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the write while the migration waited for %s: %v", row.queued, err)
			}
			var result error
			returned := testwait.Until(t, "the runner to return or give up an attempt", func() (bool, bool) {
				select {
				case result = <-migrated:
					return true, true
				default:
					gaveUp := strings.Contains(logs.String(), "the runner tries it again")
					return false, gaveUp
				}
			})
			if row.cycle && returned {
				t.Fatalf("the runner returned (%v) without giving up the attempt the cycle holds up; logs:\n%s", result, logs.String())
			}
			if !returned {
				movePastThePause(t, fake, 1)
				result = testwait.Receive(t, "the runner to return once the write committed", migrated)
			}
			if result != nil {
				t.Fatalf("the runner should have applied 20261213074229 once the write committed, got: %v", result)
			}
			var applied bool
			if err := store.Pool.QueryRow(ctx,
				`select exists(select 1 from schema_migrations where version = $1)`, commentListMarksVersion).Scan(&applied); err != nil {
				t.Fatalf("read schema_migrations: %v", err)
			}
			if !applied {
				t.Fatal("20261213074229 was not applied by the run after the write committed")
			}
		})
	}
}
