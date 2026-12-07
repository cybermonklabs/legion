// label-features reads declarations, and with -roles-calls the calls of DeploymentRolesFragment. It
// imports none of the label's packages and compiles no tests.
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

// call is one call of a function in a package's non-test Go: its file from the checkout's root,
// the line of the call, and the first and last line of the innermost statement that holds it.
type call struct {
	File  string `json:"file"`
	Line  int    `json:"line"`
	First int    `json:"first"`
	Last  int    `json:"last"`
}

// parsedFile is one non-test Go file of a package: its path from the checkout's root, and its tree.
type parsedFile struct {
	rel  string
	tree *ast.File
}

// packageFiles parses each non-test Go file of packages/daemon/internal/<pkg> of the checkout root,
// in the order of their names, and refuses a file of another package.
func packageFiles(root, pkg string, positions *token.FileSet) ([]parsedFile, error) {
	dir := filepath.Join(root, "packages", "daemon", "internal", pkg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := []parsedFile{}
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
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return nil, err
		}
		files = append(files, parsedFile{filepath.ToSlash(rel), tree})
	}
	return files, nil
}

func declarations(root, pkg, wanted string) ([]declaration, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, pkg, positions)
	if err != nil {
		return nil, err
	}
	found := []declaration{}
	for _, file := range files {
		for _, node := range file.tree.Decls {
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
			found = append(found, declaration{fn.Name.Name, file.rel, positions.Position(fn.Name.Pos()).Line})
		}
	}
	return found, nil
}

// calls lists each call of the function wanted, by its name or as a selector's, in the non-test Go
// of packages/daemon/internal/<pkg>, in the order of the files' names and the calls' places, each
// with the lines of the innermost statement that holds it (the call's own where none does). A
// declaration, a comment or a string that names the function is no call.
func calls(root, pkg, wanted string) ([]call, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, pkg, positions)
	if err != nil {
		return nil, err
	}
	found := []call{}
	for _, file := range files {
		var path []ast.Node
		ast.Inspect(file.tree, func(node ast.Node) bool {
			if node == nil {
				path = path[:len(path)-1]
				return true
			}
			path = append(path, node)
			expression, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fun := expression.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			if name != wanted {
				return true
			}
			line := positions.Position(expression.Pos()).Line
			first, last := line, positions.Position(expression.End()).Line
			for at := len(path) - 2; at >= 0; at-- {
				if statement, ok := path[at].(ast.Stmt); ok {
					first = positions.Position(statement.Pos()).Line
					last = positions.Position(statement.End()).Line
					break
				}
			}
			found = append(found, call{file.rel, line, first, last})
			return true
		})
	}
	return found, nil
}

func main() {
	var answer any
	switch {
	case len(os.Args) == 3 && os.Args[1] == "-roles-calls":
		found, err := calls(os.Args[2], "daemon", "DeploymentRolesFragment")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer = found
	case len(os.Args) == 2:
		declared := map[string][]declaration{}
		for _, query := range [2][2]string{{"daemon", "DeploymentRolesFragment"}, {"prompts", "ComposeSubOwner"}} {
			found, err := declarations(os.Args[1], query[0], query[1])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			declared[query[0]] = found
		}
		answer = declared
	default:
		fmt.Fprintln(os.Stderr, "usage: label-features <label checkout> | label-features -roles-calls <label checkout>")
		os.Exit(2)
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
