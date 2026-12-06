package sourcetest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Statement names the declaration holding one SQL string. SQL files use their path alone.
type Statement struct{ Path, Function, Value, SQL string }

func (s Statement) Site() string { return strings.TrimSpace(s.Path + " " + s.Function + " " + s.Value) }

// GoStatements uses the same constant resolver and expression walk as the existing API guards.
func GoStatements(sources []Source, constants map[string]string) []Statement {
	var out []Statement
	for _, source := range sources {
		for _, located := range SQLStatementsByFunction(source.File, constants) {
			out = append(out, Statement{Path: filepath.ToSlash(source.Path), Function: located.Function, Value: located.Value, SQL: located.Statement})
		}
	}
	return out
}

// SQLFiles reads SQL through the migration scanner's comment and statement rules. Testdata is
// excluded here; controls are read explicitly by the test that owns them.
func SQLFiles(t *testing.T, root string, migrations bool) []Statement {
	t.Helper()
	var out []Statement
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".sql") || (!migrations && strings.Contains(filepath.ToSlash(path), "/migrations/")) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, sql := range pgmigrate.Statements(string(data)) {
			out = append(out, Statement{Path: filepath.ToSlash(path), SQL: sql})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// ParseSQL is the census's parser (libpg_query run as WebAssembly), not a second SQL grammar.
func ParseSQL(sql string) (*pg.ParseResult, error) { return pgquery.Parse(sql) }

// WalkSQL visits each typed protobuf message of a raw parse tree. The census's corresponding
// walk is private to pgmigrate; protobuf reflection keeps this reader on the same grammar.
func WalkSQL(m protoreflect.Message, visit func(protoreflect.Message)) {
	if !m.IsValid() {
		return
	}
	visit(m)
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.IsList() {
			if field.Kind() == protoreflect.MessageKind {
				list := value.List()
				for i := range list.Len() {
					WalkSQL(list.Get(i).Message(), visit)
				}
			}
		} else if field.Kind() == protoreflect.MessageKind {
			WalkSQL(value.Message(), visit)
		}
		return true
	})
}

// Write is a statement's row target, including data-modifying CTEs and an upsert's update arm.
type Write struct {
	Table, Kind string
	Columns     []string
	Node        *pg.Node
}

func Writes(tree *pg.ParseResult) []Write {
	var out []Write
	WalkSQL(tree.ProtoReflect(), func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg.Node:
			switch {
			case n.GetInsertStmt() != nil:
				i := n.GetInsertStmt()
				w := Write{Table: i.GetRelation().GetRelname(), Kind: "insert", Node: n}
				for _, c := range i.GetCols() {
					w.Columns = append(w.Columns, c.GetResTarget().GetName())
				}
				out = append(out, w)
				if c := i.GetOnConflictClause(); c != nil && len(c.GetTargetList()) > 0 {
					u := Write{Table: w.Table, Kind: "update", Node: n}
					for _, v := range c.GetTargetList() {
						u.Columns = append(u.Columns, v.GetResTarget().GetName())
					}
					out = append(out, u)
				}
			case n.GetUpdateStmt() != nil:
				u := n.GetUpdateStmt()
				w := Write{Table: u.GetRelation().GetRelname(), Kind: "update", Node: n}
				for _, c := range u.GetTargetList() {
					w.Columns = append(w.Columns, c.GetResTarget().GetName())
				}
				out = append(out, w)
			case n.GetDeleteStmt() != nil:
				out = append(out, Write{Table: n.GetDeleteStmt().GetRelation().GetRelname(), Kind: "delete", Node: n})
			case n.GetTruncateStmt() != nil:
				for _, r := range n.GetTruncateStmt().GetRelations() {
					out = append(out, Write{Table: r.GetRangeVar().GetRelname(), Kind: "truncate", Node: n})
				}
			case n.GetCopyStmt() != nil && n.GetCopyStmt().GetIsFrom():
				c := n.GetCopyStmt()
				w := Write{Table: c.GetRelation().GetRelname(), Kind: "copy", Node: n}
				for _, a := range c.GetAttlist() {
					w.Columns = append(w.Columns, a.GetString_().GetSval())
				}
				out = append(out, w)
			case n.GetMergeStmt() != nil:
				out = append(out, Write{Table: n.GetMergeStmt().GetRelation().GetRelname(), Kind: "merge", Node: n})
			}
		}
	})
	return out
}

var SQLStart = regexp.MustCompile(`(?i)^\s*(?:with\b|select\b|insert\b|update\s+\S+\s+set\b|delete\b|merge\b|truncate\b|copy\b|set\b|begin\b|lock\b)`)

// FunctionName is the declaration's method-qualified name; nested function literals belong to
// the declaration unless the caller deliberately walks them as separate transaction scopes.
func FunctionName(fn *ast.FuncDecl) string {
	name := fn.Name.Name
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		typ := fn.Recv.List[0].Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		if id, ok := typ.(*ast.Ident); ok {
			name = id.Name + "." + name
		}
	}
	return name
}

// CallsNames reads qualified and same-package calls from already parsed ASTs. It supplements
// API's typed call graph for module-only tools and store_test, which cannot import API tests.
func CallsNames(node ast.Node) []string {
	var names []string
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			switch f := call.Fun.(type) {
			case *ast.Ident:
				names = append(names, f.Name)
			case *ast.SelectorExpr:
				names = append(names, f.Sel.Name)
			}
		}
		return true
	})
	return names
}

// RequireControl keeps a negative control from passing because a scanner saw nothing.
func RequireControl(t *testing.T, name string, problems []string) {
	t.Helper()
	if len(problems) == 0 {
		t.Fatalf("negative control %s was not refused", name)
	}
	t.Logf("negative control %s refused: %s", name, strings.Join(problems, "; "))
}

func ParseFixture(t *testing.T, path string) Source {
	t.Helper()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return Source{Path: path, File: file, Positions: positions}
}
