package store

import (
	"context"
	"fmt"
	"slices"
	"sync"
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

// TestAMoveAfterASuggestionThatWaitedOnItsIssuesInsertTakesItsKey: a suggestion written while the
// insert of the issue it names is still open waits for that insert, then holds the committed issue
// for key share, so a move of the issue that follows takes the suggestion's key with it, in either
// order of the suggestion's commit and the move. That is why dispatch_keys_of_write_suggestion takes
// its shared name and session locks before its issues' for key share: taken after, the for key
// share runs while the insert is open, finds no issue and locks nothing, the suggestion waits on
// the name lock, reads the committed project and holds no lock on the issue, and a move that
// commits before the suggestion re-keys only the committed rows and leaves the suggestion on the
// old project.
//
// Rows: the move begins while the suggestion is still open, and must wait for it; or the suggestion
// commits first and the move re-keys its committed row. Either way the suggestion ends on the
// issue's new project.
//
// Controls: the for key share put back before the two shared locks fails the first row, the move
// finishing while the suggestion is open and the suggestion keeping PRIV; the two shared locks
// taken out fail both rows at once, the suggestion's insert finishing while the issue's is open.
func TestAMoveAfterASuggestionThatWaitedOnItsIssuesInsertTakesItsKey(t *testing.T) {
	t.Parallel()
	const (
		suggest = `insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'issue', 'PRIV-9', 'PRIV-9')`
		create = `insert into issues (key, project_key, number, title, created_by, rank)
			values ('PRIV-9', 'PRIV', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`
		move = `update issues set project_key = 'MOVE' where key = 'PRIV-9'`
	)
	for _, row := range []struct {
		name          string
		moveWhileOpen bool
	}{
		{"the move while the suggestion is open", true},
		{"the suggestion commits before the move", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the projects and the source issue",
				`insert into projects (key, name, default_assignee)
					values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice'), ('MOVE', 'Moved', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
					values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`)

			insert, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the issue's insert: %v", err)
			}
			defer func() { _ = insert.Rollback(context.Background()) }()
			var insertPID int
			if err := insert.QueryRow(ctx, `select pg_backend_pid()`).Scan(&insertPID); err != nil {
				t.Fatalf("read the insert's backend: %v", err)
			}
			keyExec(t, ctx, insert, "the issue's insert under its name lock", suggestionNameLock, create)

			suggestionPID := make(chan int, 1)
			written := make(chan error, 1)
			release := make(chan struct{})
			// letGo ends the suggestion's wait. It runs on every way out of the row: a row that fails
			// before it lets the suggestion go leaves the goroutine holding its connection, and the
			// store's cleanup waits for every connection to come back (openDatabaseCopy), so the cleanup
			// below, registered after the store's and so run before it, lets it go first.
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			committed := make(chan error, 1)
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					written <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				var pid int
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
					written <- err
					return
				}
				suggestionPID <- pid
				if _, err := tx.Exec(ctx, suggest); err != nil {
					written <- err
					return
				}
				written <- nil
				select {
				case <-release:
				case <-ctx.Done():
					committed <- ctx.Err()
					return
				}
				committed <- tx.Commit(ctx)
			}()
			pid := testwait.Receive(t, "the suggestion's backend", suggestionPID)
			blockedBy := func(waiter, holder int) bool {
				var blocked bool
				if err := database.Pool.QueryRow(ctx, `select $2 = any(pg_blocking_pids($1))`, waiter, holder).Scan(&blocked); err != nil {
					t.Fatalf("read what %d waits on: %v", waiter, err)
				}
				return blocked
			}
			// The wait also watches the suggestion's insert, so a suggestion that takes no lock the
			// issue's insert holds fails the row at once rather than at the binary's deadline.
			var wroteEarly error
			ranPast := testwait.Until(t, "the suggestion to wait on the open insert, or its insert to finish", func() (bool, bool) {
				select {
				case wroteEarly = <-written:
					return true, true
				default:
				}
				return false, blockedBy(pid, insertPID)
			})
			if ranPast {
				t.Fatalf("the suggestion's insert finished while the issue's insert was open (%v): it took no lock the insert holds, so it read its target before the issue existed", wroteEarly)
			}
			if err := insert.Commit(ctx); err != nil {
				t.Fatalf("commit the issue's insert: %v", err)
			}
			if err := testwait.Receive(t, "the suggestion's insert to finish once the issue's insert commits", written); err != nil {
				t.Fatalf("the suggestion's insert: %v", err)
			}

			if !row.moveWhileOpen {
				letGo()
				if err := testwait.Receive(t, "the suggestion to commit", committed); err != nil {
					t.Fatalf("commit the suggestion: %v", err)
				}
				keyExec(t, ctx, database.Pool, "move the issue after the suggestion committed", move)
			} else {
				moved := make(chan error, 1)
				go func() {
					_, err := database.Pool.Exec(ctx, move)
					moved <- err
				}()
				var movedErr error
				ranPast := false
				testwait.Until(t, "the move to wait on the open suggestion or to finish", func() (string, bool) {
					select {
					case movedErr = <-moved:
						ranPast = true
						return "the move finished", true
					default:
					}
					var waiting bool
					if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, pid).Scan(&waiting); err != nil {
						t.Fatalf("read what waits on the suggestion: %v", err)
					}
					return "the move neither waits nor has finished", waiting
				})
				if ranPast {
					t.Errorf("the move finished while the suggestion was open (%v): the suggestion held no lock on the issue it read, so the move's re-key could not see its row", movedErr)
				}
				letGo()
				if err := testwait.Receive(t, "the suggestion to commit", committed); err != nil {
					t.Fatalf("commit the suggestion: %v", err)
				}
				if !ranPast {
					if err := testwait.Receive(t, "the move to finish once the suggestion commits", moved); err != nil {
						t.Fatalf("the move: %v", err)
					}
				}
			}
			if got := readKeys(t, ctx, database.Pool, "write_suggestions", `suggested_id = 'PRIV-9'`, []string{"project_key", "target_project_key"}); !slices.Equal(got, []string{"PUB", "MOVE"}) {
				t.Errorf("%s: the suggestion holds the keys %v, want [PUB MOVE]: the issue it names was moved to MOVE after it read PRIV", row.name, got)
			}
		})
	}
}
