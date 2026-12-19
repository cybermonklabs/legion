package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestAFileWrittenBesideItsSessionsPlacementTakesTheNewKey: a conversation file and a version of an
// earlier file of session ses_race, written in one transaction beside the session's placement into
// PRIV on another connection, both hold PRIV once both commit, in either order: when the writes come
// first, the placement waits on them (the session's key lock, dispatch_lock_session_key against
// dispatch_share_session_key) and re-keys them; when the placement comes first, the writes wait on
// it and read the new key. A row that committed session:ses_race instead would stay readable by
// every full member after the session went into a private project.
//
// Control: dispatch_share_session_key made to take no lock fails both orders at the new file's
// keys: the placement runs past the open insert, or the insert reads the key the open placement
// replaces. The version keeps passing, since its trigger's `for key share` read of the earlier file
// and the placement's update of that file serialize the two without the session-key lock.
func TestAFileWrittenBesideItsSessionsPlacementTakesTheNewKey(t *testing.T) {
	t.Parallel()
	writes := []string{
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_race', 'new', 'new', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'one', '[]' from artifacts where ref_key = 'agent/ses_race/old'`,
	}
	const place = `update agent_sessions set project_key = 'PRIV' where id = 'ses_race'`
	for _, order := range []string{"the writes first", "the placement first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the project, the session and its earlier file",
				`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
				`insert into agent_sessions (id) values ('ses_race')`,
				`insert into artifacts (session_id, slug, name, kind, created_by)
					values ('ses_race', 'old', 'old', 'doc', '{"kind":"user","id":"alice"}')`)
			first, second := writes, []string{place}
			if order == "the placement first" {
				first, second = second, first
			}
			open, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", order, err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			var openPID int
			if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&openPID); err != nil {
				t.Fatalf("read the open transaction's backend: %v", err)
			}
			keyExec(t, ctx, open, "the open transaction's statements", first...)

			done := make(chan error, 1)
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				for _, statement := range second {
					if _, err := tx.Exec(ctx, statement); err != nil {
						done <- fmt.Errorf("%w\n%s", err, statement)
						return
					}
				}
				done <- tx.Commit(ctx)
			}()
			received := false
			waitErr := testwait.Until(t, "the second transaction to finish or to wait on the open one", func() (error, bool) {
				select {
				case err := <-done:
					received = true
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
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit the open transaction: %v", err)
			}
			if !received {
				if err := testwait.Receive(t, "the second transaction to finish once the open one commits", done); err != nil {
					t.Fatalf("the second transaction: %v", err)
				}
			}
			want := []string{"PRIV", keyNull, keyNull}
			if got := readKeys(t, ctx, database.Pool, "artifacts", "ref_key = 'agent/ses_race/new'", []string{"subject_project", "owner", "parties"}); !slices.Equal(got, want) {
				t.Errorf("%s: the file written beside the placement holds the keys %v, want %v", order, got, want)
			}
			if got := readKeys(t, ctx, database.Pool, "artifact_versions", "artifact_id = (select id from artifacts where ref_key = 'agent/ses_race/old')", []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
				t.Errorf("%s: the version written beside the placement holds the keys %v, want %v", order, got, want)
			}
			checkCensusOf(t, ctx, database, order, "artifacts", "artifact_versions")
		})
	}
}

// seedSessionFile writes project PRIV, session ses_lock of no project and a conversation file of
// it, and a live process of an earlier build (registerFleetProcess), so an owner lock takes its
// owners' rows beside their advisory locks (lockOwnerRows); it answers the file's id.
func seedSessionFile(t *testing.T, ctx context.Context, database *Store) string {
	t.Helper()
	keyExec(t, ctx, database.Pool, "seed the project, the session and its file",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
		`insert into agent_sessions (id) values ('ses_lock')`,
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_lock', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')`)
	registerFleetProcess(t, database, 0, 0)
	var file string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = 'agent/ses_lock/file'`).Scan(&file); err != nil {
		t.Fatalf("read the file's id: %v", err)
	}
	return file
}

// TestAnOwnerLockOnAConversationFileTakesItsSessionKeyFirst: a writer that takes a conversation
// file as its owner beside an earlier build (LockOwner, which then takes the file's row) and then
// writes a version of it, while the file's session is placed into PRIV on another connection,
// commits, and so does the placement, and the file and the version hold PRIV. The placement waits
// on the writer's shared session key lock, which lockOwnerRows took before the row, rather than
// on the row while the writer's key trigger waits on its exclusive one.
//
// Control: the artifact's before statement removed from the waiting levels (beforeRows of
// ownerLockExclusive and ownerLockShared) fails it at the placement's or the write's error: the two
// deadlock, and Postgres aborts one with 40P01.
func TestAnOwnerLockOnAConversationFileTakesItsSessionKeyFirst(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	file := seedSessionFile(t, ctx, database)
	owner := ArtifactOwner(file)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if err := LockOwner(ctx, writer, owner); err != nil {
		t.Fatalf("lock the file as the writer's owner: %v", err)
	}
	if !ownerRowHeld(t, database, owner) {
		t.Fatal("the writer holds no row of the file, so this test reads no owner row lock")
	}
	placed := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			placed <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `update agent_sessions set project_key = 'PRIV' where id = 'ses_lock'`); err != nil {
			placed <- err
			return
		}
		placed <- tx.Commit(ctx)
	}()
	writerPID := writer.Conn().PgConn().PID()
	if err := testwait.Until(t, "the placement to queue behind the writer", func() (error, bool) {
		select {
		case err := <-placed:
			return fmt.Errorf("the placement ended before it waited on the writer: %v", err), true
		default:
		}
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`, int32(writerPID)).Scan(&waiting)
		return err, err != nil || waiting
	}); err != nil {
		t.Fatalf("the placement beside the writer: %v", err)
	}
	if _, err := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, 'one', '[]')`, file); err != nil {
		t.Fatalf("the writer's version of the file, beside the placement: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the placement to finish once the writer commits", placed); err != nil {
		t.Fatalf("the placement beside the writer: %v", err)
	}
	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "artifacts", "id = '"+file+"'", []string{"subject_project", "owner", "parties"}); !slices.Equal(got, want) {
		t.Errorf("the file holds the keys %v, want %v", got, want)
	}
	if got := readKeys(t, ctx, database.Pool, "artifact_versions", "artifact_id = '"+file+"'", []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
		t.Errorf("the version holds the keys %v, want %v", got, want)
	}
}

// TestTheOwnerLockThatSkipsLeavesOutAFileWhoseSessionIsBeingPlaced: beside an earlier build, an
// owner lock that skips (TryLockOwners) leaves out a conversation file whose session's key lock a
// placement holds exclusive, and takes no row of it, without waiting; it takes the file once the
// placement ends. Any row it wrote under the file would wait on that lock in its key trigger while
// holding the file's row, which the placement's re-key of the file waits on.
//
// Control: ownerRowsArtifactsTry made to try no session key lock fails it at the first assertion:
// the file is taken, and its row held.
func TestTheOwnerLockThatSkipsLeavesOutAFileWhoseSessionIsBeingPlaced(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	file := seedSessionFile(t, ctx, database)
	owner := ArtifactOwner(file)
	placement, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the placement: %v", err)
	}
	defer func() { _ = placement.Rollback(context.Background()) }()
	// The lock a placement takes before its row (dispatch_lock_session_key), held before it
	// re-keys the file.
	if _, err := placement.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-session-key'), hashtext('ses_lock'))`); err != nil {
		t.Fatalf("take the session's key lock as a placement does: %v", err)
	}
	try := func(after string) []Owner {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the pass: %v", after, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		taken, err := TryLockOwners(ctx, tx, owner)
		if err != nil {
			t.Fatalf("%s: TryLockOwners: %v", after, err)
		}
		if held := ownerRowHeld(t, database, owner); held != (len(taken) == 1) {
			t.Errorf("%s: the pass took %v and holds the file's row: %t", after, lockKeys(taken), held)
		}
		return taken
	}
	if taken := try("while the placement holds the session's key"); len(taken) != 0 {
		t.Errorf("while the placement holds the session's key, the pass took %v, want the file left out", lockKeys(taken))
	}
	if err := placement.Rollback(ctx); err != nil {
		t.Fatalf("end the placement: %v", err)
	}
	if taken := try("after the placement"); len(taken) != 1 {
		t.Errorf("after the placement, the pass took %v, want the file", lockKeys(taken))
	}
}
