package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestOnlyThePassRestoresAPrivateProject(t *testing.T) {
	t.Parallel()
	const accessImport = "github.com/sjawhar/envoy/internal/dispatch/access"
	var callers []string
	read, err := goFiles([]string{"../dispatch", "../../cmd/dispatch", "../../../../dispatch"}, false, func(at string, file *ast.File, _ *token.FileSet) {
		names := importNames(file, accessImport)
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "RestorePrivate" {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && names[pkg.Name] {
				callers = append(callers, filepath.ToSlash(at))
			}
			return true
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"../../../../dispatch/internal/privateprojects/privateprojects.go"}; !slices.Equal(callers, want) {
		t.Errorf("of %d files, %v name access.RestorePrivate, want %v alone: a person's switch is access.SetVisibility, whose conditions the repair does not take", read, callers, want)
	}
}

func goFiles(roots []string, shallow bool, each func(at string, file *ast.File, fileSet *token.FileSet)) (read int, err error) {
	fileSet := token.NewFileSet()
	for _, root := range roots {
		err = filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if at != root && (shallow || entry.Name() == "testdata" || entry.Name() == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fileSet, at, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			read++
			each(at, file, fileSet)
			return nil
		})
		if err != nil {
			return read, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return read, nil
}

func importNames(file *ast.File, importPath string) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		if written, _ := strconv.Unquote(spec.Path.Value); written != importPath {
			continue
		}
		if spec.Name == nil {
			names[path.Base(importPath)] = true
		} else {
			names[spec.Name.Name] = true
		}
	}
	return names
}
