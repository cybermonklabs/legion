package store

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestStoreBatchQueueAllocatesNothingAfterItsFirstStatement(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts process-wide allocations and panics during parallel tests.
	var b Batch
	b.Queue("select id from issues where key = 'first'")
	allocs := testing.AllocsPerRun(100, func() {
		b.batch.QueuedQueries, b.owners, b.queries = b.batch.QueuedQueries[:0], b.owners[:0], b.queries[:0]
		b.Queue("select id from issues where key = 'first'")
	})
	if allocs != 0 {
		t.Fatalf("queueing into a batch with room allocated %v times per statement, want 0", allocs)
	}
	if b.Len() != 1 || len(b.owners) != 1 || b.owners[0].pc == 0 {
		t.Fatalf("the batch holds %d statements and owners %v, want one statement with its owner", b.Len(), b.owners)
	}
}

func queueLockIntoBatch(b *Batch) {
	QueueLockWait(b, "", "select pg_advisory_xact_lock(0, 927)")
}

func queueLockIntoWriteBatch(b *WriteBatch) {
	b.QueueLockWait("", "select pg_advisory_xact_lock(0, 928)")
}

func execLockWithCallerOwner(ctx context.Context, q LockWaiter) error {
	return ExecLockWait(ctx, q, "select pg_advisory_xact_lock(0, 929)")
}

func TestTimeoutLockHelpersKeepTheSQLQueueOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	var b Batch
	queueLockIntoBatch(&b)
	if err := b.Send(ctx, database.Pool).Close(); err != nil {
		t.Fatalf("send the batch lock: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var write WriteBatch
	queueLockIntoWriteBatch(&write)
	if err := write.Send(ctx, tx); err != nil {
		t.Fatalf("send the write-batch lock: %v", err)
	}
	if err := execLockWithCallerOwner(ctx, tx); err != nil {
		t.Fatalf("send the direct lock: %v", err)
	}
	observed := readStatementSeries(t, registry)
	for _, row := range []struct{ owner, sql string }{
		{"queueLockIntoBatch", "select pg_advisory_xact_lock(0, 927)"},
		{"queueLockIntoWriteBatch", "select pg_advisory_xact_lock(0, 928)"},
		{"execLockWithCallerOwner", "select pg_advisory_xact_lock(0, 929)"},
	} {
		key := statementSeriesKeyTest{module: "store", statement: row.owner + "/" + StatementFingerprint(row.sql)}
		if count := observed[key].count; count != 1 {
			t.Errorf("%s owns %d lock observations, want 1", row.owner, count)
		}
	}
}

var pgxBatchUses = map[string]int{
	"internal/dispatch/api/server.go|queryer":                                 1,
	"internal/dispatch/events/horizon.go|HorizonDB":                           1,
	"internal/dispatch/events/horizon.go|HorizonConn":                         1,
	"internal/dispatch/events/horizon.go|Horizon":                             1,
	"internal/dispatch/refs/refs.go|BatchQueryer":                             1,
	"internal/dispatch/store/ownerlock.go|OwnerLocker":                        1,
	"internal/dispatch/store/pool.go|(*Pool).SendBatch":                       1,
	"internal/dispatch/store/pool_cut.go|(*Pool).sendBatchAtCut":              1,
	"internal/dispatch/store/statement_timeout.go|LockWaiter":                 1,
	"internal/dispatch/delivery/window_apply.go|windowDB":                     1,
	"internal/dispatch/store/pool_cut.go|(*cutTx).SendBatch":                  1,
	"internal/dispatch/store/pool_cut.go|bindBatch":                           1,
	"internal/dispatch/store/statement_time.go|(*statementTimer).batchSeries": 1,
	"internal/dispatch/store/pool_cut.go|failedRows":                          1,
	"internal/dispatch/store/writebatch.go|WriteBatch":                        1,
	"internal/dispatch/store/writebatch.go|(*WriteBatch).Send":                2,
	"internal/dispatch/store/batch.go|Batch":                                  1,
	"internal/dispatch/store/batch.go|BatchSender":                            1,
	"internal/dispatch/store/batch.go|queuedOwners":                           1,
	"internal/dispatch/store/batch.go|withQueueOwners":                        1,
	"internal/dispatch/store/batch.go|queueOwnersOf":                          1,
	"internal/dispatch/store/storetest/statement_timeout.go|ProbeRestores":    3,
}

// TestEveryBatchTheServerQueuesIsAStoreBatch is the static half of
// TestEveryDeferredStatementKeepsItsQueueingOwner: it reads every non-test file of
// packages/envoy/internal/dispatch and packages/envoy/cmd/dispatch with go/parser and finds each
// place that names pgx.Batch - a construction, a variable, a field or a parameter - by the
// declaration that holds it. Each must be one pgxBatchUses names, as many times as it says, so a
// batch added later that queues outside store.Batch, whose statements would carry no owner, fails
// here until it is a store.Batch or is listed with its reason.
func TestEveryBatchTheServerQueuesIsAStoreBatch(t *testing.T) {
	t.Parallel()
	envoyRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve packages/envoy root: %v", err)
	}
	found := map[string][]string{}
	fset := token.NewFileSet()
	for _, dir := range []string{"internal/dispatch", "cmd/dispatch"} {
		err := filepath.WalkDir(filepath.Join(envoyRoot, dir), func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			pgxName := importName(file, "github.com/jackc/pgx/v5", "pgx")
			if pgxName == "" {
				return nil
			}
			rel, err := filepath.Rel(envoyRoot, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			for _, decl := range file.Decls {
				name := declName(decl)
				ast.Inspect(decl, func(node ast.Node) bool {
					if expr, ok := node.(ast.Expr); ok && isSelectorType(expr, pgxName, "Batch") {
						key := rel + "|" + name
						found[key] = append(found[key], fset.Position(node.Pos()).String())
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	for key, places := range found {
		want, listed := pgxBatchUses[key]
		if !listed {
			t.Errorf("%s names pgx.Batch at %s: queue into a store.Batch and send it with Send, or list it in pgxBatchUses with its reason",
				key, strings.Join(places, ", "))
			continue
		}
		if len(places) != want {
			t.Errorf("%s names pgx.Batch %d times (%s), pgxBatchUses lists %d", key, len(places), strings.Join(places, ", "), want)
		}
	}
	for key := range pgxBatchUses {
		if _, held := found[key]; !held {
			t.Errorf("pgxBatchUses lists %s, which names pgx.Batch nowhere: drop it from the list", key)
		}
	}
}

func importName(file *ast.File, path, fallback string) string {
	for _, imported := range file.Imports {
		if unquoted, err := strconv.Unquote(imported.Path.Value); err != nil || unquoted != path {
			continue
		}
		if imported.Name != nil {
			return imported.Name.Name
		}
		return fallback
	}
	return ""
}

func declName(decl ast.Decl) string {
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		if decl.Recv == nil || len(decl.Recv.List) == 0 {
			return decl.Name.Name
		}
		recv, pointer := receiverTypeName(decl.Recv.List[0].Type)
		if pointer {
			return "(*" + recv + ")." + decl.Name.Name
		}
		return "(" + recv + ")." + decl.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range decl.Specs {
			switch spec := spec.(type) {
			case *ast.TypeSpec:
				names = append(names, spec.Name.Name)
			case *ast.ValueSpec:
				for _, name := range spec.Names {
					names = append(names, name.Name)
				}
			}
		}
		return strings.Join(names, ",")
	}
	return ""
}

func queueIntoBatch(b *Batch) {
	b.Queue("select 1 as batch_queued_col")
}

func queueExecIntoBatch(b *Batch) {
	QueueExec(b, "queue exec", "select 1 as batch_queue_exec_col")
}

func queueIntoBatchInAClosure(b *Batch) {
	func() {
		b.Queue("select 1 as batch_closure_col")
	}()
}

func sendBatchOn(ctx context.Context, q BatchSender, b *Batch) error {
	return b.Send(ctx, q).Close()
}

func queueIntoWriteBatch(b *WriteBatch) {
	b.Queue("queue", "select 1 as write_batch_queued_col")
}

func queueBuiltIntoWriteBatch(b *WriteBatch) {
	b.QueueBuilt("queue built", "select $1::int as write_batch_built_col", func() ([]any, error) {
		return []any{1}, nil
	})
}

func sendWriteBatchIn(ctx context.Context, tx pgx.Tx, b *WriteBatch) error {
	return b.Send(ctx, tx)
}

func queueLastIntoWriteBatch(b *WriteBatch, value int) {
	b.QueueLast("values", value, lastValuesStatement)
}

func queueLastAgainIntoWriteBatch(b *WriteBatch, value int) {
	b.QueueLast("values", value, func([]any) (string, string, []any) {
		return "wrong builder", "not SQL", nil
	})
}

func lastValuesStatement(values []any) (string, string, []any) {
	numbers := make([]int, len(values))
	for i, value := range values {
		numbers[i] = value.(int)
	}
	return "insert the deferred values", "insert into last_values (n) select unnest($1::int[])", []any{numbers}
}

func (b *WriteBatch) queueLastFromForwarder() {
	b.QueueLast("step", 4, func([]any) (string, string, []any) {
		return "insert the step value", "insert into last_values (n) values (4)", nil
	})
}

func TestWriteBatchLastStatementsKeepTheirQueueOwners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "create temporary table last_values (position bigserial, n int)"); err != nil {
		t.Fatalf("create the deferred values table: %v", err)
	}
	var b WriteBatch
	firstStep := stepOwner()
	if err := b.RunStep(firstStep, func(b *WriteBatch) error {
		queueLastIntoWriteBatch(b, 1)
		b.queueLastFromForwarder()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	queueLastAgainIntoWriteBatch(&b, 2)
	if b.last[0].owner.step != firstStep || b.last[1].owner.step != firstStep {
		t.Fatalf("a later registration replaced the queued step owner: %+v", b.last)
	}
	b.Queue("", "insert into last_values (n) values (3)")
	before := readStatementSeries(t, registry)
	if err := sendWriteBatchIn(ctx, tx, &b); err != nil {
		t.Fatalf("send the write batch: %v", err)
	}
	after := readStatementSeries(t, registry)
	for _, row := range []struct {
		owner, sql string
	}{
		{"queueLastIntoWriteBatch", "insert into last_values (n) select unnest($1::int[])"},
		{"stepOwner", "insert into last_values (n) values (4)"},
	} {
		key := statementSeriesKeyTest{module: "store", statement: row.owner + "/" + StatementFingerprint(row.sql)}
		if count := after[key].count - before[key].count; count != 1 {
			t.Errorf("%s observations = %d, want 1", row.owner, count)
		}
		for _, sender := range []string{"sendWriteBatchIn", "queueLastAgainIntoWriteBatch"} {
			key.statement = sender + "/" + StatementFingerprint(row.sql)
			if count := after[key].count - before[key].count; count != 0 {
				t.Errorf("%s owns %d observations of %q, want none", sender, count, row.sql)
			}
		}
	}
	var numbers []int
	if err := tx.QueryRow(ctx, "select array_agg(n order by position) from last_values").Scan(&numbers); err != nil {
		t.Fatalf("read the deferred values: %v", err)
	}
	if !slices.Equal(numbers, []int{3, 1, 2, 4}) {
		t.Fatalf("deferred values = %v, want ordinary statement then both combined values then second key", numbers)
	}
	if err := sendWriteBatchIn(ctx, tx, &b); err != nil {
		t.Fatalf("send the empty batch again: %v", err)
	}
	var count int
	if err := tx.QueryRow(ctx, "select count(*) from last_values").Scan(&count); err != nil || count != 4 {
		t.Fatalf("sending the empty batch again left %d rows, error %v; want 4", count, err)
	}
}

func deferringStep() uintptr {
	return CallerOwner()
}

func stepOwner() uintptr {
	return deferringStep()
}

func sendRawPgxBatch(ctx context.Context, p *Pool) error {
	var b pgx.Batch
	b.Queue("select 1 as raw_pgx_batch_col")
	return p.SendBatch(ctx, &b).Close()
}

// TestEveryDeferredStatementKeepsItsQueueingOwner holds the store's rows of the inventory of the
// ways a statement is queued in one function and sent by another: each row queues in one
// function and sends from another, and finds the statement's observation under the function that
// queued it and none under its sender. The ways are store.Batch's Queue and QueueExec (a queueing
// helper, so its caller), a closure (folded into its function), WriteBatch's Queue, QueueBuilt and
// QueueOwned (an owner recorded before the queue, as docs's append plan records it), a step a
// ledger runs (WriteBatch.RunStep, the owner CallerOwner saved, for a statement whose queueing frame
// the walk skips, and the queueing frame itself where the walk keeps it), and the four methods on
// pgx's side that a store.Batch reaches through Send: the pool's SendBatch at the present, and at a
// cut sendBatchAtCut, a cut transaction's SendBatch and bindBatch, which send each statement on its
// own under its owner while the read's begin and rollback stay the sender's. A pgx.Batch sent with
// no owners is named by its sender. TestEveryBatchTheServerQueuesIsAStoreBatch holds every batch
// the server builds to store.Batch; docs's and api's rows are in those packages, which hold the
// ledger and the routes.
func TestEveryDeferredStatementKeepsItsQueueingOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	cut, err := asof.ParseCut("2026-11-10T00:00:00Z")
	if err != nil {
		t.Fatalf("parse cut: %v", err)
	}
	atCut := asof.WithCut(ctx, cut)

	type observed struct {
		function string
		sql      string
		count    int64
	}
	check := func(t *testing.T, run func() error, want []observed) {
		t.Helper()
		before := readStatementSeries(t, registry)
		if err := run(); err != nil {
			t.Fatal(err)
		}
		after := readStatementSeries(t, registry)
		for _, row := range want {
			key := statementSeriesKeyTest{module: "store", statement: row.function + "/" + StatementFingerprint(row.sql)}
			if diff := after[key].count - before[key].count; diff != row.count {
				t.Errorf("observations of %q under %s = %d, want %d (all=%+v)", row.sql, row.function, diff, row.count, after)
			}
		}
	}
	queuedBy := func(sender string, queued ...observed) []observed {
		rows := slices.Clone(queued)
		for _, row := range queued {
			rows = append(rows, observed{sender, row.sql, 0})
		}
		return rows
	}
	batchOf := func(queue ...func(*Batch)) *Batch {
		b := &Batch{}
		for _, q := range queue {
			q(b)
		}
		return b
	}
	queued := []observed{
		{"queueIntoBatch", "select 1 as batch_queued_col", 1},
		{"queueExecIntoBatch", "select 1 as batch_queue_exec_col", 1},
		{"queueIntoBatchInAClosure", "select 1 as batch_closure_col", 1},
	}

	t.Run("store.Batch through the pool's SendBatch", func(t *testing.T) {
		check(t, func() error {
			return sendBatchOn(ctx, database.Pool, batchOf(queueIntoBatch, queueExecIntoBatch, queueIntoBatchInAClosure))
		}, queuedBy("sendBatchOn", queued...))
	})

	t.Run("store.Batch through sendBatchAtCut and bindBatch", func(t *testing.T) {
		check(t, func() error {
			return sendBatchOn(atCut, database.Pool, batchOf(queueIntoBatch, queueExecIntoBatch, queueIntoBatchInAClosure))
		}, append(queuedBy("sendBatchOn", queued...), observed{"sendBatchOn", "rollback", 1}))
	})

	t.Run("store.Batch through a cut transaction's SendBatch and bindBatch", func(t *testing.T) {
		check(t, func() error {
			tx, err := database.Pool.Begin(atCut)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			return sendBatchOn(atCut, tx, batchOf(queueIntoBatch, queueExecIntoBatch, queueIntoBatchInAClosure))
		}, queuedBy("sendBatchOn", queued...))
	})

	t.Run("WriteBatch's Queue, QueueBuilt and QueueOwned", func(t *testing.T) {
		owner := stepOwner()
		check(t, func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			b := NewWriteBatch(ctx)
			queueIntoWriteBatch(&b)
			queueBuiltIntoWriteBatch(&b)
			b.QueueOwned(owner, "queue owned", "select 1 as write_batch_owned_col")
			return sendWriteBatchIn(ctx, tx, &b)
		}, queuedBy("sendWriteBatchIn",
			observed{"queueIntoWriteBatch", "select 1 as write_batch_queued_col", 1},
			observed{"queueBuiltIntoWriteBatch", "select $1::int as write_batch_built_col", 1},
			observed{"stepOwner", "select 1 as write_batch_owned_col", 1},
		))
	})

	t.Run("a step run by RunStep", func(t *testing.T) {
		owner := stepOwner()
		check(t, func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			b := NewWriteBatch(ctx)
			if err := b.RunStep(owner, func(b *WriteBatch) error {
				b.QueueOwned(0, "skipped frame", "select 1 as run_step_skipped_col")
				queueIntoWriteBatch(b)
				return nil
			}); err != nil {
				return err
			}
			b.QueueOwned(0, "after the step", "select 1 as after_run_step_col")
			return sendWriteBatchIn(ctx, tx, &b)
		}, []observed{
			{"stepOwner", "select 1 as run_step_skipped_col", 1},
			{"queueIntoWriteBatch", "select 1 as write_batch_queued_col", 1},
			{"sendWriteBatchIn", "select 1 as after_run_step_col", 1},
		})
	})

	t.Run("a pgx.Batch with no owners is named by its sender", func(t *testing.T) {
		check(t, func() error { return sendRawPgxBatch(ctx, database.Pool) },
			[]observed{{"sendRawPgxBatch", "select 1 as raw_pgx_batch_col", 1}})
	})

	t.Run("CallerOwner skips its caller and the frames the walk skips", func(t *testing.T) {
		resolved := ownerFrames.resolve(stepOwner())
		if resolved.skip || resolved.owner != (statementOwner{module: "store", function: "stepOwner"}) {
			t.Errorf("CallerOwner from deferringStep resolves to %+v, want store's stepOwner", resolved)
		}
	})
}
