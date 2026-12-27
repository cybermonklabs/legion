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

	"github.com/sjawhar/envoy/internal/dispatch/store/graphmigrationtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
		historical := graphMigrationHistory(t)
		for _, migration := range migrations {
			if migration.Name == graphProtocolFoundationFile || !strings.Contains(strings.ToLower(migration.SQL), "graph_tx_seal") {
				continue
			}
			if refused := graphmigrationtest.GraphMigrationRefusals(migration, graphProtocolFoundation, false, historical); len(refused) != 0 {
				t.Errorf("%s: %s", migration.Name, strings.Join(refused, "; "))
			}
		}
		for name, body := range map[string]string{
			"raw sender":          `package store; func bad(tx any) { tx.Exec(nil, "select graph_tx_seal()") }`,
			"concatenated sender": `package store; func bad(tx any) { tx.Exec(nil, "select graph_tx_" + "seal()") }`,
			"statement alias":     `package store; var alias = graphSealStatement`,
			"tail builder alias":  `package store; func bad(t *trackedTx) { alias := t.graph.commitTail; _ = alias }`,
			"tail sender alias":   `package store; func bad(t *trackedTx) { alias := t.sendCommitTail; _ = alias }`,
			"last batch alias":    `package store; var alias = lastBatchTail`,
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
		const (
			dryRunWitness = "internal/dispatch/api/premortem_convert_test.go"
			routeWitness  = "internal/dispatch/api/route_xid_window_test.go"
			docsWitness   = "internal/dispatch/docs/xid_window_test.go"
		)
		for _, observation := range []struct {
			path       string
			body       string
			comparison bool
		}{
			{dryRunWitness, `package api; import "strings"; func TestADryRunConvertsInARollbackOnlyTransaction(statement string) { _ = strings.Contains(statement, "graph_tx_seal(") }`, true},
			{dryRunWitness, `package api; import "strings"; func TestADryRunConvertsInARollbackOnlyTransaction(tx any, statement string) { _ = strings.Contains(statement, "graph_tx_seal("); tx.Exec(nil, "select public.graph_tx_seal()") }`, false},
			{dryRunWitness, `package api; import "strings"; func TestADryRunConvertsInARollbackOnlyTransaction() { _ = strings.Contains("select public.graph_tx_seal()", "graph_tx_seal(") }`, false},
			{dryRunWitness, `package api; func TestADryRunConvertsInARollbackOnlyTransaction() string { return "graph_tx_seal(" }`, false},
			{routeWitness, `package api; import "strings"; func TestXidWindowRouteTable(batch string) { _ = strings.HasSuffix(batch, "select public.graph_tx_seal()") }`, true},
			{routeWitness, `package api; import "strings"; func TestXidWindowRouteTable(tx any, batch string) { _ = strings.HasSuffix(batch, "select public.graph_tx_seal()"); tx.Exec(nil, "select public.graph_tx_seal()") }`, false},
			{routeWitness, `package api; import "strings"; func TestXidWindowRouteTable(strings interface{ HasSuffix(string, string) bool }, batch string) { _ = strings.HasSuffix(batch, "select public.graph_tx_seal()") }`, false},
			{routeWitness, `package api
				import "strings"
				var _ = strings.Contains
				type observer[T interface{ HasSuffix(string) bool }] struct{ target T }
				func (o observer[strings]) TestXidWindowRouteTable() {
					_ = strings.HasSuffix(o.target, "select public.graph_tx_seal()")
				}
			`, false},
			{docsWitness, `package docs; import "strings"; func checkXidWindowSettlementVersionWrite(previous string) { _ = strings.Contains(previous, "select public.graph_tx_seal()") }`, true},
			{docsWitness, `package docs; func checkXidWindowSettlementVersionWrite() string { return "select public.graph_tx_seal()" }`, false},
		} {
			err := onlyGraphSealCallers(fstest.MapFS{observation.path: &fstest.MapFile{Data: []byte(observation.body)}})
			if observation.comparison {
				if err == nil || !strings.Contains(err.Error(), "incomplete tree") {
					t.Fatalf("comparison-only seal observer was refused as a sender: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), observation.path) {
				t.Fatalf("a seal expression outside the comparison needle was not refused: %v", err)
			}
		}
		// A tree the walk cannot see, such as a runfiles tree without packages/envoy, holds no
		// unapproved sender, yet it is no census either.
		if err := onlyGraphSealCallers(fstest.MapFS{}); err == nil || !strings.Contains(err.Error(), "incomplete tree") {
			t.Fatalf("an empty tree was not refused as incomplete: %v", err)
		}
	})
}

// TestTheCommitPathsSealLastBeforeCommitOrPrepare traces the real driver: after every BeforeCommit
// statement comes the commit tail - the head update of the node the batch wrote, the flush of the
// deferred constraint groups, which finds none here, and the seal - immediately before COMMIT or
// PREPARE; a rollback, a failed BeforeCommit and a transaction with no graph open send no head
// update, no flush and no seal.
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
				return sendGraphBatch(ctx, tx, "commit-path")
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
					if err := tx.Commit(ctx); !errors.Is(err, stepError) {
						t.Fatalf("commit = %v; want an error wrapping %v", err, stepError)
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
				if isGraphSeal(statement) {
					seals = append(seals, index)
				}
			}
			if operation == "rollback" || operation == "failed BeforeCommit" || operation == "ordinary batch" {
				for _, statement := range statements {
					if isGraphSeal(statement) || statement == graphHeadsStatement || statement == graphFlushStatement || isFlush(statement) {
						t.Fatalf("%s sent a seal, a head update or a flush: %v", operation, statements)
					}
				}
				return
			}
			if len(seals) != 1 {
				t.Fatalf("%s sent %d seals: %v", operation, len(seals), statements)
			}
			at := seals[0]
			if at < 3 || at+1 >= len(statements) || statements[at-3] != "select 'before commit'" || statements[at-2] != graphHeadsStatement || statements[at-1] != graphFlushStatement || (statements[at+1] != "commit" && !strings.HasPrefix(statements[at+1], "prepare transaction ")) {
				t.Fatalf("seal was not immediately after BeforeCommit, the head update and the flush, and before COMMIT/PREPARE: %v", statements)
			}
		})
	}
}

// Raw seal calls below are protocol fault fixtures, not another production sender, and the c-order
// driver's one entry reads the seal's text in a statement trace and sends none. Keeping the
// function names as well as the paths means a new fixture is an explicit census change. A
// top-level migration-text constant, such as a fixture's closing seal and close firing, is listed
// under "", the name the walk gives a declaration that is not a function.
var rawGraphSealFixtures = map[string][]string{
	"internal/dispatch/graphstore/transaction_schema_test.go": {
		"TestTheProtocolOpenLocksAndRecordsItsCompletePlan", "TestTheProtocolRefusesAnIncompleteOrSealedPlan",
		"TestTheInertCloseRefusesEveryEarlyFiring", "TestDeclaredHeadsLockPresentAndAbsentRowsAtTheirSortedPlace", "TestGatesAreCreatedAndTakenInByteOrder",
	},
	"internal/dispatch/graphstore/transaction_plan_test.go":              {"TestABatchAfterTheSealIsRefused"},
	"internal/dispatch/store/graph_migration_refusal_test.go":            {"TestANotedAppendRecordsOnlyItsOwnTupleSequences"},
	"internal/dispatch/store/graph_migration_accounting_helpers_test.go": {""},
	// The apply-order test's seed fills the protocol's tables with one sealed transaction.
	"internal/dispatch/store/apply_order_test.go":  {""},
	"cmd/dispatch/graph_transaction_order_test.go": {"isGraphSealStatement"},
}

// onlyGraphSealCallers refuses each Go or SQL source of source that names the seal outside the
// commit tail and its named fixtures, and refuses a walk that never met the seal's one Go
// definition, its one Go builder and its one SQL definition: a tree missing them is no census.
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
			definitionDown := path == "internal/dispatch/store/migrations/"+strings.TrimSuffix(graphProtocolFoundationFile, ".up.sql")+".down.sql" && !strings.Contains(strings.ToLower(string(text)), "select ")
			// The lock probe applies this fixture through the same migration runner.
			lockProbe := path == "cmd/dispatch/testdata/99990101000000_graph_lock_following.up.sql"
			if migration || definitionDown || lockProbe || strings.HasPrefix(path, "internal/dispatch/store/testdata/graph_migration/") || strings.HasPrefix(path, "internal/dispatch/store/testdata/graph_migration_census/") {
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
		comparisonImport := slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool {
			return spec.Name == nil && spec.Path.Value == `"strings"`
		})
		for _, declaration := range file.Decls {
			function := ""
			fn, isFunction := declaration.(*ast.FuncDecl)
			if isFunction {
				function = fn.Name.Name
			}
			// A trace comparison may read the seal only as a literal second
			// argument to strings.Contains or strings.HasSuffix.
			needleText := ""
			switch path + "#" + function {
			case "internal/dispatch/api/premortem_convert_test.go#TestADryRunConvertsInARollbackOnlyTransaction":
				needleText = "graph_tx_seal("
			case "internal/dispatch/api/route_xid_window_test.go#TestXidWindowRouteTable",
				"internal/dispatch/docs/xid_window_test.go#checkXidWindowSettlementVersionWrite":
				needleText = graphSealStatement
			}
			var observationNeedles map[ast.Expr]bool
			if isFunction && fn.Recv == nil && comparisonImport && needleText != "" {
				ast.Inspect(declaration, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok || len(call.Args) != 2 {
						return true
					}
					selector, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || (selector.Sel.Name != "Contains" && (selector.Sel.Name != "HasSuffix" || needleText != graphSealStatement)) {
						return true
					}
					pkg, ok := selector.X.(*ast.Ident)
					if !ok || pkg.Name != "strings" || pkg.Obj != nil {
						return true
					}
					needle, ok := call.Args[1].(*ast.BasicLit)
					if !ok {
						return true
					}
					if value, known := migrationSourceString(needle); known && value == needleText {
						if observationNeedles == nil {
							observationNeedles = make(map[ast.Expr]bool)
						}
						observationNeedles[needle] = true
					}
					return true
				})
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
						// The graph migration reader and its fixtures read the seal as migration text: the
						// package imports no driver, so nothing in it sends one.
						reader := strings.HasPrefix(path, "internal/dispatch/store/graphmigrationtest/")
						// The catalog test names a signature as data, not an execution.
						catalog := path == "internal/dispatch/graphstore/transaction_schema_test.go" && function == "TestGraphSideObjectsHaveTheRequiredCatalogSemantics" && value == "public.graph_tx_seal()"
						observer := observationNeedles[expression]
						if definition {
							definitions++
						}
						if !definition && !fixture && !reader && !catalog && !observer {
							refused = fmt.Errorf("%s#%s names a graph seal outside the commit path or its named fault fixture", path, function)
						}
					}
				}
				if identifier, ok := node.(*ast.Ident); ok && identifier.Name == "graphSealStatement" {
					if path == "internal/dispatch/store/graph_transaction.go" && function == "commitTail" {
						senders++
					}
					if !((path == "internal/dispatch/store/graph_transaction.go" && function == "") || (path == "internal/dispatch/store/graph_transaction.go" && function == "commitTail")) {
						refused = fmt.Errorf("%s#%s aliases or sends the seal statement outside graphState.commitTail", path, function)
					}
				}
				if identifier, ok := node.(*ast.Ident); ok && identifier.Name == "lastBatchTail" && strings.HasPrefix(path, "internal/dispatch/store/") && !strings.HasSuffix(path, "_test.go") {
					if !((path == "internal/dispatch/store/graph_transaction.go" && function == "lastBatchTail") || (path == "internal/dispatch/store/writebatch.go" && function == "send")) {
						refused = fmt.Errorf("%s#%s calls or aliases lastBatchTail outside the last write batch", path, function)
					}
				}
				if selector, ok := node.(*ast.SelectorExpr); ok && strings.HasPrefix(path, "internal/dispatch/store/") && !strings.HasSuffix(path, "_test.go") {
					switch selector.Sel.Name {
					case "commitTail":
						if !((path == "internal/dispatch/store/pool.go" && function == "sendCommitTail") || (path == "internal/dispatch/store/graph_transaction.go" && function == "lastBatchTail")) {
							refused = fmt.Errorf("%s#%s calls or aliases graphState.commitTail outside the commit path and the last write batch", path, function)
						}
					case "sendCommitTail":
						if path != "internal/dispatch/store/pool.go" || function != "prepareCommit" {
							refused = fmt.Errorf("%s#%s calls or aliases trackedTx.sendCommitTail outside the commit path", path, function)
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
		return fmt.Errorf("the seal census read an incomplete tree: %d Go definitions, %d Go builders and %d SQL definitions of the seal; want one of each", definitions, senders, sqlDefinitions)
	}
	return nil
}

type graphCommitTrace struct {
	mu                sync.Mutex
	queries           []string
	lastLazyArguments []any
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
		if strings.Contains(query.SQL, "graph_tx_lock_nodes(") {
			t.lastLazyArguments = slices.Clone(query.Arguments)
		}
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

func (t *graphCommitTrace) lazyArguments() []any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.lastLazyArguments)
}

// isGraphSeal reports whether statement is the seal the commit path sends: the one test file the
// census lets name it, so graph_commit_flush_test.go reads a trace's seal through it.
func isGraphSeal(statement string) bool { return statement == graphSealStatement }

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

func TestGraphTransactionRecordsAKnownOperationSummary(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	for _, summary := range []string{"Backfill ask nodes", ""} {
		service := "graph-summary-test/" + summary
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			writer := ServiceGraphWriter(service)
			if summary != "" {
				writer = writer.WithSummary(summary)
			}
			if err := EnableGraphTransaction(tx, writer); err != nil {
				return err
			}
			return sendGraphBatch(ctx, tx, service, tupleFromPerson(service))
		}); err != nil {
			t.Fatal(err)
		}
		var stored *string
		if err := db.Pool.QueryRow(ctx, `select summary from graph_transactions where service = $1`, service).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if summary == "" {
			if stored != nil {
				t.Errorf("unspecified operation summary = %q, want SQL NULL", *stored)
			}
		} else if stored == nil {
			t.Errorf("operation summary is SQL NULL, want %q", summary)
		} else if *stored != summary {
			t.Errorf("operation summary = %q, want %q", *stored, summary)
		}
	}
}

func TestLazyGraphLocksKeepTheirRefusalOrderAndEmptyCall(t *testing.T) {
	t.Parallel()
	trace := new(graphCommitTrace)
	db := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := EnableGraphTransaction(tx, ServiceGraphWriter("lazy-lock-test")); err != nil {
		t.Fatal(err)
	}
	write := func(nodes ...GraphNode) error {
		return RunWrite(ctx, tx, func(b *WriteBatch) error {
			for _, node := range nodes {
				b.RegisterGraphNode(node.Kind, node.ID)
			}
			b.Queue("", "select 1")
			return nil
		})
	}
	held := GraphNode{Kind: "person", ID: "held"}
	lazy := GraphNode{Kind: "block", ID: "d#held"}
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		b.RegisterGraphNode(held.Kind, held.ID)
		b.RegisterGraphDocument("d", true)
		b.Queue("", "select 1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := write(lazy); err != nil {
		t.Fatal(err)
	}
	before := len(trace.statements())
	err = write(held, GraphNode{Kind: "session", ID: "z"},
		GraphNode{Kind: "block", ID: "wrong#z"}, GraphNode{Kind: "block", ID: "wrong#a"},
		lazy, GraphNode{Kind: "block", ID: "wrong#a"})
	var refusal *GraphPlanError
	if !errors.Is(err, ErrGraphPlanExpanded) || !errors.As(err, &refusal) ||
		refusal.Kind != "block" || refusal.ID != "wrong#a" || refusal.Document != "" {
		t.Fatalf("lazy refusal = %v; want the first unheld inadmissible node in byte order", err)
	}
	if sent := trace.statements()[before:]; len(sent) != 0 {
		t.Fatalf("the rejected plan sent statements: %v", sent)
	}
	if err := write(held, lazy); err != nil {
		t.Fatalf("the held-only batch could not run its empty lazy lock: %v", err)
	}
	sent := trace.statements()[before:]
	if len(sent) != 2 || !strings.Contains(sent[0], "graph_tx_lock_nodes(") || sent[1] != "select 1" {
		t.Fatalf("the held-only batch sent %v; want the lock call before the batch query", sent)
	}
	args := trace.lazyArguments()
	if len(args) != 2 {
		t.Fatalf("the held-only batch sent %d lock arguments, want two arrays", len(args))
	}
	for _, arg := range args {
		if array, ok := arg.([]string); !ok || array == nil || len(array) != 0 {
			t.Errorf("the held-only batch sent lock argument %#v, want a non-nil empty array", arg)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Every entry (Pool.Begin, Pool.BeginTx, BeginOn) puts the instrument its context names under the
// transaction it begins, right after its BEGIN, so the instrument sees every later statement, the
// COMMIT included. A transaction begun under a context that names none, and one whose wrap answers
// nil, runs on its driver transaction alone.
func TestTheTransactionInstrumentSeesEveryStatementAfterBegin(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	for _, entry := range []string{"begin", "begin-tx", "begin-on", "nil wrap", "none"} {
		t.Run(entry, func(t *testing.T) {
			ctx := context.Background()
			seen := new(graphCommitTrace)
			wrap := func(driver pgx.Tx) pgx.Tx {
				return instrumentedCommitTx{Tx: driver, seen: seen, atCommit: func() error { return nil }}
			}
			var tx pgx.Tx
			var err error
			switch entry {
			case "begin":
				tx, err = db.Pool.Begin(WithTransactionInstrumentForTest(ctx, wrap))
			case "begin-tx":
				tx, err = db.Pool.BeginTx(WithTransactionInstrumentForTest(ctx, wrap), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			case "begin-on":
				tx, err = BeginOn(WithTransactionInstrumentForTest(ctx, wrap), pinnedConn(t, db, new(graphCommitTrace)), pgx.TxOptions{})
			case "nil wrap":
				tx, err = db.Pool.Begin(WithTransactionInstrumentForTest(ctx, func(pgx.Tx) pgx.Tx { return nil }))
			case "none":
				tx, err = db.Pool.Begin(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "select 'instrumented'"); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			want := []string{"select 'instrumented'", "commit"}
			if entry == "nil wrap" || entry == "none" {
				want = nil
			}
			if got := seen.statements(); !slices.Equal(got, want) {
				t.Fatalf("the instrument saw %q; want %q", got, want)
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
	var top *trackedTx
	committed := false
	seen := new(graphCommitTrace)
	tx, err := db.Pool.Begin(WithTransactionInstrumentForTest(ctx, func(driver pgx.Tx) pgx.Tx {
		return instrumentedCommitTx{Tx: driver, seen: seen, atCommit: func() error {
			queries := seen.statements()
			if !beforeCommit || !top.graph.sealed || len(queries) == 0 || queries[len(queries)-1] != graphSealStatement {
				return fmt.Errorf("driver COMMIT reached without BeforeCommit and the last-statement seal: %v", queries)
			}
			committed = true
			return nil
		}}
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	top = tx.(*trackedTx)
	if err := EnableGraphTransaction(tx, ServiceGraphWriter("instrumented-commit")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := sendGraphBatch(ctx, tx, "instrumented"); err != nil {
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

func TestRollbackOnlyAppliesToEveryStoreTransactionEntry(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"begin", "begin-tx", "begin-on"} {
		for _, ending := range []string{"commit", "prepare"} {
			t.Run(entry+"/"+ending, func(t *testing.T) {
				trace := new(graphCommitTrace)
				db := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
				flushExec(t, db, "create table rollback_only_rows (id integer primary key)")
				called := false
				ctx := WithBeforeCommit(WithRollbackOnly(t.Context()), func(context.Context, pgx.Tx) error {
					called = true
					return nil
				})
				at := len(trace.statements())
				var tx pgx.Tx
				var err error
				switch entry {
				case "begin":
					tx, err = db.Pool.Begin(ctx)
				case "begin-tx":
					tx, err = db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				case "begin-on":
					tx, err = BeginOn(ctx, pinnedConn(t, db, trace), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				}
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if !RollbackOnly(tx) {
					t.Fatal("store entry lost the rollback-only mark")
				}
				nested, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if RollbackOnly(nested) {
					t.Fatal("a savepoint claimed to be a top-level rollback-only transaction")
				}
				if err := nested.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := EnableGraphTransaction(tx, ServiceGraphWriter("rollback-only-entry")); err != nil {
					t.Fatal(err)
				}
				if err := sendGraphBatch(ctx, tx, "rollback-only-entry", "insert into rollback_only_rows values (1)"); err != nil {
					t.Fatal(err)
				}
				var own int
				if err := tx.QueryRow(ctx, "select count(*) from rollback_only_rows").Scan(&own); err != nil || own != 1 {
					t.Fatalf("rollback-only transaction did not execute its real write: own=%d err=%v", own, err)
				}
				if ending == "commit" {
					err = tx.Commit(t.Context())
				} else {
					gid := fmt.Sprintf("rollback-only-%s-%d", entry, tx.Conn().PgConn().PID())
					err = PrepareTransaction(t.Context(), tx, gid)
					if err == nil {
						if _, cleanup := db.Pool.Exec(t.Context(), "rollback prepared "+QuoteLiteral(gid)); cleanup != nil {
							t.Fatalf("clean up the unexpected prepared transaction: %v", cleanup)
						}
					}
				}
				if !errors.Is(err, ErrRollbackOnly) || called {
					t.Fatalf("%s/%s = %v, BeforeCommit=%t; want ErrRollbackOnly before the step", entry, ending, err, called)
				}
				for _, statement := range trace.statements()[at:] {
					if statement == "commit" || strings.HasPrefix(statement, "prepare transaction ") ||
						statement == graphHeadsStatement || statement == graphFlushStatement || isFlush(statement) || isGraphSeal(statement) {
						t.Fatalf("rollback-only %s sent a commit-path statement: %s", ending, statement)
					}
				}
				if rows := countRows(t, db, "select count(*) from rollback_only_rows"); rows != 0 {
					t.Fatalf("rollback-only %s persisted %d rows", ending, rows)
				}
				requireIdentities(t, db, "rollback-only-entry", 0)
			})
		}
	}
}
