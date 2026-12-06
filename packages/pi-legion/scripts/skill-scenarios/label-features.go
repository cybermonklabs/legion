// label-features reads declarations only. It imports none of the label's packages and compiles no tests.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

type declaration struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
}

func declarations(root, pkg, wanted string) ([]declaration, error) {
	dir := filepath.Join(root, "packages", "daemon", "internal", pkg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	found := []declaration{}
	positions := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file := filepath.Join(dir, name)
		tree, err := parser.ParseFile(positions, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if tree.Name.Name != pkg {
			return nil, fmt.Errorf("%s declares package %s, not %s", file, tree.Name.Name, pkg)
		}
		for _, node := range tree.Decls {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Name.Name != wanted {
				continue
			}
			if pkg == "prompts" {
				if fn.Recv == nil || len(fn.Recv.List) != 1 {
					continue
				}
				receiver := fn.Recv.List[0].Type
				if pointer, ok := receiver.(*ast.StarExpr); ok {
					receiver = pointer.X
				}
				composer, ok := receiver.(*ast.Ident)
				if !ok || composer.Name != "Composer" {
					continue
				}
			} else if fn.Recv != nil {
				continue
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return nil, err
			}
			found = append(found, declaration{fn.Name.Name, filepath.ToSlash(rel), positions.Position(fn.Name.Pos()).Line})
		}
	}
	return found, nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: label-features <label checkout>")
		os.Exit(2)
	}
	answer := map[string][]declaration{}
	for _, query := range [2][2]string{{"daemon", "DeploymentRolesFragment"}, {"prompts", "ComposeSubOwner"}} {
		found, err := declarations(os.Args[1], query[0], query[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer[query[0]] = found
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
