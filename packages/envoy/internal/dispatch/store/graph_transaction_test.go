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
			if at == 0 || at+1 >= len(statements) || statements[at-1] != "select 'before commit'" || (statements[at+1] != "commit" && !strings.HasPrefix(statements[at+1], "prepare transaction ")) {
				t.Fatalf("seal was not immediately after BeforeCommit and before COMMIT/PREPARE: %v", statements)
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
