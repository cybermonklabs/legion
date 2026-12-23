package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const graphProjectionsVersion = 20261109022248

// 20261109022248 bounds its own lock wait below deadlock_timeout. It holds document_blocks while
// it waits for comments, and a comment write that goes on to write document_blocks closes a cycle
// with it - acceptComment reads comments first (api/comment_actions.go's lockedComment) and writes
// document_blocks through AcceptSuggestion's version. The migration gives up first, applying
// nothing, before Postgres's deadlock check runs on either side: the write commits, and the
// runner's next attempt applies the migration. Under the runner's five-second bound that cycle
// aborts one side with 40P01, which the runner does not retry.
//
// The store runs under production's Timeout on a fake clock: 20261109022248 sets its own 500 ms,
// and the runner's pause before its next attempt runs on the store's clock, which the test moves
// past once the runner has armed it (movePastThePause) and the write has committed.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the line pgmigrate logs when 20261109022248 gives up its first attempt.
func TestMigrateGraphProjectionsGivesUpBeforeACommentWriteThatWritesBlocksDeadlocks(t *testing.T) {
	ctx := context.Background()
	store := openMigratedTestStore(t, graphStoreVersion)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	var comment, artifact string
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
	`); err != nil {
		t.Fatalf("seed an issue: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifact); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Accept it.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("seed the comment: %v", err)
	}
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comment write: %v", err)
	}
	defer writer.Rollback(ctx)
	var held string
	if err := writer.QueryRow(ctx, `select id::text from comments where id = $1::uuid for update`, comment).Scan(&held); err != nil {
		t.Fatalf("take the comment's row: %v", err)
	}
	through := migrationsThrough(t, graphProjectionsVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, through) }()
	waitForQueuedLock(t, store, "comments", "AccessExclusiveLock")
	if _, err := writer.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'b1', 'CORE-1/spec#b1', 'paragraph', '', 'Accepted.', 1, now())
	`, artifact); err != nil {
		t.Fatalf("the comment write's block write failed while the migration waited for comments: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the comment write: %v", err)
	}
	movePastThePause(t, fake, 1)
	if err := testwait.Receive(t, "the runner to return once the comment write ended", migrated); err != nil {
		t.Fatalf("the runner should have applied 20261109022248 on a later attempt once the comment write ended, got: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "the runner tries it again") ||
		!strings.Contains(out, "migration=20261109022248_graph_projections.up.sql") || !strings.Contains(out, "attempt=1") {
		t.Fatalf("20261109022248 should have given up at its own lock timeout on its first attempt; logs:\n%s", out)
	}
	var applied bool
	if err := store.Pool.QueryRow(ctx,
		`select exists(select 1 from schema_migrations where version = $1)`, graphProjectionsVersion).Scan(&applied); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !applied {
		t.Fatal("20261109022248 was not applied by the run after the comment write ended")
	}
}
