package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storeSession is one way a store's process reaches its database: a pool, or one connection.
type storeSession interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// storePath is one way a store opens to its database, by name.
type storePath struct {
	name    string
	session storeSession
}

// everyStorePath is every way store opens to its database: the shared pool, and one of its
// connections after the reset the migration runner gives it; each pool Pool.separate opens, the
// health probe's among them, and a connection of the loop leases pool; the connections Listener
// and Dedicated hand out; and a pool and a connection opened from Pool.Config and from a pooled
// connection's own configuration, as the server process registry's pool and the migration
// runner's lock watch are. Each is closed or given back when t ends, before store's own pools.
func everyStorePath(t *testing.T, ctx context.Context, store *Store) []storePath {
	t.Helper()
	paths := []storePath{{"the shared pool", store.Pool}}
	shared, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	t.Cleanup(shared.Release)
	if err := pgmigrate.ResetSession(ctx, shared.Conn()); err != nil {
		t.Fatalf("reset the session as the migration runner does: %v", err)
	}
	paths = append(paths, storePath{"a shared connection after discard all", shared})
	watch, err := pgx.ConnectConfig(ctx, shared.Conn().Config())
	if err != nil {
		t.Fatalf("connect from a pooled connection's configuration: %v", err)
	}
	t.Cleanup(func() { watch.Close(context.Background()) })
	paths = append(paths, storePath{"a connection opened from a pooled connection's configuration", watch})
	for _, separate := range []struct {
		name string
		open func() (*pgxpool.Pool, error)
	}{
		{"the document rooms pool", store.Pool.Rooms},
		{"the document room appends pool", store.Pool.RoomAppends},
		{"the document compaction pool", store.Pool.Compaction},
		{"the event horizon pool", store.Pool.Horizon},
		{"the health pool", store.Pool.healthPool},
	} {
		pool, err := separate.open()
		if err != nil {
			t.Fatalf("open %s: %v", separate.name, err)
		}
		paths = append(paths, storePath{separate.name, pool})
	}
	callers, err := store.Pool.Leases()
	if err != nil {
		t.Fatalf("open the loop leases pool: %v", err)
	}
	leases, err := callers.For("every store path")
	if err != nil {
		t.Fatalf("reserve a connection of the loop leases pool: %v", err)
	}
	lease, err := leases.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection of the loop leases pool: %v", err)
	}
	t.Cleanup(lease.Release)
	paths = append(paths, storePath{"a connection of the loop leases pool", lease})
	outbox, err := store.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the events outbox pool: %v", err)
	}
	trees, err := store.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill pool: %v", err)
	}
	paths = append(paths, storePath{"the events outbox pool", outbox}, storePath{"the display tree fill pool", trees})
	listener, err := store.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	dedicated, err := store.Pool.Dedicated(ctx, "every store path")
	if err != nil {
		t.Fatalf("open a dedicated connection: %v", err)
	}
	t.Cleanup(func() { dedicated.Close(context.Background()) })
	copied, err := pgxpool.NewWithConfig(ctx, store.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool from Pool.Config: %v", err)
	}
	t.Cleanup(copied.Close)
	return append(paths, storePath{"a listener connection", listener}, storePath{"a dedicated connection", dedicated},
		storePath{"a pool opened from Pool.Config", copied})
}

// guardLine is one GuardRefusedMessage line: its level, its schema, table, revision and at, and the
// key of each of its attributes, in order.
type guardLine struct {
	level                   slog.Level
	schema, table, revision string
	at                      time.Time
	keys                    []string
}

// guardLines are the GuardRefusedMessage lines records holds, in the order they were written.
func guardLines(records *logtest.Recorder) []guardLine {
	var lines []guardLine
	for _, record := range records.Records() {
		if record.Message != GuardRefusedMessage {
			continue
		}
		line := guardLine{level: record.Level}
		record.Attrs(func(attr slog.Attr) bool {
			line.keys = append(line.keys, attr.Key)
			value := attr.Value.Resolve()
			switch {
			case attr.Key == "schema":
				line.schema = value.String()
			case attr.Key == "table":
				line.table = value.String()
			case attr.Key == "revision":
				line.revision = value.String()
			case attr.Key == "at" && value.Kind() == slog.KindTime:
				line.at = value.Time()
			}
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// refusedBy reports whether err is the storage guard's refusal naming table.
func refusedBy(err error, table string) bool {
	var refusal *pgconn.PgError
	return errors.As(err, &refusal) && refusal.Code == StorageGuardRefused && refusal.TableName == table
}

// guardLogRevision is the revision the stores of these rows name in their lines.
const guardLogRevision = "storage-guard-test-revision"

// A store's every connection writes one GuardRefusedSchema line for each statement the storage guard
// refuses, whichever pool or writer sends it, so no writer can swallow the refusal: through a
// store opened at version 19, a guarded write to a document whose read floor is 20, through each
// way the store opens to its database (everyStorePath), writes one line naming the guarded table,
// the store's revision and when, and no document. On the shared pool so does a write read as rows
// and one read as a row, a batch whose first query is refused, whose later query pgx answers with
// the same error, and a transaction whose statement after the refusal fails with 25P02: one line
// each. A statement that fails otherwise, a write the database refuses by a key, writes none.
//
// Negative control: a tracer that writes the line from TraceQueryEnd alone writes none for the
// batch, the way API writers send their writes (api's comment_create.go).
func TestEveryGuardRefusalWritesOneLineWhateverItsWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seeded := openTestStore(t)
	var document string
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('GUARD', 'Guarded', 'alice')`,
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('GUARD', 'floored', 'floored.md', 'doc', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := seeded.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the floored document: %v", err)
		}
	}
	if err := seeded.Pool.QueryRow(ctx, `
		insert into document_read_floors (artifact_id, read_version)
		select id, 20 from artifacts where slug = 'floored' returning artifact_id::text
	`).Scan(&document); err != nil {
		t.Fatalf("give the document its read floor: %v", err)
	}
	records := &logtest.Recorder{}
	store, err := Open(ctx, seeded.Pool.Config().ConnString(), WithSchemaVersion(19), WithGuardLog(slog.New(records), guardLogRevision))
	if err != nil {
		t.Fatalf("open the store at version 19: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store at version 19 to come back, so the pool closes", store.Pool.Close)
	})

	version := 0
	insertUpdate := func(ctx context.Context, session storeSession) error {
		version++
		_, err := session.Exec(ctx, `insert into doc_updates (artifact_id, version, update) values ($1, $2, '\x01')`, document, version)
		return err
	}
	refusedOnce := func(what, table string, write func(context.Context) error) {
		t.Helper()
		before := len(guardLines(records))
		started := time.Now()
		err := write(ctx)
		ended := time.Now()
		if !refusedBy(err, table) {
			t.Errorf("%s answered %v, want the storage guard's refusal (%s) naming %s", what, err, StorageGuardRefused, table)
			return
		}
		lines := guardLines(records)[before:]
		if len(lines) != 1 {
			t.Errorf("%s wrote %d %s lines, want one: %+v", what, len(lines), GuardRefusedSchema, lines)
			return
		}
		line := lines[0]
		if line.level != slog.LevelWarn || line.schema != GuardRefusedSchema || line.table != table || line.revision != guardLogRevision ||
			line.at.Before(started) || line.at.After(ended) || !slices.Equal(line.keys, []string{"schema", "table", "revision", "at"}) {
			t.Errorf("%s wrote %+v, want a WARN line of schema %s, table %s, revision %s, its at between %s and %s, and no other field",
				what, line, GuardRefusedSchema, table, guardLogRevision, started.Format(time.RFC3339Nano), ended.Format(time.RFC3339Nano))
		}
	}

	for _, path := range everyStorePath(t, ctx, store) {
		refusedOnce("an insert through "+path.name, "doc_updates", func(ctx context.Context) error {
			return insertUpdate(ctx, path.session)
		})
	}
	refusedOnce("an insert read as rows", "doc_snapshots", func(ctx context.Context) error {
		rows, err := store.Pool.Query(ctx, `insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'rows', 1, '\x01') returning name`, document)
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	})
	refusedOnce("an insert read as a row", "artifact_versions", func(ctx context.Context) error {
		var id string
		return store.Pool.QueryRow(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'text') returning id::text`, document).Scan(&id)
	})
	refusedOnce("a batch", "doc_checkpoints", func(ctx context.Context) error {
		batch := &pgx.Batch{}
		batch.Queue(`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 1, '\x01')`, document)
		batch.Queue(`insert into document_indexed_versions (artifact_id, version) values ($1, 1)`, document)
		results := store.Pool.SendBatch(ctx, batch)
		_, first := results.Exec()
		_, second := results.Exec()
		closed := results.Close()
		if !refusedBy(second, "doc_checkpoints") || !refusedBy(closed, "doc_checkpoints") {
			return fmt.Errorf("the batch's later query answered %v and its close %v, want its first query's refusal, %v", second, closed, first)
		}
		return first
	})
	refusedOnce("a transaction", "document_block_texts", func(ctx context.Context) error {
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, refused := tx.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b', 1, 'text')`, document)
		_, aborted := tx.Exec(ctx, `insert into document_indexed_versions (artifact_id, version) values ($1, 1)`, document)
		var after *pgconn.PgError
		if !errors.As(aborted, &after) || after.Code != "25P02" {
			return fmt.Errorf("the statement after the refusal (%v) answered %v, want 25P02", refused, aborted)
		}
		return refused
	})

	before := len(guardLines(records))
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('GUARD', 'Again', 'alice')`); err == nil {
		t.Fatal("a second project of key GUARD was stored, want a refusal by its key")
	}
	if lines := guardLines(records)[before:]; len(lines) != 0 {
		t.Errorf("a write the database refused by a key wrote %+v, want no %s line", lines, GuardRefusedSchema)
	}
}
