package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// suggestionSessionLock and suggestionNameLock are the exclusive locks a session's placement and an
// item's write take, as slice 4k's dispatch_lock_session_key and dispatch_lock_item_names take them,
// on the session and the issue this file's suggestions resolve through.
const (
	suggestionSessionLock = `select pg_advisory_xact_lock(hashtext('dispatch-session-key'), hashtext('ses_race'))`
	suggestionNameLock    = `select pg_advisory_xact_lock(hashtext('dispatch-item-name'), hashtext(public.dispatch_item_name('issue', 'PRIV-9')))`
)

// TestASuggestionWrittenBesideItsTargetsWriteTakesItsKey: a write suggestion written beside, on
// another connection, the write that changes what its target resolves to takes its locks in one
// order with that write (plan ledger H96), in either order. The write is a placement of the session
// of the conversation file the suggestion names, or the insert of the issue it names, each under the
// exclusive lock its writer takes. When the write comes first, the suggestion waits on it and reads
// the target's new project; when the suggestion comes first, the write waits on it, and that write's
// own re-key or re-read (slice 4k's) then sees the committed row. A suggestion that ran past an open
// placement could commit the key of a session of no project, and one that ran past an open issue
// insert a target of no project.
//
// Control: the two shared locks taken out of dispatch_keys_of_write_suggestion fails every row: the
// suggestion runs past the open write, or the write runs past the open suggestion.
func TestASuggestionWrittenBesideItsTargetsWriteTakesItsKey(t *testing.T) {
	t.Parallel()
	const (
		suggestFile = `insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			select 'issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'document', id::text, null
			from artifacts where ref_key = 'agent/ses_race/file'`
		suggestIssue = `insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'issue', 'PRIV-9', 'PRIV-9')`
		place  = `update agent_sessions set project_key = 'PRIV' where id = 'ses_race'`
		create = `insert into issues (key, project_key, number, title, created_by, rank)
			values ('PRIV-9', 'PRIV', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`
	)
	for _, row := range []struct {
		name      string
		open      []string
		second    []string
		where     string
		want      []string
		writeLast bool
	}{
		{"the placement first", []string{suggestionSessionLock, place}, []string{suggestFile}, `suggested_kind = 'document'`, []string{"PUB", "PRIV"}, false},
		{"the suggestion first, beside a placement", []string{suggestFile}, []string{suggestionSessionLock, place}, "", nil, true},
		{"the issue's insert first", []string{suggestionNameLock, create}, []string{suggestIssue}, `suggested_id = 'PRIV-9'`, []string{"PUB", "PRIV"}, false},
		{"the suggestion first, beside the issue's insert", []string{suggestIssue}, []string{suggestionNameLock, create}, "", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the projects, the issue, the session and its file",
				`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
					values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
				`insert into agent_sessions (id) values ('ses_race')`,
				`insert into artifacts (session_id, slug, name, kind, created_by)
					values ('ses_race', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')`)

			open, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the open transaction: %v", err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			var openPID int
			if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&openPID); err != nil {
				t.Fatalf("read the open transaction's backend: %v", err)
			}
			keyExec(t, ctx, open, "the open transaction's statements", row.open...)

			done := make(chan error, 1)
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				for _, statement := range row.second {
					if _, err := tx.Exec(ctx, statement); err != nil {
						done <- fmt.Errorf("%w\n%s", err, statement)
						return
					}
				}
				done <- tx.Commit(ctx)
			}()
			ranPast := false
			waitErr := testwait.Until(t, "the second transaction to finish or to wait on the open one", func() (error, bool) {
				select {
				case err := <-done:
					ranPast = true
					return err, true
				default:
				}
				var waiting bool
				err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, openPID).Scan(&waiting)
				return err, err != nil || waiting
			})
			if waitErr != nil {
				t.Fatalf("the second transaction, or the read of what it waits on: %v", waitErr)
			}
			if ranPast {
				if row.writeLast {
					t.Errorf("%s: the write finished while the suggestion was open, so it took no lock the suggestion holds, and its re-key or re-read can run before the suggestion commits", row.name)
				} else {
					t.Errorf("%s: the suggestion finished while the write was open, so it read its target before the write committed", row.name)
				}
			}
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit the open transaction: %v", err)
			}
			if !ranPast {
				if err := testwait.Receive(t, "the second transaction to finish once the open one commits", done); err != nil {
					t.Fatalf("the second transaction: %v", err)
				}
			}
			if row.want != nil {
				if got := readKeys(t, ctx, database.Pool, "write_suggestions", row.where, []string{"project_key", "target_project_key"}); !slices.Equal(got, row.want) {
					t.Errorf("%s: the suggestion holds the keys %v, want %v, its target's project once the write committed", row.name, got, row.want)
				}
			}
		})
	}
}
