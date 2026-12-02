package rankorder

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestOnlyTheAllocatorAllocatesARank(t *testing.T) {
	const (
		moduleRoot   = "../../../.."
		allocatorDir = "internal/dispatch/store/rankorder"
		rankLockDir  = allocatorDir // Change to internal/dispatch/store/advisory when the registry owns these keys.
		rankImport   = "github.com/sjawhar/envoy/internal/dispatch/rank"
	)
	const rankColumn = `\brank(?:\s+collate\s+"c")?`
	const rankAttribute = `'rank'\s+collate\s+"c"`
	neighbourRead := regexp.MustCompile(`(?i)(?:` + rankColumn + `|` + rankAttribute + `)\s*(?:<=?|>=?)\s*\$\d+\b` +
		`|\border\s+by\s+(?:\w+\.)?(?:` + rankColumn + `|\w+\s*->>\s*` + rankAttribute + `)\s+desc\s+limit\s+1\b`)

	positions := token.NewFileSet()
	type sourceFile struct {
		path, dir string
		file      *ast.File
	}
	type pkg struct{ dir, name string }
	var files []sourceFile
	packages := map[pkg]map[string]*stringConstant{}
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(moduleRoot, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(positions, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(relative))
		files = append(files, sourceFile{filepath.ToSlash(relative), dir, file})
		if dir != allocatorDir {
			key := pkg{dir, file.Name.Name}
			if packages[key] == nil {
				packages[key] = map[string]*stringConstant{}
			}
			collectStringConstants(packages[key], file)
		}
		return nil
	}); err != nil {
		t.Fatalf("parse non-test Go sources: %v", err)
	}

	for _, src := range files {
		rankQualifier := ""
		for _, spec := range src.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if path == rankImport {
				rankQualifier = "rank"
				if spec.Name != nil {
					rankQualifier = spec.Name.Name
				}
			}
		}
		for _, decl := range src.file.Decls {
			where := src.path
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where += " (" + fn.Name.Name + ")"
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if src.dir != allocatorDir && src.dir != "cmd/dispatch-seed" && callsRankBetween(node, rankQualifier) {
						t.Errorf("%s:%d: calls rank.Between outside the rank allocator", where, positions.Position(node.Pos()).Line)
					}
				case *ast.BasicLit:
					if src.dir != rankLockDir && node.Kind == token.STRING {
						text, _ := strconv.Unquote(node.Value)
						if strings.Contains(text, "issue-rank:") || strings.Contains(text, "priority-rank") {
							t.Errorf("%s:%d: rank lock key outside its package: %q", where, positions.Position(node.Pos()).Line, text)
						}
					}
				}
				return true
			})
			if src.dir == allocatorDir {
				continue
			}
			constants := packages[pkg{src.dir, src.file.Name.Name}]
			ast.Inspect(decl, func(node ast.Node) bool {
				expr, ok := node.(ast.Expr)
				if !ok {
					return true
				}
				text, ok := foldString(expr, constants)
				if !ok {
					return true
				}
				if clause := neighbourRead.FindString(text); clause != "" {
					t.Errorf("%s:%d: rank neighbour read outside the allocator: %q", where, positions.Position(expr.Pos()).Line, strings.Join(strings.Fields(clause), " "))
				}
				// A folded concatenation is one statement; its parts are not separate reads.
				return false
			})
		}
	}
}

func callsRankBetween(call *ast.CallExpr, qualifier string) bool {
	if qualifier == "" {
		return false
	}
	switch fn := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		return ok && pkg.Obj == nil && pkg.Name == qualifier && fn.Sel.Name == "Between"
	case *ast.Ident:
		return qualifier == "." && fn.Obj == nil && fn.Name == "Between"
	}
	return false
}

type stringConstant struct {
	decl  *ast.ValueSpec
	expr  ast.Expr
	text  string
	known bool
}

func collectStringConstants(constants map[string]*stringConstant, file *ast.File) {
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		var values []ast.Expr
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if len(value.Values) != 0 {
				values = value.Values
			}
			if len(value.Names) == len(values) {
				for i, name := range value.Names {
					constants[name.Name] = &stringConstant{decl: value, expr: values[i]}
				}
			}
		}
	}
}

func foldString(expr ast.Expr, constants map[string]*stringConstant) (string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			return text, err == nil
		}
	case *ast.Ident:
		value := constants[expr.Name]
		if value != nil && (expr.Obj == nil || expr.Obj.Decl == value.decl) {
			if value.expr != nil {
				pending := value.expr
				value.expr = nil // Do not follow a cycle in source that has not been type-checked.
				value.text, value.known = foldString(pending, constants)
			}
			return value.text, value.known
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := foldString(expr.X, constants)
			right, rightOK := foldString(expr.Y, constants)
			if leftOK && rightOK {
				return left + right, true
			}
		}
	case *ast.ParenExpr:
		return foldString(expr.X, constants)
	}
	return "", false
}
