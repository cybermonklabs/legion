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
		rankLockDir  = "internal/dispatch/store/advisorystore"
		rankImport   = "github.com/sjawhar/envoy/internal/dispatch/rank"
		lockImport   = "github.com/sjawhar/envoy/" + rankLockDir
	)
	const rankColumn = `\brank(?:\s+collate\s+"c")?`
	const rankAttribute = `'rank'(?:\s+collate\s+"c")?`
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
	// These are the allocator's API and priority-store callers, not an arbitrary minimum
	// source count. Without them this inventory can pass against only its own Bazel runfiles.
	required := map[string]bool{
		"internal/dispatch/api/issue_create.go":   false,
		"internal/dispatch/api/issue_patch.go":    false,
		"internal/dispatch/api/issue_rank.go":     false,
		"internal/dispatch/api/priorities.go":     false,
		"internal/dispatch/prioritystore/rank.go": false,
		"internal/dispatch/prioritystore/read.go": false,
	}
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
		if _, needed := required[filepath.ToSlash(relative)]; needed {
			required[filepath.ToSlash(relative)] = true
		}
		key := pkg{dir, file.Name.Name}
		if packages[key] == nil {
			packages[key] = map[string]*stringConstant{}
		}
		collectStringConstants(packages[key], file)
		return nil
	}); err != nil {
		t.Fatalf("parse non-test Go sources: %v", err)
	}
	for path, visited := range required {
		if !visited {
			t.Fatalf("rank allocator inventory did not visit %s; provide the module source tree in the test's data", path)
		}
	}

	// Include the allocator's constants even though its reads are not checked.
	// A selector cannot name an unexported constant. Do not resolve an ambiguous
	// package name to a constant from an arbitrary directory.
	qualified := map[string]*stringConstant{}
	for pkg, constants := range packages {
		for name, value := range constants {
			if !ast.IsExported(name) {
				continue
			}
			key := pkg.name + "." + name
			if _, exists := qualified[key]; exists {
				qualified[key] = nil
			} else {
				qualified[key] = value
			}
		}
	}

	for _, src := range files {
		rankQualifier, lockQualifier := "", ""
		for _, spec := range src.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			qualifier := filepath.Base(path)
			if spec.Name != nil {
				qualifier = spec.Name.Name
			}
			switch path {
			case rankImport:
				rankQualifier = qualifier
			case lockImport:
				lockQualifier = qualifier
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
					if src.dir != allocatorDir && src.dir != "cmd/dispatch-seed" && qualifiedFunction(node.Fun, rankQualifier) == "Between" {
						t.Errorf("%s:%d: calls rank.Between outside the rank allocator", where, positions.Position(node.Pos()).Line)
					}
				case *ast.SelectorExpr, *ast.Ident:
					if src.dir != allocatorDir && src.dir != rankLockDir {
						switch qualifiedFunction(node.(ast.Expr), lockQualifier) {
						case "LockIssueRank", "LockPriorityRank":
							t.Errorf("%s:%d: references a rank lock constructor outside the allocator", where, positions.Position(node.Pos()).Line)
						}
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
				text, ok := foldString(expr, constants, qualified)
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

func qualifiedFunction(expr ast.Expr, qualifier string) string {
	if qualifier == "" {
		return ""
	}
	switch fn := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Obj == nil && pkg.Name == qualifier {
			return fn.Sel.Name
		}
	case *ast.Ident:
		if qualifier == "." && fn.Obj == nil {
			return fn.Name
		}
	}
	return ""
}

type stringConstant struct {
	decl  *ast.ValueSpec
	expr  ast.Expr
	scope map[string]*stringConstant
	text  string
	known bool
}

func collectStringConstants(constants map[string]*stringConstant, file *ast.File) {
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || (group.Tok != token.CONST && group.Tok != token.VAR) {
			continue
		}
		var values []ast.Expr
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if group.Tok == token.VAR && len(value.Values) == 0 {
				continue
			}
			if len(value.Values) != 0 {
				values = value.Values
			}
			if len(value.Names) == len(values) {
				for i, name := range value.Names {
					constants[name.Name] = &stringConstant{decl: value, expr: values[i], scope: constants}
				}
			}
		}
	}
}

func foldString(expr ast.Expr, constants, qualified map[string]*stringConstant) (string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			return text, err == nil
		}
	case *ast.Ident:
		value := constants[expr.Name]
		if value != nil && (expr.Obj == nil || expr.Obj.Decl == value.decl) {
			return value.fold(qualified)
		}
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Obj == nil {
			if value := qualified[pkg.Name+"."+expr.Sel.Name]; value != nil {
				return value.fold(qualified)
			}
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := foldString(expr.X, constants, qualified)
			right, rightOK := foldString(expr.Y, constants, qualified)
			if leftOK && rightOK {
				return left + right, true
			}
		}
	case *ast.ParenExpr:
		return foldString(expr.X, constants, qualified)
	}
	return "", false
}

func (value *stringConstant) fold(qualified map[string]*stringConstant) (string, bool) {
	if value.expr != nil {
		pending := value.expr
		value.expr = nil // Do not follow a cycle in source that has not been type-checked.
		value.text, value.known = foldString(pending, value.scope, qualified)
	}
	return value.text, value.known
}
