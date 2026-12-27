//go:build !race

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

func rawAuditAttackPage(t *testing.T, sample string, planted int, kinds map[string]string) {
	t.Helper()
	fset := token.NewFileSet()
	known := rawAuditImporter{}
	check := func(path, text string) (*ast.File, *types.Info) {
		t.Helper()
		file, err := parser.ParseFile(fset, path+".go", text, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
		pkg, err := (&types.Config{Importer: known}).Check(path, fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		known[path] = pkg
		return file, info
	}
	check(rawAuditPGX+"/pgconn", `package pgconn
 type PgConn struct{}
 func (*PgConn) Exec(sql string) {}
 func (*PgConn) Frontend() *int { return nil }
 `)
	check(rawAuditPGX+"/pgxpool", `package pgxpool
 import "github.com/jackc/pgx/v5/pgconn"
 type Conn struct{}
 func (*Conn) Exec(sql string) {}
 func (*Conn) Unknown() {}
 func (*Conn) Release() {}
 func (*Conn) PgConn() *pgconn.PgConn { return nil }
 func (*Conn) Hijack() *Conn { return nil }
 type Pool struct{}
 func (*Pool) Begin() (interface{ Exec(string) },error) { return nil,nil }
 func (*Pool) AcquireFunc(fn func(*Conn)error)error { return nil }
 `)
	file, info := check("sample", sample)
	found := map[int][]rawUse{}
	for _, use := range auditRawFile("sample", file, info, func(ast.Expr) string { return "Write" }, nil) {
		line := fset.Position(use.at.Pos()).Line
		found[line] = append(found[line], use)
	}
	wanted := 0
	seen := map[string]bool{}
	for index, text := range strings.Split(sample, "\n") {
		_, label, plant := strings.Cut(text, "// want ")
		if !plant {
			if len(found[index+1]) != 0 {
				t.Errorf("unexpected raw obligation at line %d: %s: %v", index+1, text, found[index+1])
			}
			continue
		}
		wanted++
		expected, present := kinds[label]
		if !present {
			t.Errorf("no independent witness for %q", label)
			continue
		}
		seen[label] = true
		if !slices.ContainsFunc(found[index+1], func(use rawUse) bool {
			kind, class, hasClass := strings.Cut(strings.TrimSuffix(expected, "!"), ":")
			return use.key.kind == kind && (!hasClass || use.key.class == class) && (!strings.HasSuffix(expected, "!") || use.forbidden) && (kind != "send" || use.direct)
		}) {
			t.Errorf("missing %s at line %d: %s; found %v", expected, index+1, text, found[index+1])
		}
	}
	if wanted != planted {
		t.Errorf("checked %d plants, want %d", wanted, planted)
	}
	for label := range kinds {
		if !seen[label] {
			t.Errorf("stale expected witness %q", label)
		}
	}
}
