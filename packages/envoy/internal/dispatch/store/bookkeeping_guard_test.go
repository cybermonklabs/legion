//go:build !race

package store

//ci:reads packages/envoy/internal/dispatch/**/*.go !**/*_test.go !**/testdata/** TestOnlyTheKeyedLayerAndItsQueuesWriteABookkeepingTable parses Dispatch's Go source for bookkeeping writes.
//ci:reads packages/envoy/cmd/dispatch/**/*.go !**/*_test.go !**/testdata/** TestOnlyTheKeyedLayerAndItsQueuesWriteABookkeepingTable parses the Dispatch command's Go source for bookkeeping writes.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestOnlyTheKeyedLayerAndItsQueuesWriteABookkeepingTable(t *testing.T) {
	t.Parallel()
	t.Run("module", func(t *testing.T) {
		for _, offence := range bookkeepingOffences(t, "../../..", "internal/dispatch", "cmd/dispatch") {
			t.Error(offence)
		}
	})
	t.Run("sees both bookkeeping-only and mixed writes", func(t *testing.T) {
		want := []string{
			"outside.go:3: writes bookkeeping table request_keys",
			"outside.go:6: writes bookkeeping table request_key_steps",
		}
		if got := bookkeepingOffences(t, "testdata/bookkeeping_guard", "."); !slices.Equal(got, want) {
			t.Fatalf("planted offences: got %q, want %q", got, want)
		}
	})
}

func bookkeepingOffences(t *testing.T, module string, roots ...string) []string {
	t.Helper()
	allowed := map[string]bool{
		"internal/dispatch/api/request_keys.go":            true,
		"internal/dispatch/api/recovery_handle.go":         true,
		"internal/dispatch/api/status_change_recovery.go":  true,
		"internal/dispatch/docs/conditional_edit_queue.go": true,
	}
	fset := token.NewFileSet()
	type source struct {
		path      string
		file      *ast.File
		constants map[string]ast.Expr
	}
	var files []source
	packageConstants := make(map[string]map[string]ast.Expr)
	for _, root := range roots {
		err := filepath.WalkDir(filepath.Join(module, root), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(module, path)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			key := filepath.Join(filepath.Dir(path), file.Name.Name)
			constants := packageConstants[key]
			if constants == nil {
				constants = make(map[string]ast.Expr)
				packageConstants[key] = constants
			}
			for _, decl := range file.Decls {
				if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
					for _, spec := range gen.Specs {
						value := spec.(*ast.ValueSpec)
						for i, expr := range value.Values {
							constants[value.Names[i].Name] = expr
						}
					}
				}
			}
			files = append(files, source{filepath.ToSlash(rel), file, constants})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var offences []string
	for _, file := range files {
		if allowed[file.path] {
			continue
		}
		ast.Inspect(file.file, func(node ast.Node) bool {
			var expr ast.Expr
			switch n := node.(type) {
			case *ast.BasicLit:
				expr = n
			case *ast.BinaryExpr:
				expr = n
			case *ast.ValueSpec:
				// Other constant expressions are visited below on their own. An alias of a
				// constant has no literal of its own and needs to be followed here.
				if len(n.Values) == 1 && n.Names[0].Obj != nil && n.Names[0].Obj.Kind == ast.Con {
					if alias, ok := n.Values[0].(*ast.Ident); ok {
						expr = alias
					}
				}
				if expr == nil {
					return true
				}
			default:
				return true
			}
			sql, ok := constantSQL(expr, file.constants, nil)
			if !ok {
				return true
			}
			if class := ClassOf(sql); class == Write || class == Bookkeeping {
				sqlclass.Inspect(sql, MigrationFunctionClass, func(table string) {
					if sqlclass.IsBookkeepingTable(table) {
						offences = append(offences, fmt.Sprintf("%s:%d: writes bookkeeping table %s", file.path, fset.Position(expr.Pos()).Line, table))
					}
				})
			}
			return false
		})
	}
	slices.Sort(offences)
	return slices.Compact(offences)
}

func constantSQL(expr ast.Expr, packageConstants map[string]ast.Expr, seen []ast.Expr) (string, bool) {
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			s, err := strconv.Unquote(n.Value)
			return s, err == nil
		}
	case *ast.ParenExpr:
		return constantSQL(n.X, packageConstants, seen)
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			if a, ok := constantSQL(n.X, packageConstants, seen); ok {
				b, ok := constantSQL(n.Y, packageConstants, seen)
				return a + b, ok
			}
		}
	case *ast.Ident:
		var value ast.Expr
		if n.Obj == nil {
			value = packageConstants[n.Name]
		} else if n.Obj.Kind == ast.Con {
			if spec, ok := n.Obj.Decl.(*ast.ValueSpec); ok {
				for i, v := range spec.Values {
					if spec.Names[i].Name == n.Name {
						value = v
						break
					}
				}
			}
		}
		if value != nil && !slices.Contains(seen, value) {
			return constantSQL(value, packageConstants, append(seen, value))
		}
	}
	return "", false
}
