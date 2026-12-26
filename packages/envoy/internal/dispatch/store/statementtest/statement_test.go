package statementtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var insertItem = store.NewStatement("statementtest.insertItem", `insert into typed_statement_items (id) values ($1)`, store.Write)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func fixture(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	var version int
	if err := db.Pool.QueryRow(ctx, `select current_setting('server_version_num')::integer`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 180000 || version >= 190000 {
		t.Fatalf("PostgreSQL version %d, want PostgreSQL 18", version)
	}
	if _, err := db.Pool.Exec(ctx, `create table typed_statement_items (id integer primary key)`); err != nil {
		t.Fatal(err)
	}
	return db, ctx
}

func TestAStatementRunsThroughTheTransactionsOwnMethods(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	var observed []store.RanStatement
	ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) {
		observed = append(observed, statement)
	})
	hooks := 0
	ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error {
		hooks++
		return nil
	})
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := insertItem.Exec(ctx, tx, 7373); err != nil {
		t.Fatal(err)
	}
	if hooks != 0 {
		t.Fatalf("commit hook ran before commit: %d", hooks)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if hooks != 1 {
		t.Fatalf("commit hook calls = %d, want 1", hooks)
	}
	want := []store.RanStatement{{Name: "statementtest.insertItem", SQL: `insert into typed_statement_items (id) values ($1)`, Class: store.Write}}
	if !slices.Equal(observed, want) {
		t.Fatalf("transaction observed %+v, want %+v", observed, want)
	}
	var id int
	if err := db.Pool.QueryRow(ctx, `select id from typed_statement_items`).Scan(&id); err != nil || id != 7373 {
		t.Fatalf("persisted id = %d, %v; want 7373", id, err)
	}
}

var readItems = store.NewStatement("statementtest.readItems", `select id from typed_statement_items order by id`, store.Read)
var returningItem = store.NewStatement("statementtest.returningItem", `insert into typed_statement_items (id) values ($1) returning id`, store.Write)
var writingFunction = store.NewStatement("statementtest.writingFunction", `select comment_watermark_bump('typed-statement-owner', null)`, store.Write)
var rowLock = store.NewStatement("statementtest.rowLock", `select id from typed_statement_items where id = 1 for update`, store.Lock)
var tableLock = store.NewStatement("statementtest.tableLock", `lock table typed_statement_items in share mode`, store.Lock)
var advisoryLock = store.NewStatement("statementtest.advisoryLock", `select pg_advisory_xact_lock(7373, 1)`, store.Lock)
var writeQueue = store.NewStatement("statementtest.writeQueue", `delete from doc_conditional_edit_queue`, store.Bookkeeping)
var writeRequest = store.NewStatement("statementtest.writeRequest", `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('typed-statements', $1, 'digest', 'POST', '/typed-statements')`, store.Bookkeeping)
var mixedWrite = store.NewStatement("statementtest.mixedWrite", `with queued as (insert into request_keys (login, idempotency_key, request_digest, method, path) values ('typed-statements', 'mixed', 'digest', 'POST', '/typed-statements') returning 1) insert into typed_statement_items select 2 from queued`, store.Write)
var incorrectRead = store.NewStatement("statementtest.incorrectRead", `insert into typed_statement_items (id) values ($1)`, store.Read)

func openTransaction(t *testing.T, ctx context.Context, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func finishTransaction(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func itemIDs(t *testing.T, ctx context.Context, db *store.Store) []int32 {
	t.Helper()
	var ids []int32
	if err := db.Pool.QueryRow(ctx, `select array(select id from typed_statement_items order by id)`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestEveryStatementsClassIsTheTransactionsReading(t *testing.T) {
	for _, tc := range []struct {
		name      string
		statement store.Statement
		run       func(context.Context, pgx.Tx, store.Statement) error
		class     store.Class
		hooks     int
		ids       []int32
	}{
		{
			name: "read", statement: readItems, class: store.Read, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				rows, err := statement.Query(ctx, tx)
				if err != nil {
					return err
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
				if err == nil && !slices.Equal(ids, []int32{1}) {
					return fmt.Errorf("typed read returned %v, want [1]", ids)
				}
				return err
			},
		},
		{
			name: "write returning", statement: returningItem, class: store.Write, hooks: 1, ids: []int32{1, 2},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				var id int
				err := statement.QueryRow(ctx, tx, 2).Scan(&id)
				if err == nil && id != 2 {
					return fmt.Errorf("write returning id = %d, want 2", id)
				}
				return err
			},
		},
		{
			name: "migration writing function", statement: writingFunction, class: store.Write, hooks: 1, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				_, err := statement.Exec(ctx, tx)
				return err
			},
		},
		{
			name: "row lock", statement: rowLock, class: store.Lock, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				var id int
				return statement.QueryRow(ctx, tx).Scan(&id)
			},
		},
		{
			name: "table lock", statement: tableLock, class: store.Lock, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				_, err := statement.Exec(ctx, tx)
				return err
			},
		},
		{
			name: "advisory lock", statement: advisoryLock, class: store.Lock, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				_, err := statement.Exec(ctx, tx)
				return err
			},
		},
		{
			name: "queue-only bookkeeping", statement: writeQueue, class: store.Bookkeeping, ids: []int32{1},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				_, err := statement.Exec(ctx, tx)
				return err
			},
		},
		{
			name: "mixed bookkeeping and entity write", statement: mixedWrite, class: store.Write, hooks: 1, ids: []int32{1, 2},
			run: func(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
				_, err := statement.Exec(ctx, tx)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, ctx := fixture(t)
			var queueArtifactID string
			if tc.name == "queue-only bookkeeping" {
				if err := db.Pool.QueryRow(ctx, `insert into artifacts (slug, name, kind, created_by, session_id) values ('typed-queue', 'typed-queue.md', 'doc', '{"kind":"person","id":"typed"}'::jsonb, 'typed-statement-session') returning id::text`).Scan(&queueArtifactID); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, '00000000-0000-0000-0000-000000007373', 1)`, queueArtifactID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Pool.Exec(ctx, `insert into typed_statement_items values (1)`); err != nil {
				t.Fatal(err)
			}
			var observed []store.RanStatement
			ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
			hooks := 0
			ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
			tx := openTransaction(t, ctx, db)
			if err := tc.run(ctx, tx, tc.statement); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "row lock":
				probe := openRawConn(t, ctx, db)
				var visible int
				if err := probe.QueryRow(ctx, `select count(*) from (select id from typed_statement_items where id = 1 for update skip locked) locked`).Scan(&visible); err != nil || visible != 0 {
					t.Fatalf("unlocked rows visible to peer = %d, %v; want 0 while row lock is held", visible, err)
				}
			case "table lock":
				var locked bool
				if err := storetest.InnerConn(tx).QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and relation = 'typed_statement_items'::regclass and mode = 'ShareLock' and granted)`).Scan(&locked); err != nil || !locked {
					t.Fatalf("table ShareLock held = %t, %v", locked, err)
				}
			case "advisory lock":
				var locked bool
				if err := storetest.InnerConn(tx).QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = 7373 and objid = 1 and granted)`).Scan(&locked); err != nil || !locked {
					t.Fatalf("advisory lock held = %t, %v", locked, err)
				}
			}
			finishTransaction(t, ctx, tx)
			want := []store.RanStatement{{Name: tc.statement.Name(), SQL: tc.statement.SQL(), Class: tc.class}}
			if !slices.Equal(observed, want) || hooks != tc.hooks {
				t.Fatalf("observed %+v, hooks %d; want %+v, hooks %d", observed, hooks, want, tc.hooks)
			}
			if ids := itemIDs(t, ctx, db); !slices.Equal(ids, tc.ids) {
				t.Fatalf("persisted ids = %v, want %v", ids, tc.ids)
			}
			if tc.name == "migration writing function" {
				var seq int
				if err := db.Pool.QueryRow(ctx, `select seq from comment_watermarks where issue_key = 'typed-statement-owner'`).Scan(&seq); err != nil || seq != 1 {
					t.Fatalf("writing function's persisted seq = %d, %v; want 1", seq, err)
				}
			}
			if tc.name == "queue-only bookkeeping" {
				var remaining int
				if err := db.Pool.QueryRow(ctx, `select count(*) from doc_conditional_edit_queue where artifact_id = $1`, queueArtifactID).Scan(&remaining); err != nil || remaining != 0 {
					t.Fatalf("remaining queue rows = %d, %v; want 0", remaining, err)
				}
			}
			t.Logf("statement=%s class=%s hook_calls=%d", tc.statement.Name(), tc.class, hooks)
		})
	}
	t.Run("Copy", func(t *testing.T) {
		t.Parallel()
		db, ctx := fixture(t)
		var observed []store.RanStatement
		ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		hooks := 0
		ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
		tx := openTransaction(t, ctx, db)
		if count, err := tx.CopyFrom(ctx, pgx.Identifier{"typed_statement_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{7}, {8}})); err != nil || count != 2 {
			t.Fatalf("CopyFrom = %d, %v; want 2", count, err)
		}
		finishTransaction(t, ctx, tx)
		want := []store.RanStatement{{SQL: `copy "typed_statement_items" ("id") from stdin`, Class: store.Copy}}
		if !slices.Equal(observed, want) || hooks != 1 || !slices.Equal(itemIDs(t, ctx, db), []int32{7, 8}) {
			t.Fatalf("Copy observed %+v, hooks %d, ids %v; want %+v, 1, [7 8]", observed, hooks, itemIDs(t, ctx, db), want)
		}
		t.Logf("class=Copy hook_calls=%d persisted_rows=2", hooks)
	})
	t.Run("mixed Batch", func(t *testing.T) {
		t.Parallel()
		db, ctx := fixture(t)
		var observed []store.RanStatement
		ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		hooks := 0
		ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
		tx := openTransaction(t, ctx, db)
		var batch store.Batch
		batch.Queue(insertItem, 11)
		batch.Queue(writeRequest, "mixed-batch")
		batch.Queue(writeQueue)
		batch.Queue(advisoryLock)
		var returned int
		batch.Queue(returningItem, 12).QueryRow(func(row pgx.Row) error { return row.Scan(&returned) })
		var ids []int32
		batch.Queue(readItems).Query(func(rows pgx.Rows) error {
			var err error
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int32])
			return err
		})
		if err := batch.Send(ctx, tx).Close(); err != nil {
			t.Fatal(err)
		}
		finishTransaction(t, ctx, tx)
		want := []store.RanStatement{
			{Class: store.BatchClass},
			{Name: "statementtest.insertItem", SQL: insertItem.SQL(), Class: store.Write},
			{Name: "statementtest.writeRequest", SQL: writeRequest.SQL(), Class: store.Bookkeeping},
			{Name: "statementtest.writeQueue", SQL: writeQueue.SQL(), Class: store.Bookkeeping},
			{Name: "statementtest.advisoryLock", SQL: advisoryLock.SQL(), Class: store.Lock},
			{Name: "statementtest.returningItem", SQL: returningItem.SQL(), Class: store.Write},
			{Name: "statementtest.readItems", SQL: readItems.SQL(), Class: store.Read},
		}
		if !slices.Equal(observed, want) || hooks != 1 || returned != 12 || !slices.Equal(ids, []int32{11, 12}) || !slices.Equal(itemIDs(t, ctx, db), ids) {
			t.Fatalf("mixed batch observed %+v, hooks %d, returned %d, read ids %v; want %+v, 1, 12, [11 12]", observed, hooks, returned, ids, want)
		}
		t.Logf("class=Batch items=Write,Bookkeeping,Bookkeeping,Lock,Write,Read hook_calls=%d", hooks)
	})
	t.Run("a declared Read cannot write", func(t *testing.T) {
		t.Parallel()
		db, ctx := fixture(t)
		var observed []store.RanStatement
		ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		hooks := 0
		ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
		tx := openTransaction(t, ctx, db)
		_, err := incorrectRead.Exec(ctx, tx, 13)
		var mismatch *store.StatementClassError
		if !errors.As(err, &mismatch) || mismatch.Name != "statementtest.incorrectRead" || mismatch.Declared != store.Read || mismatch.Observed != store.Write || !strings.Contains(err.Error(), "statementtest.incorrectRead") {
			t.Fatalf("incorrect declaration error = %v, want its name, declared Read and observed Write", err)
		}
		finishTransaction(t, ctx, tx)
		if hooks != 0 || len(observed) != 0 || len(itemIDs(t, ctx, db)) != 0 {
			t.Fatalf("refused statement reached the database: hooks %d, observed %+v, rows %v", hooks, observed, itemIDs(t, ctx, db))
		}
	})
	t.Run("a batch with a misdeclared statement refuses the whole batch", func(t *testing.T) {
		t.Parallel()
		db, ctx := fixture(t)
		var observed []store.RanStatement
		ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		hooks := 0
		ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
		tx := openTransaction(t, ctx, db)
		var batch store.Batch
		batch.Queue(insertItem, 14)
		batch.Queue(incorrectRead, 15)
		err := batch.Send(ctx, tx).Close()
		var mismatch *store.StatementClassError
		if !errors.As(err, &mismatch) || mismatch.Name != "statementtest.incorrectRead" || mismatch.Declared != store.Read || mismatch.Observed != store.Write {
			t.Fatalf("batch mismatch error = %v, want StatementClassError for statementtest.incorrectRead", err)
		}
		finishTransaction(t, ctx, tx)
		if hooks != 0 || len(observed) != 0 || len(itemIDs(t, ctx, db)) != 0 {
			t.Fatalf("refused batch reached database: hooks %d, observed %+v, rows %v", hooks, observed, itemIDs(t, ctx, db))
		}
	})
}

func openRawConn(t *testing.T, ctx context.Context, db *store.Store) *pgx.Conn {
	t.Helper()
	cfg := db.Pool.Config().ConnConfig.Copy()
	cfg.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect raw pgx conn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func requirePanicsRefused(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		recovered := recover()
		err, ok := recovered.(*store.RefusedMethodError)
		if !ok || err == nil {
			t.Fatalf("%s recovered %T (%v), want *store.RefusedMethodError", name, recovered, recovered)
		}
	}()
	fn()
}

type rewritingArg struct{}

func (rewritingArg) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	return "select 1", nil, nil
}

func TestRawTransactionRefused(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	raw := openRawConn(t, ctx, db)
	rawTx, err := raw.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rawTx.Rollback(ctx)

	for _, tc := range []struct {
		name string
		tx   pgx.Tx
	}{
		{"raw pgx tx", rawTx},
		{"nil tx", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := insertItem.Exec(ctx, tc.tx, 21); err == nil {
				t.Fatal("Statement.Exec accepted non-store tx")
			}
			if _, err := readItems.Query(ctx, tc.tx); err == nil {
				t.Fatal("Statement.Query accepted non-store tx")
			}
			var id int
			if err := returningItem.QueryRow(ctx, tc.tx, 22).Scan(&id); err == nil {
				t.Fatal("Statement.QueryRow accepted non-store tx")
			}
			var batch store.Batch
			batch.Queue(insertItem, 23)
			if err := batch.Send(ctx, tc.tx).Close(); err == nil {
				t.Fatal("Batch.Send accepted non-store tx")
			}
			wb := store.NewWriteBatch(ctx)
			insertItem.QueueWrite(&wb, "insert item", 24)
			if err := wb.Send(ctx, tc.tx); err == nil {
				t.Fatal("WriteBatch.Send with declared statement accepted non-store tx")
			}
			generated := store.NewGenerated(tc.tx, insertItem)
			if _, err := generated.Exec(ctx, insertItem.SQL(), 25); err == nil {
				t.Fatal("Generated.Exec accepted non-store tx")
			}
		})
	}
	if err := rawTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if ids := itemIDs(t, ctx, db); len(ids) != 0 {
		t.Fatalf("refused raw transaction persisted rows %v", ids)
	}

	t.Run("classed tx raw bypasses stay refused", func(t *testing.T) {
		tx := openTransaction(t, ctx, db)
		var refused *store.RefusedMethodError
		if _, err := tx.Prepare(ctx, "p", "select 1"); !errors.As(err, &refused) {
			t.Fatalf("tx.Prepare = %v, want *store.RefusedMethodError", err)
		}
		if _, err := insertItem.Exec(ctx, tx, rewritingArg{}); !errors.As(err, &refused) {
			t.Fatalf("Statement.Exec with QueryRewriter = %v, want *store.RefusedMethodError", err)
		}
		requirePanicsRefused(t, "tx.Conn", func() { _ = tx.Conn() })
		requirePanicsRefused(t, "tx.LargeObjects", func() { _ = tx.LargeObjects() })
	})
}

type sqlcDBTX interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type sqlcQueries struct {
	db sqlcDBTX
}

func newSQLCQueries(db sqlcDBTX) *sqlcQueries        { return &sqlcQueries{db: db} }
func (q *sqlcQueries) WithTx(tx pgx.Tx) *sqlcQueries { return &sqlcQueries{db: tx} }

func TestGeneratedRunsDeclaredStatementsAndRefusesUndeclaredSQL(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	var observed []store.RanStatement
	obsCtx := store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
	hooks := 0
	obsCtx = store.WithBeforeRequestWriteCommit(obsCtx, func(context.Context, pgx.Tx) error { hooks++; return nil })

	tx1 := openTransaction(t, obsCtx, db)
	gen := store.NewGenerated(tx1, insertItem, returningItem, readItems)
	q := newSQLCQueries(gen)
	if _, err := q.db.Exec(obsCtx, insertItem.SQL(), 31); err != nil {
		t.Fatal(err)
	}
	if _, err := q.db.Exec(obsCtx, insertItem.SQL()+" "); err == nil {
		t.Fatal("Generated.Exec accepted SQL that differed by trailing whitespace")
	}
	if _, err := q.db.Query(obsCtx, `select id from typed_statement_items`); err == nil {
		t.Fatal("Generated.Query accepted undeclared SQL")
	}
	var ignored int
	if err := q.db.QueryRow(obsCtx, `select 1`).Scan(&ignored); err == nil {
		t.Fatal("Generated.QueryRow accepted undeclared SQL")
	}
	finishTransaction(t, obsCtx, tx1)
	want1 := []store.RanStatement{{Name: "statementtest.insertItem", SQL: insertItem.SQL(), Class: store.Write}}
	if !slices.Equal(observed, want1) || hooks != 1 {
		t.Fatalf("Generated first tx observed %+v, hooks %d; want %+v, 1", observed, hooks, want1)
	}

	observed = nil
	hooks = 0
	tx2 := openTransaction(t, obsCtx, db)
	rebound := q.WithTx(gen.WithTx(tx2))
	var gotID int
	if err := rebound.db.QueryRow(obsCtx, returningItem.SQL(), 32).Scan(&gotID); err != nil || gotID != 32 {
		t.Fatalf("rebound Generated.QueryRow = %d, %v; want 32", gotID, err)
	}
	rows, err := rebound.db.Query(obsCtx, readItems.SQL())
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	finishTransaction(t, obsCtx, tx2)
	want2 := []store.RanStatement{
		{Name: "statementtest.returningItem", SQL: returningItem.SQL(), Class: store.Write},
		{Name: "statementtest.readItems", SQL: readItems.SQL(), Class: store.Read},
	}
	if !slices.Equal(observed, want2) || hooks != 1 || !slices.Equal(ids, []int32{31, 32}) {
		t.Fatalf("rebound Generated observed %+v, hooks %d, ids %v; want %+v, 1, [31 32]", observed, hooks, ids, want2)
	}

	t.Run("Generated refuses raw tx rebind, duplicate SQL and transaction control", func(t *testing.T) {
		raw := openRawConn(t, ctx, db)
		rawTx, err := raw.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rawTx.Rollback(ctx)
		if _, err := gen.WithTx(rawTx).Exec(ctx, insertItem.SQL(), 33); err == nil {
			t.Fatal("Generated.WithTx(rawTx) executed")
		}
		dup := store.NewGenerated(openTransaction(t, ctx, db), insertItem, store.NewStatement("statementtest.duplicate", insertItem.SQL(), store.Write))
		if _, err := dup.Exec(ctx, insertItem.SQL(), 34); err == nil {
			t.Fatal("NewGenerated accepted duplicate SQL declarations")
		}
		var refused *store.RefusedMethodError
		if _, err := gen.Begin(ctx); !errors.As(err, &refused) {
			t.Fatalf("Generated.Begin = %v, want RefusedMethodError", err)
		}
		if err := gen.Commit(ctx); !errors.As(err, &refused) {
			t.Fatalf("Generated.Commit = %v, want RefusedMethodError", err)
		}
		if err := gen.Rollback(ctx); !errors.As(err, &refused) {
			t.Fatalf("Generated.Rollback = %v, want RefusedMethodError", err)
		}
		if _, err := gen.CopyFrom(ctx, pgx.Identifier{"typed_statement_items"}, []string{"id"}, pgx.CopyFromRows(nil)); !errors.As(err, &refused) {
			t.Fatalf("Generated.CopyFrom = %v, want RefusedMethodError", err)
		}
		if err := gen.SendBatch(ctx, &pgx.Batch{}).Close(); !errors.As(err, &refused) {
			t.Fatalf("Generated.SendBatch = %v, want RefusedMethodError", err)
		}
		if _, err := gen.Prepare(ctx, "p", insertItem.SQL()); !errors.As(err, &refused) {
			t.Fatalf("Generated.Prepare = %v, want RefusedMethodError", err)
		}
		requirePanicsRefused(t, "Generated.Conn", func() { _ = gen.Conn() })
		requirePanicsRefused(t, "Generated.LargeObjects", func() { _ = gen.LargeObjects() })
	})
}

var filteredItemsTemplate = store.NewStatement("statementtest.filteredItems", `select id from typed_statement_items {{where}} {{order}}`, store.Read)
var filterMinID = store.NewFragment("where", `where id >= $1`)
var orderDesc = store.NewFragment("order", `order by id desc`)
var filteredItemsDesc = filteredItemsTemplate.Compose(filterMinID, orderDesc)

func TestFragmentsComposeDeclaredStatements(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	if _, err := db.Pool.Exec(ctx, `insert into typed_statement_items values (1), (2), (3)`); err != nil {
		t.Fatal(err)
	}
	var observed []store.RanStatement
	ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
	tx := openTransaction(t, ctx, db)
	rows, err := filteredItemsDesc.Query(ctx, tx, 2)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []int32{3, 2}) {
		t.Fatalf("composed query ids = %v, want [3 2]", ids)
	}
	want := []store.RanStatement{{Name: "statementtest.filteredItems", SQL: `select id from typed_statement_items where id >= $1 order by id desc`, Class: store.Read}}
	if !slices.Equal(observed, want) {
		t.Fatalf("composed query observed %+v, want %+v", observed, want)
	}

	for _, tc := range []struct {
		name      string
		statement store.Statement
	}{
		{"missing slot", filteredItemsTemplate.Compose(store.NewFragment("missing", "limit 1"))},
		{"duplicate fragment", filteredItemsTemplate.Compose(filterMinID, filterMinID)},
		{"unfilled slot", filteredItemsTemplate.Compose(filterMinID)},
	} {
		if _, err := tc.statement.Query(ctx, tx, 1); err == nil {
			t.Fatalf("%s: composed statement executed without error", tc.name)
		}
	}
}

func TestTypedBatchAndWriteBatchBridges(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	if _, err := db.Pool.Exec(ctx, `insert into typed_statement_items values (1)`); err != nil {
		t.Fatal(err)
	}

	t.Run("WriteBatch mixes declared and legacy statements", func(t *testing.T) {
		var observed []store.RanStatement
		obsCtx := store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		hooks := 0
		obsCtx = store.WithBeforeRequestWriteCommit(obsCtx, func(context.Context, pgx.Tx) error { hooks++; return nil })
		tx := openTransaction(t, obsCtx, db)
		wb := store.NewWriteBatch(obsCtx)
		wb.Queue("legacy insert", `insert into typed_statement_items (id) values ($1)`, 41)
		insertItem.QueueWrite(&wb, "typed insert", 42)
		rowLock.QueueWriteLockWait(&wb, "lock item")
		wb.QueueLast("tail", 43, func(values []any) (string, string, []any) {
			return "tail insert", `insert into typed_statement_items (id) values ($1)`, values
		})
		if err := wb.Send(obsCtx, tx); err != nil {
			t.Fatal(err)
		}
		finishTransaction(t, obsCtx, tx)
		if hooks != 1 {
			t.Fatalf("WriteBatch commit hooks = %d, want 1", hooks)
		}
		if !slices.Contains(observed, store.RanStatement{Name: "statementtest.insertItem", SQL: insertItem.SQL(), Class: store.Write}) {
			t.Fatalf("WriteBatch observation missing declared insertItem: %+v", observed)
		}
		if !slices.Contains(observed, store.RanStatement{Name: "statementtest.rowLock", SQL: rowLock.SQL(), Class: store.Lock}) {
			t.Fatalf("WriteBatch observation missing declared rowLock: %+v", observed)
		}
		if !slices.Contains(observed, store.RanStatement{SQL: `insert into typed_statement_items (id) values ($1)`, Class: store.Write}) {
			t.Fatalf("WriteBatch observation missing legacy unnamed insert: %+v", observed)
		}
		if ids := itemIDs(t, ctx, db); !slices.Equal(ids, []int32{1, 41, 42, 43}) {
			t.Fatalf("WriteBatch persisted ids = %v, want [1 41 42 43]", ids)
		}
	})

	t.Run("lock wait helpers preserve timeout and report declared class", func(t *testing.T) {
		var observed []store.RanStatement
		obsCtx := store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
		tx := openTransaction(t, obsCtx, db)
		var before string
		if err := tx.QueryRow(obsCtx, `show statement_timeout`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		tag, err := rowLock.ExecLockWaitTag(obsCtx, tx)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("ExecLockWaitTag = %q, %v; want 1 row", tag.String(), err)
		}
		if err := advisoryLock.ExecLockWait(obsCtx, tx); err != nil {
			t.Fatal(err)
		}
		var batch store.Batch
		rowLock.QueueLockWait(&batch, "lock item")
		if err := batch.Send(obsCtx, tx).Close(); err != nil {
			t.Fatal(err)
		}
		var after string
		if err := tx.QueryRow(obsCtx, `show statement_timeout`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Fatalf("statement_timeout after lock waits = %q, want %q", after, before)
		}
		if !slices.Contains(observed, store.RanStatement{Name: "statementtest.rowLock", SQL: rowLock.SQL(), Class: store.Lock}) {
			t.Fatalf("ExecLockWait observation missing rowLock: %+v", observed)
		}
		if !slices.Contains(observed, store.RanStatement{Name: "statementtest.advisoryLock", SQL: advisoryLock.SQL(), Class: store.Lock}) {
			t.Fatalf("ExecLockWait observation missing advisoryLock: %+v", observed)
		}
		finishTransaction(t, obsCtx, tx)
	})

	t.Run("savepoints keep released writes and drop rolled back writes", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			release bool
			id      int
			hooks   int
		}{
			{"rolled back", false, 51, 0},
			{"released", true, 52, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hooks := 0
				obsCtx := store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { hooks++; return nil })
				outer := openTransaction(t, obsCtx, db)
				sp, err := outer.Begin(obsCtx)
				if err != nil {
					t.Fatal(err)
				}
				var batch store.Batch
				batch.Queue(insertItem, tc.id)
				if err := batch.Send(obsCtx, sp).Close(); err != nil {
					t.Fatal(err)
				}
				if tc.release {
					if err := sp.Commit(obsCtx); err != nil {
						t.Fatal(err)
					}
				} else if err := sp.Rollback(obsCtx); err != nil {
					t.Fatal(err)
				}
				finishTransaction(t, obsCtx, outer)
				if hooks != tc.hooks {
					t.Fatalf("savepoint %s commit hooks = %d, want %d", tc.name, hooks, tc.hooks)
				}
			})
		}
		if !slices.Contains(itemIDs(t, ctx, db), int32(52)) || slices.Contains(itemIDs(t, ctx, db), int32(51)) {
			t.Fatalf("savepoint persisted ids = %v, want 52 present and 51 absent", itemIDs(t, ctx, db))
		}
	})
}

func TestStatementsRespectSnapshots(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	if _, err := db.Pool.Exec(ctx, `insert into typed_statement_items values (61)`); err != nil {
		t.Fatal(err)
	}
	var observed []store.RanStatement
	ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) { observed = append(observed, statement) })
	tx, err := db.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	rows, err := readItems.Query(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil || !slices.Equal(ids, []int32{61}) {
		t.Fatalf("snapshot typed read = %v, %v; want [61]", ids, err)
	}
	var snapshotError *store.SnapshotStatementError
	if _, err := insertItem.Exec(ctx, tx, 62); !errors.As(err, &snapshotError) {
		t.Fatalf("snapshot typed write = %v, want SnapshotStatementError", err)
	}
	var mismatch *store.StatementClassError
	if _, err := incorrectRead.Exec(ctx, tx, 63); !errors.As(err, &mismatch) || mismatch.Name != "statementtest.incorrectRead" || mismatch.Observed != store.Write {
		t.Fatalf("snapshot class mismatch = %v, want named observed Write", err)
	}
	want := []store.RanStatement{{Name: "statementtest.readItems", SQL: readItems.SQL(), Class: store.Read}}
	if !slices.Equal(observed, want) {
		t.Fatalf("snapshot observed %+v, want only %+v", observed, want)
	}
}
