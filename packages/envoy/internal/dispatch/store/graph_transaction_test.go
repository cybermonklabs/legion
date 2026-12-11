package store

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestOnlyTheCommitPathsSealAGraphTransaction is the source census of every graph_tx_seal caller
// in Go and SQL. It walks packages/envoy and opens no database, so it is one of the module-wide
// source guards (BUILD.bazel's MODULE_SOURCE_GUARDS) that run with the module's tree; its sibling
// TestTheCommitPathsSealLastBeforeCommitOrPrepare traces the real driver against a database.
func TestOnlyTheCommitPathsSealAGraphTransaction(t *testing.T) {
	t.Parallel()
	t.Run("Go and SQL callers", func(t *testing.T) {
		if err := onlyGraphSealCallers(os.DirFS("../../..")); err != nil {
			t.Fatal(err)
		}
		migrations, err := pgmigrate.Load(migrationFiles, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		for _, migration := range migrations {
			if migration.Name == graphProtocolFoundationFile || !strings.Contains(strings.ToLower(migration.SQL), "graph_tx_seal") {
				continue
			}
			if refused := pgmigrate.GraphMigrationRefusals(migration, graphProtocolFoundation, false); len(refused) != 0 {
				t.Errorf("%s: %s", migration.Name, strings.Join(refused, "; "))
			}
		}
		for name, body := range map[string]string{
			"raw sender":          `package store; func bad(tx any) { tx.Exec(nil, "select graph_tx_seal()") }`,
			"concatenated sender": `package store; func bad(tx any) { tx.Exec(nil, "select graph_tx_" + "seal()") }`,
			"statement alias":     `package store; var alias = graphSealStatement`,
			"seal method alias":   `package store; func bad(t *trackedTx) { alias := t.sealGraphTransaction; _ = alias }`,
			"commit helper alias": `package store; func bad(t *trackedTx) { alias := t.prepareCommit; _ = alias }`,
		} {
			t.Run(name, func(t *testing.T) {
				fixture := fstest.MapFS{"internal/dispatch/store/new_writer.go": &fstest.MapFile{Data: []byte(body)}}
				if err := onlyGraphSealCallers(fixture); err == nil || !strings.Contains(err.Error(), "new_writer.go") {
					t.Fatalf("unapproved seal sender was not refused by name: %v", err)
				}
			})
		}
		fixture := fstest.MapFS{"new_writer.sql": &fstest.MapFile{Data: []byte("select public.graph_tx_seal();")}}
		if err := onlyGraphSealCallers(fixture); err == nil || !strings.Contains(err.Error(), "new_writer.sql") {
			t.Fatalf("unapproved SQL sender was not refused by name: %v", err)
		}
		// A tree the walk cannot see, such as a runfiles tree without packages/envoy, holds no
		// unapproved sender, yet it is no census either.
		if err := onlyGraphSealCallers(fstest.MapFS{}); err == nil || !strings.Contains(err.Error(), "incomplete tree") {
			t.Fatalf("an empty tree was not refused as incomplete: %v", err)
		}
	})
}

// TestTheCommitPathsSealLastBeforeCommitOrPrepare traces the real driver: the seal follows every
// BeforeCommit statement and comes immediately before COMMIT or PREPARE, and a rollback, a failed
// BeforeCommit and a transaction with no graph open send none.
func TestTheCommitPathsSealLastBeforeCommitOrPrepare(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"commit", "begin func", "prepare", "rollback", "failed BeforeCommit", "ordinary batch"} {
		t.Run(operation, func(t *testing.T) {
			trace := new(graphCommitTrace)
			db := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
			ctx := context.Background()
			stepError := errors.New("BeforeCommit refused")
			ctx = WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "select 'before commit'"); err != nil {
					return err
				}
				if operation == "failed BeforeCommit" {
					return stepError
				}
				return nil
			})
			write := func(tx pgx.Tx) error {
				if operation != "ordinary batch" {
					if err := EnableGraphTransaction(tx, ServiceGraphWriter("commit-path-test")); err != nil {
						return err
					}
				}
				batch := NewWriteBatch(ctx)
				batch.RegisterGraphNode("person", "commit-path")
				batch.Queue("", "select 1")
				return batch.Send(ctx, tx)
			}
			if operation == "begin func" {
				if err := pgx.BeginFunc(ctx, db.Pool, write); err != nil {
					t.Fatal(err)
				}
			} else {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if err := write(tx); err != nil {
					t.Fatal(err)
				}
				switch operation {
				case "rollback":
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				case "prepare":
					gid := fmt.Sprintf("graph-commit-test-%d-%d", os.Getpid(), tx.Conn().PgConn().PID())
					err := PrepareTransaction(ctx, tx, gid)
					if err == nil {
						if _, err := db.Pool.Exec(ctx, "rollback prepared "+QuoteLiteral(gid)); err != nil {
							t.Fatal(err)
						}
					} else {
						// A server with prepared transactions disabled still runs the real seal and
						// PREPARE in order. It refuses PREPARE itself, not the graph close.
						var pgErr *pgconn.PgError
						if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
							t.Fatalf("prepare = %v; want success or PostgreSQL's disabled-prepare refusal", err)
						}
					}
				case "failed BeforeCommit":
					if err := tx.Commit(ctx); err != stepError {
						t.Fatalf("commit = %v; want original BeforeCommit error", err)
					}
				default:
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			statements := trace.statements()
			var seals []int
			for index, statement := range statements {
				if statement == graphSealStatement {
					seals = append(seals, index)
				}
			}
			if operation == "rollback" || operation == "failed BeforeCommit" || operation == "ordinary batch" {
				if len(seals) != 0 {
					t.Fatalf("%s sent a seal: %v", operation, statements)
				}
				return
			}
			if len(seals) != 1 {
				t.Fatalf("%s sent %d seals: %v", operation, len(seals), statements)
			}
			at := seals[0]
			before := slices.Index(statements, "select 'before commit'")
			if before < 0 || before >= at || at+1 >= len(statements) || (statements[at+1] != "commit" && !strings.HasPrefix(statements[at+1], "prepare transaction ")) {
				t.Fatalf("seal was not after BeforeCommit and immediately before COMMIT/PREPARE: %v", statements)
			}
		})
	}
}

// Raw seal calls below are protocol fault fixtures, not another production sender. Keeping the
// function names as well as the paths means a new fixture is an explicit census change.
var rawGraphSealFixtures = map[string][]string{
	"internal/dispatch/graphstore/transaction_schema_test.go": {
		"TestTheProtocolOpenLocksAndRecordsItsCompletePlan", "TestTheProtocolRefusesAnIncompleteOrSealedPlan",
		"TestTheInertCloseRefusesEveryEarlyFiring", "TestDeclaredHeadsLockPresentAndAbsentRowsAtTheirSortedPlace", "TestGatesAreCreatedAndTakenInByteOrder",
	},
	"internal/dispatch/graphstore/transaction_plan_test.go":   {"TestABatchAfterTheSealIsRefused"},
	"internal/dispatch/store/graph_migration_refusal_test.go": {"TestANotedAppendRecordsOnlyItsOwnTupleSequences"},
	"internal/pgmigrate/graph_protocol_test.go":               {"TestTheCensusReadsAProtocolCallWithItsBounds", "TestProtocolBoundsArePerArgumentAndPerTable"},
}

// onlyGraphSealCallers refuses each Go or SQL source of source that names the seal outside the
// commit path and its named fixtures, and refuses a walk that never met the seal's one Go
// definition, its one Go sender and its one SQL definition: a tree missing them is no census.
func onlyGraphSealCallers(source fs.FS) error {
	definitions, senders, sqlDefinitions := 0, 0, 0
	err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" || entry.Name() == "vendor" || (path != "." && strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sql") {
			return nil
		}
		text, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".sql") {
			if !strings.Contains(strings.ToLower(string(text)), "graph_tx_seal") {
				return nil
			}
			migration := strings.HasPrefix(path, "internal/dispatch/store/migrations/") && strings.HasSuffix(path, ".up.sql")
			if path == "internal/dispatch/store/migrations/"+graphProtocolFoundationFile {
				sqlDefinitions++
			}
			definitionDown := path == "internal/dispatch/store/migrations/20261210183000_graph_transaction_protocol.down.sql" && !strings.Contains(strings.ToLower(string(text)), "select ")
			if migration || definitionDown || strings.HasPrefix(path, "internal/dispatch/store/testdata/graph_migration/") || strings.HasPrefix(path, "internal/dispatch/store/testdata/graph_migration_census/") {
				return nil // Shipped up migrations are parsed by the caller; testdata holds its fault fixtures.
			}
			return fmt.Errorf("%s names a graph seal outside a migration", path)
		}
		if path == "internal/dispatch/store/graph_transaction_test.go" {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, text, 0)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			function := ""
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			var refused error
			ast.Inspect(declaration, func(node ast.Node) bool {
				if node == nil || refused != nil {
					return false
				}
				if expression, ok := node.(ast.Expr); ok {
					if value, known := migrationSourceString(expression); known && strings.Contains(strings.ToLower(value), "graph_tx_seal") {
						definition := path == "internal/dispatch/store/graph_transaction.go" && function == "" && value == graphSealStatement
						fixture := slices.Contains(rawGraphSealFixtures[path], function)
						classifier := (path == "internal/pgmigrate/graph_protocol.go" || path == "internal/pgmigrate/graph_migrations.go" || path == "internal/pgmigrate/bounded_writes.go") && !strings.Contains(strings.ToLower(value), "select ")
						// The catalog test names a signature as data, not an execution.
						catalog := path == "internal/dispatch/graphstore/transaction_schema_test.go" && function == "TestGraphSideObjectsHaveTheRequiredCatalogSemantics" && value == "public.graph_tx_seal()"
						if definition {
							definitions++
						}
						if !definition && !fixture && !classifier && !catalog {
							refused = fmt.Errorf("%s#%s names a graph seal outside the commit path or its named fault fixture", path, function)
						}
					}
				}
				if identifier, ok := node.(*ast.Ident); ok && identifier.Name == "graphSealStatement" {
					if path == "internal/dispatch/store/pool.go" && function == "sealGraphTransaction" {
						senders++
					}
					if !((path == "internal/dispatch/store/graph_transaction.go" && function == "") || (path == "internal/dispatch/store/pool.go" && function == "sealGraphTransaction")) {
						refused = fmt.Errorf("%s#%s aliases or sends the seal statement outside trackedTx.sealGraphTransaction", path, function)
					}
				}
				if selector, ok := node.(*ast.SelectorExpr); ok && strings.HasPrefix(path, "internal/dispatch/store/") && !strings.HasSuffix(path, "_test.go") {
					switch selector.Sel.Name {
					case "sealGraphTransaction":
						if path != "internal/dispatch/store/pool.go" || function != "prepareCommit" {
							refused = fmt.Errorf("%s#%s calls or aliases trackedTx.sealGraphTransaction outside the commit path", path, function)
						}
					case "prepareCommit":
						if !((path == "internal/dispatch/store/pool.go" && function == "Commit") || (path == "internal/dispatch/store/graph_transaction.go" && function == "PrepareTransaction")) {
							refused = fmt.Errorf("%s#%s calls or aliases prepareCommit outside COMMIT/PREPARE", path, function)
						}
					}
				}
				return true
			})
			if refused != nil {
				return refused
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if definitions != 1 || senders != 1 || sqlDefinitions != 1 {
		return fmt.Errorf("the seal census read an incomplete tree: %d Go definitions, %d Go senders and %d SQL definitions of the seal; want one of each", definitions, senders, sqlDefinitions)
	}
	return nil
}

type graphCommitTrace struct {
	mu      sync.Mutex
	queries []string
}

func (t *graphCommitTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	t.queries = append(t.queries, data.SQL)
	t.mu.Unlock()
	return ctx
}

func (*graphCommitTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *graphCommitTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	t.mu.Lock()
	for _, query := range data.Batch.QueuedQueries {
		t.queries = append(t.queries, query.SQL)
	}
	t.mu.Unlock()
	return ctx
}

func (*graphCommitTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*graphCommitTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (t *graphCommitTrace) statements() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.queries)
}

// The blanket-refusal mutant differs only in putting the savepoint refusal before the enabled
// check. The same boundary assertion must reject it, not merely accept the corrected prefix.
func TestTheLegacySavepointBoundaryRejectsABlanketRefusal(t *testing.T) {
	t.Parallel()
	check := func(prefix func(pgx.Tx, graphRegistration) (*pgx.QueuedQuery, error)) error {
		top := new(trackedTx)
		nested := &savepointTx{top: top}
		query, err := prefix(nested, graphRegistration{nodes: []GraphNode{{Kind: "person", ID: "legacy"}}})
		if err != nil {
			return err
		}
		if query != nil {
			return errors.New("a non-enabled savepoint opened a graph identity")
		}
		return nil
	}
	if err := check(graphPrefix); err != nil {
		t.Fatalf("legacy savepoint boundary: %v", err)
	}
	blanketRefusal := func(tx pgx.Tx, registration graphRegistration) (*pgx.QueuedQuery, error) {
		if _, place := graphPlaceOf(tx); place == graphSavepoint && registration.registered() {
			return nil, ErrGraphWriteInSavepoint
		}
		return graphPrefix(tx, registration)
	}
	if err := check(blanketRefusal); !errors.Is(err, ErrGraphWriteInSavepoint) {
		t.Fatalf("blanket savepoint refusal escaped the boundary assertion: %v", err)
	}
}

func TestLazyGraphLocksKeepTheirRefusalOrderAndEmptyCall(t *testing.T) {
	t.Parallel()
	state := graphState{
		documents: map[string]bool{"d": true},
		nodes:     []GraphNode{{Kind: "person", ID: "held"}},
		lazy:      map[GraphNode]struct{}{{Kind: "block", ID: "d#held"}: {}},
	}
	registration := graphRegistration{nodes: []GraphNode{
		{Kind: "person", ID: "held"}, {Kind: "session", ID: "z"},
		{Kind: "block", ID: "wrong#z"}, {Kind: "block", ID: "wrong#a"},
		{Kind: "block", ID: "d#held"}, {Kind: "block", ID: "wrong#a"},
	}}
	_, err := state.lock(registration)
	var refusal *GraphPlanError
	if !errors.As(err, &refusal) || refusal.Kind != "block" || refusal.ID != "wrong#a" ||
		refusal.Error() != `store: a later batch writes node block/wrong#a, which its graph transaction neither declared nor holds the document of exclusively` {
		t.Fatalf("lazy refusal = %v; want the first unheld inadmissible node in byte order", err)
	}
	query, err := state.lock(graphRegistration{nodes: []GraphNode{{Kind: "person", ID: "held"}, {Kind: "block", ID: "d#held"}}})
	if err != nil || query == nil || query.SQL != graphLockStatement {
		t.Fatalf("held-only batch lost its real empty lazy-lock call: query=%v error=%v", query, err)
	}
	for _, argument := range query.Arguments {
		array, ok := argument.([]string)
		if !ok || array == nil || len(array) != 0 {
			t.Fatalf("held-only lazy lock argument = %#v; want a non-nil empty array", argument)
		}
	}
}

func TestTransactionInstrumentationRefusesAnythingButAFreshPoolTransaction(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := context.Background()
	for _, before := range []string{"savepoint", "foreign", "nil", "cut", "enabled", "exec", "query", "query row", "batch", "copy", "prepare", "large objects", "connection", "commit", "rollback"} {
		t.Run(before, func(t *testing.T) {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			candidate := tx
			switch before {
			case "savepoint":
				candidate, err = tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer candidate.Rollback(ctx)
			case "foreign":
				candidate = tx.(*trackedTx).Tx
			case "nil":
				candidate = nil
			case "cut":
				candidate = &cutTx{Tx: tx}
			case "enabled":
				err = EnableGraphTransaction(tx, ServiceGraphWriter("instrument-refusal"))
			case "exec":
				_, err = tx.Exec(ctx, "select 1")
			case "query":
				var rows pgx.Rows
				rows, err = tx.Query(ctx, "select 1")
				if err == nil {
					rows.Close()
				}
			case "query row":
				var one int
				err = tx.QueryRow(ctx, "select 1").Scan(&one)
			case "batch":
				var batch pgx.Batch
				batch.Queue("select 1")
				err = tx.SendBatch(ctx, &batch).Close()
			case "copy":
				_, err = tx.CopyFrom(ctx, pgx.Identifier{"graph_document_gates"}, []string{"document_id"}, pgx.CopyFromRows([][]any{{"instrument-refusal"}}))
			case "prepare":
				_, err = tx.Prepare(ctx, "instrument_refusal", "select 1")
			case "large objects":
				_ = tx.LargeObjects()
			case "connection":
				_ = tx.Conn()
			case "commit":
				err = tx.Commit(ctx)
			case "rollback":
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatalf("prepare the %s control: %v", before, err)
			}
			called := false
			err = InstrumentTransactionForTest(candidate, func(driver pgx.Tx) pgx.Tx {
				called = true
				return driver
			})
			if !errors.Is(err, ErrNotInstrumentableForTest) || called {
				t.Fatalf("%s instrumentation = %v (wrapper called %t); want the named refusal without calling it", before, err, called)
			}
		})
	}
}

type instrumentedCommitTx struct {
	pgx.Tx
	atCommit func() error
	seen     *graphCommitTrace
}

func (t instrumentedCommitTx) Commit(ctx context.Context) error {
	if err := t.atCommit(); err != nil {
		return err
	}
	t.seen.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "commit"})
	return t.Tx.Commit(ctx)
}

func (t instrumentedCommitTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.seen.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: sql, Args: args})
	return t.Tx.Exec(ctx, sql, args...)
}

func (t instrumentedCommitTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	t.seen.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: batch})
	return t.Tx.SendBatch(ctx, batch)
}

func TestTransactionInstrumentationRetainsTheTrackedGraphCommitPath(t *testing.T) {
	t.Parallel()
	trace := new(graphCommitTrace)
	db := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	beforeCommit := false
	ctx := WithBeforeCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		beforeCommit = true
		_, err := tx.Exec(ctx, "select 'instrumented before commit'")
		return err
	})
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	top := tx.(*trackedTx)
	committed := false
	seen := new(graphCommitTrace)
	if err := InstrumentTransactionForTest(tx, func(driver pgx.Tx) pgx.Tx {
		return instrumentedCommitTx{Tx: driver, seen: seen, atCommit: func() error {
			queries := seen.statements()
			if !beforeCommit || !top.graph.sealed || len(queries) == 0 || queries[len(queries)-1] != graphSealStatement {
				return fmt.Errorf("driver COMMIT reached without BeforeCommit and the last-statement seal: %v", queries)
			}
			committed = true
			return nil
		}}
	}); err != nil {
		t.Fatal(err)
	}
	if err := EnableGraphTransaction(tx, ServiceGraphWriter("instrumented-commit")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		batch := NewWriteBatch(ctx)
		batch.RegisterGraphNode("person", "instrumented")
		batch.Queue("", "select 1")
		if err := batch.Send(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !committed || tx.(*trackedTx) != top {
		t.Fatal("instrumentation replaced the pool transaction or did not delegate its commit")
	}
	var identities int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from graph_transactions where service='instrumented-commit'`).Scan(&identities); err != nil || identities != 1 {
		t.Fatalf("instrumented commit stored %d graph identities, %v; want one", identities, err)
	}
	queries := trace.statements()
	for _, statement := range []string{graphOpenStatement, graphLockStatement, graphSealStatement, "commit"} {
		if !slices.Contains(queries, statement) {
			t.Fatalf("the real driver did not see %q: %v", statement, queries)
		}
		if !slices.Contains(seen.statements(), statement) {
			t.Fatalf("the instrument did not see %q: %v", statement, seen.statements())
		}
	}
}

// These are B's inert-close rows of the order proof. They measure a real deferred trigger's
// last row lock, graph work and seal, not an invented commit position. The active-close driver
// must repeat these schedules to prove position and link publication.
func TestAGraphTransactionTakesGatesThenNodeLocksThenItsPosition(t *testing.T) {
	t.Parallel()
	t.Run("deferred-tail-before-position", func(t *testing.T) {
		for _, operation := range []string{"commit", "BeforeCommit", "native BeforeCommit", "prepare"} {
			t.Run(operation, func(t *testing.T) {
				trace := new(graphCommitTrace)
				db := openTestStoreWithPool(t, func(c *pgxpool.Config) { c.ConnConfig.Tracer = trace })
				group := deferredTestGroup{"tail_feature", "pending_tail", "pending"}
				installDeferredTestGroups(t, db, []deferredTestGroup{group})
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				before := readDeferredPublication(t, ctx, db)
				lock := `select 1 from flush_test.last_row where id = 1 for update`
				if operation == "native BeforeCommit" {
					if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('TAIL','Deferred tail','alice')`); err != nil {
						t.Fatal(err)
					}
					if _, err := db.Pool.Exec(ctx, `insert into session_titles (session_id,title,titled_at) values ('ses_deferred_tail','Before the tail','2000-01-01')`); err != nil {
						t.Fatal(err)
					}
					lock = `select 1 from session_titles where session_id = 'ses_deferred_tail' for update`
				}
				holder, _ := beginTitlesWrite(t, db, "the tail's final row holder")
				if _, err := holder.Exec(ctx, lock); err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(context.Background())
				queue := operation == "commit"
				if !queue {
					ctx = WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
						if operation == "native BeforeCommit" {
							if _, err := tx.Exec(ctx, `insert into events (project_key,seq,type,actor,payload,notify,created_at)
								values ('TAIL',1,'project.created',$1::jsonb,'{}',false,clock_timestamp())`,
								sessionActor("ses_deferred_tail", "After the tail")); err != nil {
								return err
							}
						}
						return queueDeferredTestRows(ctx, tx, group, false)
					})
				}
				tx, probe := beginDeferredTestTransaction(t, ctx, db, "", []deferredTestGroup{group})
				if err := openDeferredTestPlan(ctx, tx, []deferredTestGroup{group}, queue, false); err != nil {
					t.Fatal(err)
				}
				identity, xid, pid := deferredTestIdentity(t, ctx, tx)
				var titleAtSeal string
				probe.beforeSeal = func(ctx context.Context, driver pgx.Tx) error {
					var err error
					probe.effects, err = readDeferredTestEffects(ctx, driver)
					if err == nil && operation == "native BeforeCommit" {
						err = driver.QueryRow(ctx, `select title from session_titles where session_id = 'ses_deferred_tail'`).Scan(&titleAtSeal)
					}
					return err
				}
				ended := make(chan error, 1)
				var running sync.WaitGroup
				running.Go(func() { ended <- finishDeferredTestTransaction(ctx, db, tx, operation) })
				// Release the holder and join the writer even when an assertion fails while it
				// is queued. No cleanup races a pgx connection still used by the writer.
				defer func() {
					_ = holder.Rollback(context.Background())
					cancel()
					running.Wait()
				}()
				testwait.Until(t, "the deferred tail's final row lock or its transaction's answer", func() (bool, bool) {
					if len(ended) != 0 {
						t.Fatalf("deferred-tail-before-position: tail never reached its final row lock: %v", <-ended)
					}
					waiting := waitsForALock(t, db, pid)
					return waiting, waiting
				})
				waitForPIDQueuedBehind(t, holder, pid)
				var rawLocks, query string
				const capture = `select (select coalesce(jsonb_agg(to_jsonb(l)), '[]'::jsonb)::text from pg_locks l where l.pid = $1), query from pg_stat_activity where pid = $1`
				if err := holder.QueryRow(ctx, capture, pid).Scan(&rawLocks, &query); err != nil {
					t.Fatal(err)
				}
				t.Logf("deferred-tail-before-position/%s capture SQL=%s args=[%d] pg_locks=%s query=%q", operation, capture, pid, rawLocks, query)
				if slices.Contains(trace.statements(), graphSealStatement) {
					t.Errorf("deferred-tail-before-position: final row lock queued after graph seal; backend=%d query=%q", pid, query)
				}
				if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "set constraints ") {
					t.Errorf("deferred-tail-before-position: final row lock is not inside the group flush; backend=%d query=%q", pid, query)
				}
				if got := readDeferredPublication(t, ctx, db); got != before {
					t.Errorf("deferred-tail-before-position: inert close drew or published before the last lock: before=%+v after=%+v", before, got)
				}
				// A disjoint ordinary writer completes while the tail remains held. A has
				// no active close, so this makes no claim about its position.
				other, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Rollback(context.Background())
				if err := EnableGraphTransaction(other, ServiceGraphWriter("disjoint-tail-writer")); err != nil {
					t.Fatal(err)
				}
				batch := NewWriteBatch(ctx)
				batch.RegisterGraphNode("person", "disjoint-tail-writer")
				batch.Queue("", "select 1")
				if err := batch.Send(ctx, other); err != nil {
					t.Fatal(err)
				}
				if err := other.Commit(ctx); err != nil {
					t.Fatalf("disjoint writer could not commit while the final tail row stayed held: %v", err)
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				endErr := testwait.Receive(t, "the deferred tail transaction", ended)
				running.Wait()
				if operation == "native BeforeCommit" && titleAtSeal != "After the tail" {
					t.Errorf("complete-native-tail-before-seal: deployed events_session_title left title=%q at seal; want BeforeCommit's new title", titleAtSeal)
				}
				if err := deferredTestReceipt(probe, []deferredTestGroup{group}, identity, xid, pid, endErr); err != nil {
					t.Fatal(err)
				}
				requireDeferredTestEffects(t, ctx, db, 2)
				if got := readDeferredPublication(t, ctx, db); got != before {
					t.Fatalf("inert-close row published a position, link or head revision: before=%+v after=%+v", before, got)
				}
			})
		}
	})
	t.Run("deferred-flush-actual-groups", func(t *testing.T) {
		for _, shape := range []string{"empty", "multiple", "removed old group", "quoted and same names"} {
			t.Run(shape, func(t *testing.T) {
				runDeferredTestGroups(t, shape, "")
			})
		}
	})
}

// Each control changes only SQL at the existing native driver seam. It must reach the real
// flush and fail the same receipt as the positive row; a build error is never a control result.
func TestDeferredFlushControlsRejectSemanticFaults(t *testing.T) {
	t.Parallel()
	for _, fault := range []struct{ name, shape, assertion string }{
		{"omit flush", "multiple", "complete-tail-before-seal"},
		{"flush after seal", "multiple", "complete-tail-before-seal"},
		{"omit live group", "multiple", "complete-tail-before-seal"},
		{"stale list", "removed old group", "selected-current-groups"},
		{"include graph close", "multiple", "graph-close-excluded"},
		{"ALL for empty", "empty", "empty-list-sends-no-SET"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			receipt, applied := runDeferredTestGroups(t, fault.shape, fault.name)
			if !applied {
				t.Fatal("semantic control never reached the native flush/seal boundary")
			}
			if receipt == nil || !strings.HasPrefix(receipt.Error(), fault.assertion+":") {
				t.Fatalf("control receipt = %v; want the positive row's %s assertion", receipt, fault.assertion)
			}
			t.Logf("control %q rejected by %s", fault.name, receipt)
		})
	}
}

func TestDeferredFlushRollsBackAnErrorOrAnOmittedDeclaredNode(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"tail error", "omitted node"} {
		t.Run(fault, func(t *testing.T) {
			db := openTestStore(t)
			ctx := testwait.Context(t)
			group := deferredTestGroup{"tail_feature", "pending_tail", "pending"}
			installDeferredTestGroups(t, db, []deferredTestGroup{group})
			before := readDeferredPublication(t, ctx, db)
			tx, probe := beginDeferredTestTransaction(t, ctx, db, "", []deferredTestGroup{group})
			if err := openDeferredTestPlan(ctx, tx, []deferredTestGroup{group}, false, fault == "omitted node"); err != nil {
				t.Fatal(err)
			}
			// In the error row, the first tail makes graph facts before the second refuses.
			if err := queueDeferredTestRows(ctx, tx, group, fault == "tail error"); err != nil {
				t.Fatal(err)
			}
			conn := tx.Conn()
			err := tx.Commit(ctx)
			var pgErr *pgconn.PgError
			code := "23514"
			if fault == "omitted node" {
				code = "GX009"
			}
			if !errors.As(err, &pgErr) || pgErr.Code != code {
				t.Errorf("deferred-flush-rollback: %s returned %v; want SQLSTATE %s before sealing, never a late lock", fault, err, code)
			}
			if probe.sealSeen {
				t.Error("deferred-flush-rollback: seal ran before the failing tail was flushed")
			}
			if conn.PgConn().TxStatus() != 'I' {
				t.Error("deferred-flush-rollback: failed flush did not end the native transaction")
			}
			requireDeferredTestEffects(t, ctx, db, 0)
			var identities, heads, sources int
			if err := db.Pool.QueryRow(ctx, `select
				(select count(*) from graph_transactions where service = 'deferred-flush-test'),
				(select count(*) from graph_node_heads where id like 'tail-node-%' or id = 'flush-open'),
				(select count(*) from tail_feature.pending)`).Scan(&identities, &heads, &sources); err != nil {
				t.Fatal(err)
			}
			if identities != 0 || heads != 0 || sources != 0 {
				t.Fatalf("deferred-flush-rollback: identity=%d heads=%d source rows=%d survived", identities, heads, sources)
			}
			if got := readDeferredPublication(t, ctx, db); got != before {
				t.Fatalf("failed flush published graph state: before=%+v after=%+v", before, got)
			}
		})
	}
}

type deferredTestGroup struct{ schema, name, relation string }

func (g deferredTestGroup) qualified() string {
	return pgx.Identifier{g.schema, g.name}.Sanitize()
}

func (g deferredTestGroup) table() string {
	return pgx.Identifier{g.schema, g.relation}.Sanitize()
}

func (g deferredTestGroup) node() string { return "tail-node-" + g.schema + "-" + g.relation }

// Only these fresh fixture objects are created. Deployed trigger definitions, WHEN predicates
// and the priority exclusive-marker twins are neither replaced nor disabled.
func installDeferredTestGroups(t *testing.T, db *Store, groups []deferredTestGroup) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `
		create schema flush_test;
		create table flush_test.last_row (id integer primary key);
		insert into flush_test.last_row values (1);
		create table flush_test.effects (
			group_schema text, group_name text, node_id text, asserted boolean,
			backend integer, xid xid8, identity uuid, sealed text, exclusive_marker text,
			tuple_seq bigint);
		create function flush_test.finish() returns trigger language plpgsql as $$
		declare
			tuple_seq bigint;
		begin
			perform 1 from flush_test.last_row where id = 1 for update;
			perform public.graph_tx_lock_nodes(array['person'], array[new.node_id]);
			if new.fail then
				raise exception using errcode = '23514', message = 'deferred tail rejected its second fact';
			end if;
			insert into public.graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event)
			values ('person',new.node_id,'person','project','live',clock_timestamp(),'{}',0)
			on conflict (kind,id) do nothing;
			insert into public.graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			values ('person',new.node_id,'tail_value','value',new.node_id,clock_timestamp(),'{}',0,new.asserted)
			returning seq into tuple_seq;
			insert into flush_test.effects values
				(tg_table_schema,tg_name,new.node_id,new.asserted,pg_backend_pid(),
				 pg_current_xact_id(),current_setting('dispatch.graph_transaction')::uuid,
				 nullif(current_setting('dispatch.graph_sealed',true),''),
				 current_setting('dispatch.priority_members_exclusive',true),tuple_seq);
			return null;
		end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		sql := "create schema if not exists " + pgx.Identifier{g.schema}.Sanitize() + "; " +
			"create table " + g.table() + " (node_id text, asserted boolean, fail boolean, relevant boolean); " +
			"create constraint trigger " + pgx.Identifier{g.name}.Sanitize() + " after insert on " + g.table() +
			" deferrable initially deferred for each row when (new.relevant) execute function flush_test.finish()"
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
}

func queueDeferredTestRows(ctx context.Context, tx pgx.Tx, g deferredTestGroup, fail bool) error {
	_, err := tx.Exec(ctx, "insert into "+g.table()+` values ($1,true,false,true), ($1,false,$2,true), ('not-declared',true,false,false)`, g.node(), fail)
	return err
}

func openDeferredTestPlan(ctx context.Context, tx pgx.Tx, groups []deferredTestGroup, queue, omit bool) error {
	if err := EnableGraphTransaction(tx, ServiceGraphWriter("deferred-flush-test")); err != nil {
		return err
	}
	batch := NewWriteBatch(ctx)
	batch.RegisterGraphNode("person", "flush-open")
	for _, g := range groups {
		if !omit {
			batch.RegisterGraphNode("person", g.node())
		}
	}
	batch.Queue("", "select 1")
	if err := batch.Send(ctx, tx); err != nil {
		return err
	}
	// Exercise the deployed immediate marker on both assertions and retractions of an
	// absent member. Empty-list transactions touch no eligible trigger relation.
	if len(groups) != 0 {
		if _, err := tx.Exec(ctx, `insert into priority_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			values ('issue','absent-tail-member','advances','priority','absent-tail-priority',now(),'{}',0,true),
			       ('issue','absent-tail-member','advances','priority','absent-tail-priority',now(),'{}',0,false)`); err != nil {
			return err
		}
	}
	if queue {
		for _, g := range groups {
			if err := queueDeferredTestRows(ctx, tx, g, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func beginDeferredTestTransaction(t *testing.T, ctx context.Context, db *Store, fault string, groups []deferredTestGroup) (pgx.Tx, *deferredTestDriver) {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	probe := &deferredTestDriver{fault: fault}
	for _, g := range groups {
		if !slices.Contains(probe.groups, g.qualified()) {
			probe.groups = append(probe.groups, g.qualified())
		}
	}
	if err := InstrumentTransactionForTest(tx, func(driver pgx.Tx) pgx.Tx {
		probe.Tx = driver
		return probe
	}); err != nil {
		t.Fatal(err)
	}
	return tx, probe
}

func deferredTestIdentity(t *testing.T, ctx context.Context, tx pgx.Tx) (identity, xid string, pid int32) {
	t.Helper()
	if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction'), pg_current_xact_id()::text, pg_backend_pid()`).Scan(&identity, &xid, &pid); err != nil {
		t.Fatal(err)
	}
	return
}

func finishDeferredTestTransaction(ctx context.Context, db *Store, tx pgx.Tx, operation string) error {
	if operation != "prepare" {
		return tx.Commit(ctx)
	}
	gid := fmt.Sprintf("deferred-tail-%d-%d", os.Getpid(), tx.Conn().PgConn().PID())
	if err := PrepareTransaction(ctx, tx, gid); err != nil {
		return err // Disabled PREPARE is a missing runner prerequisite, not a passing proof.
	}
	defer db.Pool.Exec(context.Background(), "rollback prepared "+QuoteLiteral(gid))
	var visible int
	if err := db.Pool.QueryRow(ctx, `select
		(select count(*) from flush_test.effects) +
		(select count(*) from graph_nodes where id like 'tail-node-%') +
		(select count(*) from graph_tuples where from_id like 'tail-node-%') +
		(select count(*) from graph_transactions where service = 'deferred-flush-test') +
		(select count(*) from graph_node_heads where id = 'flush-open' or id like 'tail-node-%')`).Scan(&visible); err != nil {
		return err
	}
	if visible != 0 {
		return fmt.Errorf("prepared tail published %d identity, fact, head or effect rows before COMMIT PREPARED", visible)
	}
	_, err := db.Pool.Exec(ctx, "commit prepared "+QuoteLiteral(gid))
	return err
}

type deferredTestEffect struct {
	schema, group, node, xid, identity, sealed, marker string
	asserted                                           bool
	pid                                                int32
}

func readDeferredTestEffects(ctx context.Context, tx pgx.Tx) ([]deferredTestEffect, error) {
	rows, err := tx.Query(ctx, `select e.group_schema,e.group_name,e.node_id,e.asserted,e.backend,e.xid::text,e.identity::text,
		coalesce(e.sealed,''),coalesce(e.exclusive_marker,'')
		from flush_test.effects e join public.graph_tuples t on t.seq = e.tuple_seq
		join public.graph_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.asserted = e.asserted and t.from_id = e.node_id
		order by e.group_schema,e.group_name,e.node_id,e.asserted`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var effects []deferredTestEffect
	for rows.Next() {
		var e deferredTestEffect
		if err := rows.Scan(&e.schema, &e.group, &e.node, &e.asserted, &e.pid, &e.xid, &e.identity, &e.sealed, &e.marker); err != nil {
			return nil, err
		}
		effects = append(effects, e)
	}
	return effects, rows.Err()
}

type deferredTestDriver struct {
	pgx.Tx
	fault      string
	groups     []string
	sent       []string
	delayed    []string
	applied    bool
	sealSeen   bool
	effects    []deferredTestEffect
	beforeSeal func(context.Context, pgx.Tx) error
}

func (d *deferredTestDriver) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == graphSealStatement {
		if d.fault == "ALL for empty" {
			d.applied = true
			d.sent = append(d.sent, "set constraints all immediate")
			if _, err := d.Tx.Exec(ctx, d.sent[len(d.sent)-1]); err != nil {
				return pgconn.CommandTag{}, err
			}
		}
		d.sealSeen = true
		if d.beforeSeal != nil {
			if err := d.beforeSeal(ctx, d.Tx); err != nil {
				return pgconn.CommandTag{}, err
			}
		}
		tag, err := d.Tx.Exec(ctx, sql, args...)
		if err == nil {
			for _, delayed := range d.delayed {
				if _, err := d.Tx.Exec(ctx, delayed); err != nil {
					return pgconn.CommandTag{}, err
				}
			}
		}
		return tag, err
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "set constraints ") {
		switch d.fault {
		case "omit flush", "flush after seal":
			d.applied = true
			if d.fault == "flush after seal" {
				d.delayed = append(d.delayed, sql)
			}
			return pgconn.NewCommandTag("SET CONSTRAINTS"), nil
		case "omit live group":
			d.applied = true
			sql = "set constraints " + strings.Join(d.groups[:1], ", ") + " immediate"
		case "stale list":
			d.applied = true
			sql = `set constraints "public"."priority_tuples_priority_members" immediate`
		case "include graph close":
			d.applied = true
			sql = "set constraints " + strings.Join(append(slices.Clone(d.groups), `"public"."graph_transactions_close"`), ", ") + " immediate"
		}
		d.sent = append(d.sent, sql)
	}
	return d.Tx.Exec(ctx, sql, args...)
}

func deferredTestReceipt(d *deferredTestDriver, groups []deferredTestGroup, identity, xid string, pid int32, endErr error) error {
	if len(groups) == 0 && len(d.sent) != 0 {
		return fmt.Errorf("empty-list-sends-no-SET: sent %v; end=%v", d.sent, endErr)
	}
	var pgErr *pgconn.PgError
	if errors.As(endErr, &pgErr) {
		if pgErr.Code == "42704" {
			return fmt.Errorf("selected-current-groups: selected a retired or wrongly qualified group: %w", endErr)
		}
		if pgErr.Code == "P0001" && strings.Contains(pgErr.Message, "was closed before its commit") {
			return fmt.Errorf("graph-close-excluded: group flush fired the graph close: %w", endErr)
		}
	}
	if len(d.effects) != 2*len(groups) {
		return fmt.Errorf("complete-tail-before-seal: got %d real graph facts at seal, want %d; SET=%v end=%v", len(d.effects), 2*len(groups), d.sent, endErr)
	}
	for _, g := range groups {
		for _, asserted := range []bool{true, false} {
			if !slices.ContainsFunc(d.effects, func(e deferredTestEffect) bool {
				return e.schema == g.schema && e.group == g.name && e.node == g.node() && e.asserted == asserted &&
					e.identity == identity && e.xid == xid && e.pid == pid && e.sealed == "" && e.marker == "on"
			}) {
				return fmt.Errorf("complete-tail-before-seal: missing %s/%s asserted=%v on identity=%s xid=%s backend=%d with the exclusive marker intact; effects=%+v", g.qualified(), g.node(), asserted, identity, xid, pid, d.effects)
			}
		}
	}
	if endErr != nil {
		return fmt.Errorf("flush-commit-or-prepare: %w", endErr)
	}
	if !d.sealSeen {
		return fmt.Errorf("complete-tail-before-seal: the commit path never sealed")
	}
	// These are identifiers created by the test, not guessed deparser or pg_locks fixtures.
	// Database effects above prove both assertion and retraction work for every selected group.
	for _, name := range d.groups {
		mentions := 0
		for _, sql := range d.sent {
			mentions += strings.Count(sql, name)
		}
		if mentions != 1 {
			return fmt.Errorf("selected-current-groups: %s appeared %d times in %v; want one quoted schema-qualified group", name, mentions, d.sent)
		}
	}
	return nil
}

func runDeferredTestGroups(t *testing.T, shape, fault string) (error, bool) {
	t.Helper()
	db := openTestStore(t)
	ctx := testwait.Context(t)
	groups := []deferredTestGroup{{"feature_one", "tail_a", "pending_a"}, {"feature_two", "tail_b", "pending_b"}}
	switch shape {
	case "empty":
		groups = nil
	case "removed old group":
		groups = groups[1:]
	case "quoted and same names":
		groups = []deferredTestGroup{
			{`Tail "One`, `MiXeD "Tail`, `Pending "Rows`},
			{"Tail Two", `MiXeD "Tail`, "Pending Rows"},
			// One schema/name group can have more than one trigger relation.
			{`Tail "One`, `MiXeD "Tail`, "Second Rows"},
		}
	}
	foreign := deferredTestGroup{"other_backend", "tail_a", "not_ours"}
	installDeferredTestGroups(t, db, append(slices.Clone(groups), foreign))
	if shape == "removed old group" {
		if _, err := db.Pool.Exec(ctx, `drop trigger if exists priority_tuples_priority_members on public.priority_tuples`); err != nil {
			t.Fatal(err)
		}
		var retired int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_constraint where connamespace = 'public'::regnamespace and conname = 'priority_tuples_priority_members'`).Scan(&retired); err != nil || retired != 0 {
			t.Fatalf("removed group's actual catalog count=%d: %v", retired, err)
		}
	}
	before := readDeferredPublication(t, ctx, db)
	other, otherPID := beginTitlesWrite(t, db, "the unrelated relation's owner")
	if _, err := other.Exec(ctx, "select 1 from "+foreign.table()); err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	tx, probe := beginDeferredTestTransaction(t, ctx, db, fault, groups)
	if err := openDeferredTestPlan(ctx, tx, groups, true, false); err != nil {
		t.Fatal(err)
	}
	identity, xid, pid := deferredTestIdentity(t, ctx, tx)
	if pid == otherPID {
		t.Fatal("the unrelated relation fixture did not get an independent backend")
	}
	probe.beforeSeal = func(ctx context.Context, driver pgx.Tx) error {
		var err error
		probe.effects, err = readDeferredTestEffects(ctx, driver)
		return err
	}
	// Capture the catalog and lock ownership as structured live rows, without a static
	// pg_get_* or pg_locks parser expectation. The first canonical run retains this output.
	const capture = `select coalesce(jsonb_agg(jsonb_build_object(
		'schema',n.nspname,'group',c.conname,'trigger_relation',t.tgrelid::regclass::text,
		'backend',l.pid,'granted',l.granted,'mode',l.mode) order by n.nspname,c.conname,l.pid), '[]'::jsonb)::text
		from pg_constraint c join pg_namespace n on n.oid = c.connamespace
		join pg_trigger t on t.tgconstraint = c.oid
		left join pg_locks l on l.relation = t.tgrelid and l.locktype = 'relation'
		and l.database = (select oid from pg_database where datname = current_database())
		where c.condeferrable`
	var catalog string
	if err := tx.QueryRow(ctx, capture).Scan(&catalog); err != nil {
		t.Fatal(err)
	}
	t.Logf("deferred-flush-actual-groups/%s/%s identity=%s xid=%s backend=%d other_backend=%d capture SQL=%s catalog=%s", shape, fault, identity, xid, pid, otherPID, capture, catalog)
	endErr := tx.Commit(ctx)
	receipt := deferredTestReceipt(probe, groups, identity, xid, pid, endErr)
	for _, sql := range probe.sent {
		if strings.Contains(sql, foreign.qualified()) {
			receipt = fmt.Errorf("selected-current-groups: selected %s held only by backend %d, not %d", foreign.qualified(), otherPID, pid)
		}
	}
	if fault == "" {
		if receipt != nil {
			t.Fatal(receipt)
		}
		requireDeferredTestEffects(t, ctx, db, 2*len(groups))
	} else {
		requireDeferredTestEffects(t, ctx, db, 0)
	}
	if got := readDeferredPublication(t, ctx, db); got != before {
		t.Fatalf("inert close or failed flush published state: before=%+v after=%+v", before, got)
	}
	return receipt, probe.applied
}

func requireDeferredTestEffects(t *testing.T, ctx context.Context, db *Store, want int) {
	t.Helper()
	var effects, tuples, nodes int
	if err := db.Pool.QueryRow(ctx, `select
		(select count(*) from flush_test.effects),
		(select count(*) from graph_tuples where from_id like 'tail-node-%'),
		(select count(*) from graph_nodes where id like 'tail-node-%')`).Scan(&effects, &tuples, &nodes); err != nil {
		t.Fatal(err)
	}
	if effects != want || tuples != want || (want == 0 && nodes != 0) || (want != 0 && nodes != want/2) {
		t.Fatalf("complete-tail-atomicity: effects=%d tuples=%d nodes=%d; want effects/tuples=%d nodes=%d", effects, tuples, nodes, want, want/2)
	}
}

type deferredPublication struct {
	positions, tuples, relations, values, events, epochs, heads, horizon int
	sequence                                                             int64
	called                                                               bool
}

func readDeferredPublication(t *testing.T, ctx context.Context, db *Store) deferredPublication {
	t.Helper()
	var p deferredPublication
	if err := db.Pool.QueryRow(ctx, `select
		(select count(*) from graph_commit_positions), (select count(*) from graph_tuple_transactions),
		(select count(*) from graph_relation_heads), (select count(*) from graph_value_heads),
		(select count(*) from graph_transaction_events), (select count(*) from graph_read_epochs),
		(select count(*) from graph_node_heads where last_seq <> 0 or last_transaction_id is not null or last_position is not null),
		(select count(*) from graph_horizon), last_value, is_called from graph_commit_position_seq`).Scan(
		&p.positions, &p.tuples, &p.relations, &p.values, &p.events, &p.epochs, &p.heads, &p.horizon, &p.sequence, &p.called); err != nil {
		t.Fatal(err)
	}
	return p
}
