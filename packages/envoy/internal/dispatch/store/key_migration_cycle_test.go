package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// keyHandoffsVersion is the version of the handoffs key migration, which adds a foreign key from
// handoffs to issues and so sets its own lock_timeout and locks issues first.
const keyHandoffsVersion = 20261217062953

// TestAKeyMigrationGivesUpBeforeAHandoffWriteThatWritesIssuesDeadlocks: a key migration that adds a
// foreign key bounds its own lock wait below deadlock_timeout, so a request that takes the child
// and then issues, the other order from the migration's, never meets a deadlock. A handoff write
// inserts its row, which holds handoffs, and then its event updates the issue. The handoffs key
// migration, run beside it, sets its 500 ms lock_timeout, takes issues SHARE ROW EXCLUSIVE, and
// queues for handoffs' ACCESS EXCLUSIVE behind the write; the write's update of the issue then
// queues behind the migration's lock of issues, which closes the cycle. The migration gives up
// first, applying nothing, before Postgres's deadlock check runs on either side: the write's
// update goes through and commits, and the runner's next attempt applies the migration. Under the
// runner's five-second bound that cycle aborts one side with 40P01, which the runner does not
// retry (pgmigrate's lockNotAvailable is 55P03 alone).
//
// The store runs under production's Timeout on a fake clock, as
// TestMigrate0066GivesUpBeforeACommentWriteThatWritesAsksDeadlocks does: the migration sets its
// own 500 ms, and the runner's pause before its next attempt runs on the store's clock, which the
// test moves past once the runner has armed it and the write has committed. The wait for that
// pause also watches the runner's result (movePastThePauseOrFail): a runner that returned first,
// with an error it does not retry, fails the test at once.
//
// Control: the handoffs key migration without its `set local lock_timeout = '500ms'` fails it in
// seconds. Postgres runs its deadlock check in the backend that began to wait first, the
// migration's, about 1 s after it began, and aborts it with 40P01 once the write's update has
// closed the cycle; the runner returns that error, and the wait for the pause fails naming it. Where
// the write's update comes after the migration's check, the write's own check aborts it instead, and
// the test fails at that update.
func TestAKeyMigrationGivesUpBeforeAHandoffWriteThatWritesIssuesDeadlocks(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault) to read the line pgmigrate logs when the handoffs key migration gives up its first attempt.
	ctx := context.Background()
	store := openMigratedTestStore(t, keyHandoffsVersion-1)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	keyExec(t, ctx, store.Pool, "seed a project and an issue",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the handoff write: %v", err)
	}
	defer writer.Rollback(ctx)
	keyExec(t, ctx, writer, "insert the handoff",
		`insert into handoffs (issue_key, phase, version, body, author)
			values ('PUB-1', 'planner', 1, 'Over to you.', '{"kind":"session","id":"ses_planner"}')`)

	// The runner is given the set up to the handoffs key migration, the one under test: the
	// migrations after it are not this test's, and the runner's path, its lock timeout, its retry
	// and the line it logs are the same either way.
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, migrationsThrough(t, keyHandoffsVersion)) }()
	waitForQueuedLock(t, store, "handoffs", "AccessExclusiveLock")
	if _, err := writer.Exec(ctx, `update issues set title = 'Handed off' where key = 'PUB-1'`); err != nil {
		t.Fatalf("the handoff write's issue update failed while the key migration waited for handoffs: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the handoff write: %v", err)
	}
	movePastThePauseOrFail(t, fake, 1, migrated)
	if err := testwait.Receive(t, "the runner to return once the handoff write ended", migrated); err != nil {
		t.Fatalf("the runner should have applied the handoffs key migration on a later attempt once the handoff write ended, got: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "the runner tries it again") || !strings.Contains(out, "migration=20261217062953_rls_key_handoffs.up.sql") || !strings.Contains(out, "attempt=1") {
		t.Fatalf("the handoffs key migration should have given up at its own lock timeout on its first attempt; logs:\n%s", out)
	}
	var applied bool
	if err := store.Pool.QueryRow(ctx, `select exists(select 1 from schema_migrations where version = $1)`, keyHandoffsVersion).Scan(&applied); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !applied {
		t.Fatal("the handoffs key migration was not applied by the run after the handoff write ended")
	}
}
