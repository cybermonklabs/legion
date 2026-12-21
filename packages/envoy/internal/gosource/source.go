package gosource

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

type Mode uint8

const (
	BuildSelected Mode = iota
	AllNonTest
)

func ParseFile(fset *token.FileSet, path string, source any) (*ast.File, error) {
	file, err := parser.ParseFile(fset, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return file, nil
}

func ParseDir(fset *token.FileSet, dir string, mode Mode) ([]*ast.File, error) {
	if mode != BuildSelected && mode != AllNonTest {
		return nil, fmt.Errorf("read %s: unknown source mode %d", dir, mode)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if mode == BuildSelected {
			match, err := build.Default.MatchFile(dir, name)
			if err != nil {
				return nil, fmt.Errorf("read the build constraints of %s: %w", filepath.Join(dir, name), err)
			}
			if !match {
				continue
			}
		}
		file, err := ParseFile(fset, filepath.Join(dir, name), nil)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func Declares(dir, function string) (bool, error) {
	receiver, name, method := strings.Cut(function, ".")
	if !method {
		name, receiver = receiver, ""
	}
	files, err := ParseDir(token.NewFileSet(), dir, AllNonTest)
	if err != nil {
		return false, err
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			if receiver == "" && fn.Recv == nil {
				return true, nil
			}
			if receiver != "" && fn.Recv != nil && len(fn.Recv.List) == 1 && receiverName(fn.Recv.List[0].Type) == receiver {
				return true, nil
			}
		}
	}
	return false, nil
}

func receiverName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}
