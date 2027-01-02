package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
)

func goFiles(directory string, each func(file *ast.File, fileSet *token.FileSet)) (read int, err error) {
	paths, err := filepath.Glob(filepath.Join(directory, "*.go"))
	if err != nil {
		return 0, err
	}
	fileSet := token.NewFileSet()
	for _, at := range paths {
		if strings.HasSuffix(at, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileSet, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return read, fmt.Errorf("parse %s: %w", at, err)
		}
		read++
		each(file, fileSet)
	}
	return read, nil
}
