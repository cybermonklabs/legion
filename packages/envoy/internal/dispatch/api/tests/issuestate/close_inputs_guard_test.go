//go:build testhooks

package issuestate_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestEveryWriteOfACloseCheckInputOwesTheRefusedCloseAWake reads the tables that the close decision
// reads from the statement that reads them (core.CloseViewStatementsForTest), finds each Go
// statement of Dispatch that inserts, updates or deletes rows of one of them, and wants the
// declaration that holds the statement, or the function that runs it, to call
// store.OweCloseInputs. A write that needs no wake is in closeInputWriteReasons, with the reason.
// A reason whose write is gone, or whose write calls the helper now, is stale.
func TestEveryWriteOfACloseCheckInputOwesTheRefusedCloseAWake(t *testing.T) {
	t.Parallel()
	inputs := closeViewTables(t)
	for _, want := range []string{"branch_commits", "check_results", "commit_holds", "projects", "pull_request_heads"} {
		if !slices.Contains(inputs, want) {
			t.Fatalf("control: the close view names no table %s, so its tables cannot be read; it names %v", want, inputs)
		}
	}
	sites := closeInputWriteSites(t, testcheckout.In(t, "../../.."), inputs)
	if len(sites) == 0 {
		t.Fatalf("UNKNOWN: the scan found no Go write of the close view's tables %v", inputs)
	}
	if !sites["branch_commits delivery/branch.go:writeBranchCommit"] {
		t.Fatalf("control: the scan does not see writeBranchCommit call store.OweCloseInputs; it found %v", sites)
	}
	for _, key := range slices.Sorted(mapKeys(sites)) {
		_, exempt := closeInputWriteReasons[key]
		if !sites[key] && !exempt {
			t.Errorf("%s writes an input of the close check and calls no store.OweCloseInputs: call it in the write's transaction, or name the write in closeInputWriteReasons with the reason it changes no input that a refused close reads", key)
		}
	}
	for _, key := range slices.Sorted(mapKeys(closeInputWriteReasons)) {
		owes, found := sites[key]
		switch {
		case !found:
			t.Errorf("closeInputWriteReasons names %s, which writes no input of the close check now: remove it", key)
		case owes:
			t.Errorf("closeInputWriteReasons names %s, which calls store.OweCloseInputs: remove it", key)
		}
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

var (
	closeViewNamed = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\b(\s*\()?`)
	closeViewCTE   = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\s*(?:\([^()]*\))?\s+as\s+(?:not\s+)?(?:materialized\s+)?\(`)
	closeWrite     = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\b`)
	closeUpdateSet = regexp.MustCompile(`(?is)^\s+(?:(?:as\s+)?[a-z_][a-z0-9_]*\s+)?set\b`)
)

// closeViewTables is every table that the close view statement names in a from or a join, as the
// database of a test server holds them. A view there fails the test: its tables are the inputs.
func closeViewTables(t *testing.T) []string {
	t.Helper()
	named := map[string]bool{}
	for _, statement := range core.CloseViewStatementsForTest() {
		ctes := map[string]bool{}
		for _, match := range closeViewCTE.FindAllStringSubmatch(statement, -1) {
			ctes[strings.ToLower(match[1])] = true
		}
		for _, match := range closeViewNamed.FindAllStringSubmatch(statement, -1) {
			if name := strings.ToLower(match[1]); match[2] == "" && !ctes[name] {
				named[name] = true
			}
		}
	}
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, c.relkind::text from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relname = any($1) order by c.relname`, slices.Sorted(mapKeys(named)))
	if err != nil {
		t.Fatalf("read the relations the close view names: %v", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case "r", "p":
			tables = append(tables, name)
		default:
			t.Errorf("the close view reads %s, a relation of kind %s: list the tables it reads as the close check's inputs", name, kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

// closeInputWriteSites scans the Go files of Dispatch under root that a serving build compiles,
// and returns each write of an input table as "<table> <path>:<declaration>", true where that
// declaration calls store.OweCloseInputs. A write held in a package-level const or var is a write
// of each function that names it.
func closeInputWriteSites(t *testing.T, root string, inputs []string) map[string]bool {
	t.Helper()
	type file struct {
		path string
		ast  *ast.File
	}
	var files []file
	fset := token.NewFileSet()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			base := entry.Name()
			if base == "testdata" || base == "node_modules" || base == "web" || strings.HasSuffix(base, "test") || base == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(entry.Name(), "testhooks") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		for _, group := range parsed.Comments {
			if group.Pos() < parsed.Package && strings.Contains(group.Text(), "go:build") && strings.Contains(group.Text(), "testhooks") {
				return nil
			}
		}
		files = append(files, file{path: filepath.ToSlash(rel), ast: parsed})
		return nil
	}); err != nil {
		t.Fatalf("read the Go files under %s: %v", root, err)
	}
	writes := func(node ast.Node) []string {
		var tables []string
		ast.Inspect(node, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, match := range closeWrite.FindAllStringSubmatchIndex(text, -1) {
				verb, table := strings.ToLower(text[match[2]:match[3]]), strings.ToLower(text[match[4]:match[5]])
				if !slices.Contains(inputs, table) || verb == "update" && !closeUpdateSet.MatchString(text[match[5]:]) {
					continue
				}
				tables = append(tables, table)
			}
			return true
		})
		return tables
	}
	owes := func(node ast.Node) bool {
		found := false
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return !found
			}
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				found = found || fun.Sel.Name == "OweCloseInputs"
			case *ast.Ident:
				found = found || fun.Name == "OweCloseInputs"
			}
			return !found
		})
		return found
	}
	name := func(decl *ast.FuncDecl) string {
		if decl.Recv == nil || len(decl.Recv.List) == 0 {
			return decl.Name.Name
		}
		recv := decl.Recv.List[0].Type
		if star, ok := recv.(*ast.StarExpr); ok {
			recv = star.X
		}
		if index, ok := recv.(*ast.IndexExpr); ok {
			recv = index.X
		}
		if ident, ok := recv.(*ast.Ident); ok {
			return ident.Name + "." + decl.Name.Name
		}
		return decl.Name.Name
	}
	sites := map[string]bool{}
	held := map[string][]string{}
	for _, f := range files {
		for _, decl := range f.ast.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				for _, table := range writes(decl) {
					key := table + " " + f.path + ":" + name(decl)
					sites[key] = sites[key] || owes(decl)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, table := range writes(value) {
						for _, ident := range value.Names {
							held[ident.Name] = append(held[ident.Name], table)
						}
					}
				}
			}
		}
	}
	for _, f := range files {
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				var named string
				switch n := n.(type) {
				case *ast.Ident:
					named = n.Name
				case *ast.SelectorExpr:
					named = n.Sel.Name
				default:
					return true
				}
				for _, table := range held[named] {
					key := table + " " + f.path + ":" + name(fn)
					sites[key] = sites[key] || owes(fn)
				}
				return true
			})
		}
	}
	return sites
}

// closeInputWriteReasons names each write of a close check input that calls no
// store.OweCloseInputs, and why no refused close needs a wake from it.
var closeInputWriteReasons = map[string]string{}
