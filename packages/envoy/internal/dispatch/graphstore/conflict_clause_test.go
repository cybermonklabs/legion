package graphstore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOneConflictClauseServesEveryWriteOfTheTuples(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	shared := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, isLiteral := node.(*ast.BasicLit)
			if !isLiteral || literal.Kind != token.STRING {
				return true
			}
			statement, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatalf("read the string at %s: %v", files.Position(literal.Pos()), err)
			}
			if statement == repeatKey {
				shared++
				return true
			}
			for _, clause := range strings.Split(normalise(statement), "on conflict")[1:] {
				if !strings.HasPrefix(clause, " (kind, id) ") {
					t.Errorf("%s writes a conflict clause of its own, %q: a write of graph_tuples ends in repeatKey, and a write of graph_nodes names its key (kind, id)",
						files.Position(literal.Pos()), "on conflict"+clause)
				}
			}
			return true
		})
	}
	if shared != 1 {
		t.Errorf("the package's source holds the text of repeatKey %d times, want once, in the constant", shared)
	}
}
