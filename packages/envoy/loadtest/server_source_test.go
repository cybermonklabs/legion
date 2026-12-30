package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/gosource"
)

type serverSource struct {
	rel     string
	file    *ast.File
	imports map[string]string
	site    func(ast.Node) string
}

func walkServerSource(t *testing.T, readFile func(serverSource), readSQL func(text, site string)) {
	t.Helper()
	module := strings.TrimSuffix(reflect.TypeFor[store.Pool]().PkgPath(), "/internal/dispatch/store")
	fset := token.NewFileSet()
	queue, seen := []string{"cmd/dispatch"}, map[string]bool{"cmd/dispatch": true}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		dir := filepath.Join("..", filepath.FromSlash(rel))
		parsed, err := gosource.ParseDir(fset, dir, gosource.BuildSelected)
		if err != nil {
			t.Fatal(err)
		}
		files := len(parsed)
		for _, file := range parsed {
			name := filepath.Base(fset.Position(file.Package).Filename)
			imports := map[string]string{}
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				under, ok := strings.CutPrefix(path, module+"/")
				if !ok {
					continue
				}
				alias := under[strings.LastIndex(under, "/")+1:]
				if spec.Name != nil {
					alias = spec.Name.Name
				}
				imports[alias] = under
				if !seen[under] {
					seen[under] = true
					queue = append(queue, under)
				}
			}
			site := func(n ast.Node) string {
				return fmt.Sprintf("%s/%s:%d", rel, name, fset.Position(n.Pos()).Line)
			}
			for _, group := range file.Comments {
				for _, c := range group.List {
					patterns, ok := strings.CutPrefix(c.Text, "//go:embed ")
					if !ok {
						continue
					}
					for _, pattern := range strings.Fields(patterns) {
						matches, err := filepath.Glob(filepath.Join(dir, strings.TrimPrefix(pattern, "all:")))
						if err != nil {
							t.Fatalf("%s: go:embed %s: %v", site(c), pattern, err)
						}
						for _, match := range matches {
							if err := filepath.WalkDir(match, func(path string, d fs.DirEntry, err error) error {
								if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
									return err
								}
								text, err := os.ReadFile(path)
								if err != nil {
									return err
								}
								embedded, _ := filepath.Rel("..", path)
								readSQL(string(text), filepath.ToSlash(embedded))
								return nil
							}); err != nil {
								t.Fatalf("read %s's embedded %s: %v", rel, match, err)
							}
						}
					}
				}
			}
			readFile(serverSource{rel: rel, file: file, imports: imports, site: site})
		}
		if files == 0 {
			t.Fatalf("%s holds no file of the server's build", rel)
		}
	}
}

func (s serverSource) stringConstants(consts map[string]string) {
	ast.Inspect(s.file, func(n ast.Node) bool {
		decl, ok := n.(*ast.GenDecl)
		if !ok || decl.Tok != token.CONST {
			return true
		}
		for _, spec := range decl.Specs {
			values := spec.(*ast.ValueSpec)
			for i, ident := range values.Names {
				if i < len(values.Values) {
					if text, ok := stringLiteral(values.Values[i]); ok {
						consts[s.rel+"."+ident.Name] = text
					}
				}
			}
		}
		return true
	})
}

func (s serverSource) constantName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return s.rel + "." + e.Name
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok && s.imports[x.Name] != "" {
			return s.imports[x.Name] + "." + e.Sel.Name
		}
	}
	return ""
}

func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}
