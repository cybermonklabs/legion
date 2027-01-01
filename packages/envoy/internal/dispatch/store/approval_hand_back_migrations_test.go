package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/testwait"
)

func waitForQueuedLock(t *testing.T, store *Store, key int64, relation, mode string) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, fmt.Sprintf("the runner's backend to queue for %s's %s", relation, mode), func() (uint32, bool) {
		var pid int32
		if err := store.Pool.QueryRow(ctx, `
			select coalesce((select pid from pg_locks where relation = $2::regclass and mode = $3 and not granted
				and database = (select oid from pg_database where datname = current_database())
				and pid in (`+runnerBackend+`) limit 1), 0)
		`, key, relation, mode).Scan(&pid); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		return uint32(pid), pid != 0
	})
}

func TestMigrate0064To0066RecordApprovalHandBacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 63)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
		insert into asks (issue_key, author, question, options, kind, approval)
			values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 7)?',
				'[{"label":"Approve"},{"label":"Request changes"}]', 'approval',
				'{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":7}');
	`); err != nil {
		t.Fatalf("seed pre-0064 approval ask: %v", err)
	}
	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		update asks set approval = jsonb_set(approval, '{requested_version}', '6'::jsonb)
		where kind = 'approval' and question = 'Approve spec.md (version 7)?'
	`); err != nil {
		t.Fatalf("store the wrong approval request version: %v", err)
	}
	var requestedVersion *int
	if err := store.Pool.QueryRow(ctx, `
		select (approval->>'requested_version')::integer
		from asks where kind = 'approval'
	`).Scan(&requestedVersion); err != nil {
		t.Fatalf("read migrated requested version: %v", err)
	}
	if requestedVersion == nil || *requestedVersion != 7 {
		t.Fatalf("migrated requested_version = %v, want 7", requestedVersion)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, options, kind, approval)
		values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 8)?',
			'[{"label":"Approve"},{"label":"Request changes"}]', 'approval',
			'{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":8}')
	`); err != nil {
		t.Fatalf("older approval insert: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		select (approval->>'requested_version')::integer
		from asks where question = 'Approve spec.md (version 8)?'
	`).Scan(&requestedVersion); err != nil {
		t.Fatalf("read older approval insert: %v", err)
	}
	if requestedVersion == nil || *requestedVersion != 8 {
		t.Fatalf("older requested_version = %v, want 8", requestedVersion)
	}
	for _, requested := range []string{"0", "8.5", `"8"`, "9", "10000000000"} {
		_, err := store.Pool.Exec(ctx, `
			insert into asks (issue_key, author, question, options, kind, approval)
			values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 8)?',
				'[{"label":"Approve"},{"label":"Request changes"}]', 'approval',
				jsonb_build_object(
					'artifact_id', '7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b',
					'name', 'spec.md',
					'version', 8,
					'requested_version', $1::jsonb
				)
			)
		`, requested)
		state := ReadSQLState(err)
		if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "asks_approval_kind_check" {
			t.Fatalf("requested_version %s error = %v, want asks_approval_kind_check", requested, err)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, options, kind, approval)
		values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 8)?',
			'[{"label":"Approve"},{"label":"Request changes"}]', 'approval',
			'{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":8,"requested_version":8}')
	`); err != nil {
		t.Fatalf("approval with requested_version: %v", err)
	}
	var handedBack *string
	if err := store.Pool.QueryRow(ctx, `
		select handed_back_reply_id::text from asks where question = 'Approve spec.md (version 7)?'
	`).Scan(&handedBack); err != nil || handedBack != nil {
		t.Fatalf("migrated handed_back_reply_id = %v (%v), want null", handedBack, err)
	}
	var replyID string
	if err := store.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Why?')
		returning id::text
	`).Scan(&replyID); err != nil {
		t.Fatalf("seed reply: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		update asks set handed_back_reply_id = $1 where question = 'Approve spec.md (version 7)?'
	`, replyID); err != nil {
		t.Fatalf("record a hand-back on an approval ask: %v", err)
	}
	for _, refused := range []struct {
		name, sql, code, constraint string
	}{
		{"a question ask", `insert into asks (issue_key, author, question, handed_back_reply_id)
			values ('CORE-1', '{"kind":"session","id":"s"}', 'Which?', '` + replyID + `')`,
			pgerrcode.CheckViolation, "asks_handed_back_reply_approval"},
		{"a reply that does not exist", `update asks set handed_back_reply_id = gen_random_uuid()
			where question = 'Approve spec.md (version 7)?'`,
			pgerrcode.ForeignKeyViolation, "asks_handed_back_reply_id_fkey"},
	} {
		_, err := store.Pool.Exec(ctx, refused.sql)
		state := ReadSQLState(err)
		if !state.Is(refused.code) || state.PgError().ConstraintName != refused.constraint {
			t.Fatalf("handed_back_reply_id on %s: error = %v, want %s", refused.name, err, refused.constraint)
		}
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var first, second time.Time
	const insertComment = `insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning created_at`
	if err := tx.QueryRow(ctx, insertComment, "First.").Scan(&first); err != nil {
		t.Fatalf("insert the first comment: %v", err)
	}
	if err := tx.QueryRow(ctx, insertComment, "Second.").Scan(&second); err != nil {
		t.Fatalf("insert the second comment: %v", err)
	}
	if !second.After(first) {
		t.Fatalf("comments inserted in one transaction: created_at %s then %s, want the second later", first, second)
	}
}

//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the line pgmigrate logs when 0066 gives up its first attempt.
func TestMigrate0066GivesUpBeforeACommentWriteThatWritesAsksDeadlocks(t *testing.T) {
	ctx := context.Background()
	store := openMigratedTestStore(t, 65)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	var askID string
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
	`); err != nil {
		t.Fatalf("seed an issue: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question)
		values ('CORE-1', '{"kind":"session","id":"s"}', 'Ship it?')
		returning id::text
	`).Scan(&askID); err != nil {
		t.Fatalf("seed an ask: %v", err)
	}
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comment write: %v", err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `
		insert into comments (issue_key, author, body, ask_id, turn)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Not yet.', $1, 'agent')
	`, askID); err != nil {
		t.Fatalf("insert the reply: %v", err)
	}
	through0066 := migrationsThrough(t, 66)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, through0066) }()
	waitForQueuedLock(t, store, migrationLockKey, "comments", "ShareRowExclusiveLock")
	if _, err := writer.Exec(ctx, `update asks set urgency = 'high' where id = $1`, askID); err != nil {
		t.Fatalf("the comment write's ask update failed while 0066 waited for comments: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the comment write: %v", err)
	}
	movePastThePause(t, fake, 1)
	if err := testwait.Receive(t, "the runner to return once the comment write ended", migrated); err != nil {
		t.Fatalf("the runner should have applied 0066 on a later attempt once the comment write ended, got: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "the runner tries it again") || !strings.Contains(out, "migration=0066_asks_handed_back_reply_fkey.up.sql") || !strings.Contains(out, "attempt=1") {
		t.Fatalf("0066 should have given up at its own lock timeout on its first attempt; logs:\n%s", out)
	}
	var applied bool
	if err := store.Pool.QueryRow(ctx, `select exists(select 1 from schema_migrations where version = 66)`).Scan(&applied); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !applied {
		t.Fatal("0066 was not applied by the run after the comment write ended")
	}
}
