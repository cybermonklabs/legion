package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// serverBootFill is one fill the server makes its pass of at boot: its progress table and the
// call that hands it to its loop.
type serverBootFill struct{ table, at string }

// serverBootFills reads the api package for each fill handed to one of the two loops every boot
// fill makes its pass through (api/leased_fill.go): a runLeasedFill call names its progress table
// in its fillLoop's table, and a runUnleasedFill call names a store.CursorFill, whose table the
// store package declares. It reads the source because both loops are unexported.
func serverBootFills(t *testing.T) []serverBootFill {
	t.Helper()
	const apiDir, storeDir = "../internal/dispatch/api", "../internal/dispatch/store"
	fset := token.NewFileSet()
	var fills []serverBootFill
	// cursorCalls are the runUnleasedFill calls, each the name of the store.CursorFill it hands
	// its loop, whose table the store package's declaration then gives.
	var cursorCalls []serverBootFill
	leased := 0
	for _, file := range parseNonTestGo(t, fset, apiDir) {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun, ok := call.Fun.(*ast.Ident)
			if !ok || (fun.Name != "runLeasedFill" && fun.Name != "runUnleasedFill") || len(call.Args) == 0 {
				return true
			}
			at := fset.Position(call.Pos()).String()
			last := call.Args[len(call.Args)-1]
			if fun.Name == "runLeasedFill" {
				leased++
				table, ok := compositeString(last, "table")
				if !ok {
					t.Fatalf("UNKNOWN: %s: a runLeasedFill call whose fillLoop table this test cannot read", at)
				}
				fills = append(fills, serverBootFill{table, at})
				return true
			}
			if name, ok := storePointer(last); ok {
				cursorCalls = append(cursorCalls, serverBootFill{name, at})
				return true
			}
			t.Fatalf("UNKNOWN: %s: a runUnleasedFill call that names no &store.<CursorFill> this test can read", at)
			return false
		})
	}
	if leased == 0 || len(cursorCalls) == 0 {
		t.Fatalf("UNKNOWN: %s holds %d runLeasedFill and %d runUnleasedFill calls, so its fills were not all read", apiDir, leased, len(cursorCalls))
	}
	cursorFills := map[string]string{}
	for _, file := range parseNonTestGo(t, fset, storeDir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i >= len(value.Values) {
						break
					}
					literal, ok := value.Values[i].(*ast.CompositeLit)
					if !ok {
						continue
					}
					if typ, ok := literal.Type.(*ast.Ident); !ok || typ.Name != "CursorFill" {
						continue
					}
					table, ok := compositeString(literal, "table")
					if !ok {
						t.Fatalf("UNKNOWN: %s: a CursorFill whose table this test cannot read", fset.Position(literal.Pos()))
					}
					cursorFills[name.Name] = table
				}
			}
		}
	}
	for _, call := range cursorCalls {
		table, found := cursorFills[call.table]
		if !found {
			t.Fatalf("UNKNOWN: %s hands its loop store.%s, which %s declares as no CursorFill", call.at, call.table, storeDir)
		}
		fills = append(fills, serverBootFill{table, call.at})
	}
	return fills
}

// storePointer is the name X of an expression &store.X.
func storePointer(expr ast.Expr) (string, bool) {
	pointer, ok := expr.(*ast.UnaryExpr)
	if !ok || pointer.Op != token.AND {
		return "", false
	}
	selector, ok := pointer.X.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "store" {
		return "", false
	}
	return selector.Sel.Name, true
}

// parseNonTestGo parses every non-test Go file of dir.
func parseNonTestGo(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s: %v", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("UNKNOWN: parse %s/%s: %v", dir, name, err)
		}
		files = append(files, file)
	}
	return files
}

// compositeString is the string literal that the composite literal expr gives its field key.
func compositeString(expr ast.Expr, key string) (string, bool) {
	literal, ok := expr.(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if name, ok := pair.Key.(*ast.Ident); !ok || name.Name != key {
			continue
		}
		value, ok := pair.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(value.Value)
		return text, err == nil
	}
	return "", false
}

// oneFillOwedDB is a database where every table seed-finish checks for exists and every count it
// waits on reads 0, except each statement that names the table owed, which reads 1: the database
// of a server whose one fill has not finished. last is the last count statement read.
type oneFillOwedDB struct {
	owed *regexp.Regexp
	last string
}

func (db *oneFillOwedDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.HasPrefix(sql, "select to_regclass(") {
		return fakeRow{true}
	}
	db.last = sql
	if db.owed != nil && db.owed.MatchString(sql) {
		return fakeRow{int64(1)}
	}
	return fakeRow{int64(0)}
}

func (db *oneFillOwedDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

// Seed-finish waits for every fill the server runs at boot: on a database where only that fill's
// record reads unfinished, it fails at its bound on a statement that reads that fill's table. A
// fill the server adds and seed-finish passes by fails here by name.
func TestSeedFinishWaitsForEveryFillTheServerRunsAtBoot(t *testing.T) {
	var logged logtest.Buffer
	f, _ := fakeFinisher(10*time.Second, &logged)
	if err := f.finish(context.Background(), &oneFillOwedDB{}); err != nil {
		t.Fatalf("UNKNOWN: seed-finish fails on a database that owes nothing: %v", err)
	}
	for _, fill := range serverBootFills(t) {
		db := &oneFillOwedDB{owed: regexp.MustCompile(`\bpublic\.` + regexp.QuoteMeta(fill.table) + `\b`)}
		var logged logtest.Buffer
		f, _ := fakeFinisher(10*time.Second, &logged)
		err := f.finish(context.Background(), db)
		switch {
		case err == nil:
			t.Errorf("%s (%s): seed-finish finishes while this boot fill's record reads unfinished; add it to seedProjectionFills", fill.table, fill.at)
		case !db.owed.MatchString(db.last):
			t.Errorf("%s (%s): seed-finish failed on %q, which does not read this fill's table: %v", fill.table, fill.at, db.last, err)
		}
	}
}

// A meaning-vector fill paused for a backup makes no pass until an operator records the backup and
// unpauses it, so seed-finish takes it as settled, as the server does
// (store.MeaningVectorWorkSettled), rather than wait to its bound for a pass nothing makes.
func TestSeedFinishDoesNotWaitForAPausedMeaningVectorFill(t *testing.T) {
	var fill seedProjectionFill
	for _, each := range seedProjectionFills {
		if each.table == "meaning_vectors_fill" {
			fill = each
		}
	}
	if fill.table == "" {
		t.Fatal("seedProjectionFills holds no meaning_vectors_fill")
	}
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true, requires_backup = true, backup_ref = null`); err != nil {
		t.Fatal(err)
	}
	if settled, err := database.MeaningVectorWorkSettled(ctx); err != nil || !settled {
		t.Fatalf("UNKNOWN: the server reads the paused fill as settled = %v (%v), want settled", settled, err)
	}
	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	start := *clock
	if err := f.waitProjectionFill(ctx, database.Pool, fill); err != nil {
		t.Fatal(err)
	}
	if !clock.Equal(start) {
		t.Fatalf("waited %s for a paused fill", clock.Sub(start))
	}
}
