package lockstep

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Meeting is a write of links and a change of the keys of an item that they name, each in a transaction of its own. Both
// write the same links, each in an order of its own, so each has to hold the item before it takes a link. The second of
// the two then waits at the item, and holds no link that the first still needs.
type Meeting struct {
	// Links is the table of the links.
	Links string
	// Link is a statement that takes one of the links for update, and LinkArgs are its arguments.
	Link     string
	LinkArgs []any
	// Write runs the whole transaction of the write.
	Write func(ctx context.Context) error
	// Change gives the item its new keys in tx.
	Change func(ctx context.Context, tx pgx.Tx) error
}

// WriteFirst starts the change while the write holds the item and waits for one of its links.
func (m Meeting) WriteFirst(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	gate := HoldRow(t, database, &Hold{Name: "a link"}, m.Link, m.LinkArgs...)
	written := make(chan error, 1)
	go func() { written <- m.Write(ctx) }()
	storetest.WaitForLockWaiters(t, gate.Tx, 1)
	change := beginMeeting(t, ctx, database)
	changed := make(chan error, 1)
	go func() { changed <- m.Change(ctx, change) }()
	storetest.WaitForLockWaiters(t, gate.Tx, 2)
	if locked := TablesLockedBy(t, ctx, database, change.Conn().PgConn().PID()); slices.Contains(locked, m.Links) {
		t.Errorf("the change waits for the write and has already reached %s: it holds locks on %v", m.Links, locked)
	}
	gate.Release()
	if err := testwait.Receive(t, "the write to commit", written); err != nil {
		t.Fatalf("the write that began before the change: %v", err)
	}
	if err := testwait.Receive(t, "the change to end after the write", changed); err != nil {
		t.Fatalf("the change that began after the write: %v", err)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatalf("commit the change: %v", err)
	}
}

// ChangeFirst starts the write while the change is open.
func (m Meeting) ChangeFirst(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	change := beginMeeting(t, ctx, database)
	if err := m.Change(ctx, change); err != nil {
		t.Fatalf("the change that begins before the write: %v", err)
	}
	written := make(chan error, 1)
	go func() { written <- m.Write(ctx) }()
	storetest.WaitForLockWaiters(t, change, 1)
	var waiting string
	if err := database.Pool.QueryRow(ctx, `select query from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))`,
		int32(change.Conn().PgConn().PID())).Scan(&waiting); err != nil {
		t.Fatalf("read where the write waits for the change: %v", err)
	}
	if !strings.Contains(waiting, "dispatch_lock_graph_inputs") {
		t.Errorf("the write waits for the change at %q, want it to wait where it locks what its links name", waiting)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatalf("commit the change: %v", err)
	}
	if err := testwait.Receive(t, "the write to commit after the change", written); err != nil {
		t.Fatalf("the write that began after the change: %v", err)
	}
}

func beginMeeting(t testing.TB, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the change: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// ConversationFile makes a file of a conversation and gives its address. NewVersion then stores a version of it by a
// session of another project, which gives the file other keys.
func ConversationFile(t testing.TB, ctx context.Context, database *store.Store) (address string, newVersion func(context.Context, pgx.Tx) error) {
	t.Helper()
	const version = `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, $2, 'Notes.', jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $3::text)))`
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FILEONE', 'One', 'alice'), ('FILETWO', 'Two', 'alice');
		insert into agent_sessions (id, project_key, placed_by_broker) values ('file-one', 'FILEONE', true), ('file-two', 'FILETWO', true);
	`); err != nil {
		t.Fatalf("place the sessions of a conversation's file: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('file-one', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"file-one"}') returning id::text, ref_key
	`).Scan(&id, &address); err != nil {
		t.Fatalf("create a conversation's file: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, version, id, 1, "file-one"); err != nil {
		t.Fatalf("store the first version of a conversation's file: %v", err)
	}
	return address, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, version, id, 2, "file-two")
		return err
	}
}
