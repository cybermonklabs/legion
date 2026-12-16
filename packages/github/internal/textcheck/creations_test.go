package textcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// jitProblems names, as file:line function, every function under root whose body holds a string
// literal opening a database's creation and calls no function named WithoutJIT; and, when no
// function under root holds such a literal, that the walk read none. Comments are not literals, so
// prose is not read.
func jitProblems(t *testing.T, root string) []string {
	t.Helper()
	opening := "create" + " database" // written apart so this file holds no opening of its own
	var problems []string
	creations := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			var creates token.Pos
			calls := false
			ast.Inspect(function.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.BasicLit:
					if node.Kind == token.STRING && !creates.IsValid() {
						text, err := strconv.Unquote(node.Value)
						if err != nil {
							text = node.Value
						}
						if strings.Contains(strings.ToLower(text), opening) {
							creates = node.Pos()
						}
					}
				case *ast.CallExpr:
					switch callee := node.Fun.(type) {
					case *ast.Ident:
						calls = calls || callee.Name == "WithoutJIT"
					case *ast.SelectorExpr:
						calls = calls || callee.Sel.Name == "WithoutJIT"
					}
				}
				return true
			})
			if !creates.IsValid() {
				continue
			}
			creations++
			if !calls {
				problems = append(problems, filepath.ToSlash(relative)+":"+strconv.Itoa(files.Position(creates).Line)+" "+function.Name.Name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files under %s: %v", root, err)
	}
	if creations == 0 {
		problems = append(problems, "the walk under "+root+" read no database creation, so it checked nothing")
	}
	slices.Sort(problems)
	return problems
}
