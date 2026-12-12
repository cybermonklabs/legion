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
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
)

const migrationFileNameForTest = "dispatch.migration_file"

func TestNoGoSourceNamesTheMigrationFile(t *testing.T) {
	t.Parallel()
	if err := noGoMigrationFileName(os.DirFS("../../..")); err != nil {
		t.Fatal(err)
	}
	source, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration_census/refuse_marker_source.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"literal":          string(source),
		"escaped":          "package newwriter\nconst setting = \"\\x64ispatch.migration_file\"\n",
		"concatenated":     "package newwriter\nconst setting = \"dispatch.\" + \"migration_file\"\n",
		"setter reference": "package pgmigrate\nfunc bad(tx any) { tx.Exec(nil, \"select set_config($1, 'forged', true)\", migrationFileSetting) }\n",
		"reader reference": "package pgmigrate\nfunc bad(tx any) { tx.Query(nil, \"select current_setting($1)\", migrationFileSetting) }\n",
		"alias reference":  "package pgmigrate\nvar alias = migrationFileSetting\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{"cmd/cipherd/new_writer.go", "internal/cipher/new_writer.go", "internal/dispatch/new_writer.go"} {
				// WalkDir must name the first offender, not the later copy in zzz.go.
				control := fstest.MapFS{
					path:     &fstest.MapFile{Data: []byte(text)},
					"zzz.go": &fstest.MapFile{Data: []byte(text)},
				}
				if err := noGoMigrationFileName(control); err == nil || !strings.HasPrefix(err.Error(), path+" ") {
					t.Fatalf("source fixture %s was not refused first by name: %v", path, err)
				}
			}
		})
	}
}

// The classifier's one private constant is data inspection, not database authority. Every use
// must be a comparison in one of the two parsed-SQL readers. In particular it cannot be passed
// into Exec/Query, used to build SQL, assigned to an alias, or exported. The census reads every
// Go file under source but this file, which holds the open's refusal test, and names the first
// offender in the walk's order.
func noGoMigrationFileName(source fs.FS) error {
	const classifierFile = "internal/pgmigrate/graph_protocol.go"
	declarations, files := 0, 0
	err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// No Go source of the module: the go tool builds nothing under testdata, where the
			// fixtures are, or under a dot directory, and node_modules and vendor hold other code.
			if entry.Name() == "testdata" || entry.Name() == "node_modules" || entry.Name() == "vendor" || (path != "." && strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || path == "internal/dispatch/store/graph_migration_refusal_test.go" {
			return nil
		}
		text, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		files++
		file, err := parser.ParseFile(token.NewFileSet(), path, text, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		// Most files hold no candidate, so the parents are mapped at the first one.
		var parents map[ast.Node]ast.Node
		parentOf := func(n ast.Node) ast.Node {
			if parents == nil {
				parents = sourceParents(file)
			}
			return parents[n]
		}
		isDeclaration := func(n ast.Node) bool {
			if path != classifierFile {
				return false
			}
			spec, ok := parentOf(n).(*ast.ValueSpec)
			if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "migrationFileSetting" || len(spec.Values) != 1 {
				return false
			}
			decl, ok := parentOf(spec).(*ast.GenDecl)
			return ok && decl.Tok == token.CONST
		}
		var refused error
		ast.Inspect(file, func(n ast.Node) bool {
			if refused != nil {
				return false
			}
			if expr, ok := n.(ast.Expr); ok {
				if value, known := migrationSourceString(expr); known && strings.Contains(strings.ToLower(value), migrationFileNameForTest) {
					if isDeclaration(n) {
						declarations++
					} else {
						refused = fmt.Errorf("%s names the migration file setting outside its one classifier constant", path)
						return false
					}
				}
			}
			identifier, ok := n.(*ast.Ident)
			if !ok || identifier.Name != "migrationFileSetting" || isDeclaration(n) {
				return true
			}
			function := ""
			for parent := parentOf(n); parent != nil; parent = parentOf(parent) {
				if decl, ok := parent.(*ast.FuncDecl); ok {
					function = decl.Name.Name
					break
				}
			}
			reader := (path == classifierFile && function == "migrationFileMarker") || (path == "internal/pgmigrate/graph_migrations.go" && function == "graphStatementSafety")
			comparison := false
			switch parent := parentOf(n).(type) {
			case *ast.BinaryExpr:
				comparison = parent.Op == token.EQL || parent.Op == token.NEQ
			case *ast.CallExpr:
				if call, ok := parent.Fun.(*ast.SelectorExpr); ok {
					pkg, ok := call.X.(*ast.Ident)
					comparison = ok && pkg.Name == "strings" && call.Sel.Name == "EqualFold" && len(parent.Args) == 2
				}
			}
			if !reader || !comparison {
				refused = fmt.Errorf("%s uses migrationFileSetting outside a parsed SQL-name comparison", path)
				return false
			}
			return true
		})
		return refused
	})
	if err != nil {
		return err
	}
	if files == 0 || declarations != 1 {
		return fmt.Errorf("source census read %d Go files and %d classifier declarations; want source and exactly one private declaration", files, declarations)
	}
	return nil
}

// sourceParents maps each node of file to the node that holds it.
func sourceParents(file *ast.File) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return parents
}

// migrationSourceString is the value of expr where it is a string literal or a sum of them, in
// parentheses or not, and known false for any other expression.
func migrationSourceString(expr ast.Expr) (string, bool) {
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			value, err := strconv.Unquote(n.Value)
			return value, err == nil
		}
	case *ast.ParenExpr:
		return migrationSourceString(n.X)
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			left, known := migrationSourceString(n.X)
			if !known {
				return "", false
			}
			right, known := migrationSourceString(n.Y)
			if !known {
				return "", false
			}
			return left + right, true
		}
	}
	return "", false
}

func TestAMigrationWriterMustNameItsOwnFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	for _, setting := range []string{"", "another.up.sql"} {
		t.Run("setting="+setting, func(t *testing.T) {
			before := readGraphProtocolRecord(t, ctx, db)
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if setting != "" {
				if _, err := tx.Exec(ctx, `select set_config('dispatch.migration_file', $1, true)`, setting); err != nil {
					t.Fatal(err)
				}
			}
			_, err = tx.Exec(ctx, `select graph_tx_open('{"kind":"migration","service":"migration:own.up.sql"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[])`)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "GX005" {
				t.Fatalf("reserved migration kind refusal=%v; want GX005", err)
			}
			_ = tx.Rollback(ctx)
			if after := readGraphProtocolRecord(t, ctx, db); after != before {
				t.Fatalf("refused migration left %d identities beside the %d the migrated database held, digests %q then %q",
					after.identities-before.identities, before.identities, before.digest, after.digest)
			}
		})
	}
}

func TestANotedAppendRecordsOnlyItsOwnTupleSequences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('dispatch.migration_file', 'own.up.sql', true); select graph_tx_open('{"kind":"migration","service":"migration:own.up.sql"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{own}'::text[]); select graph_tx_append_tuples('{person}'::text[], '{own}'::text[], '{title}'::text[], '{value}'::text[], '{first}'::text[], '{true}'::boolean[])`); err != nil {
		t.Fatal(err)
	}
	var foreignSeq int64
	if err := db.Pool.QueryRow(ctx, `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','other','title','value','other',now(),'{}',0) returning seq`).Scan(&foreignSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select graph_tx_append_tuples('{person}'::text[], '{own}'::text[], '{title}'::text[], '{value}'::text[], '{second}'::text[], '{false}'::boolean[])`); err != nil {
		t.Fatal(err)
	}
	var own, foreign int
	if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where s.seq = $1) from jsonb_array_elements_text(current_setting('dispatch.graph_noted_seqs')::jsonb) e(seq) join graph_tuples s on s.seq = e.seq::bigint`, foreignSeq).Scan(&own, &foreign); err != nil || own != 2 || foreign != 0 {
		t.Fatalf("noted tuples=%d foreign tuples=%d: %v", own, foreign, err)
	}
	if _, err := tx.Exec(ctx, `select graph_tx_seal(); set constraints graph_transactions_close immediate`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
