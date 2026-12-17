// label-features reads the declarations of the prompts Composer's ComposeSubOwner, and with
// -step-roles the step roles the label's plan package declares. It imports none of the label's
// packages and compiles no tests.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type declaration struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// roleNames is the step roles a label's daemon declares: the Name of each element of its plan
// package's builtinRoles, in their order, with the file and line of the declaration.
type roleNames struct {
	File  string   `json:"file"`
	Line  int      `json:"line"`
	Names []string `json:"names"`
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

// composerMethods lists each declaration of the method wanted of the Composer type, by value or
// by pointer, in the non-test Go of packages/daemon/internal/prompts.
func composerMethods(root, wanted string) ([]declaration, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, "prompts", positions)
	if err != nil {
		return nil, err
	}
	found := []declaration{}
	for _, file := range files {
		for _, node := range file.tree.Decls {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Name.Name != wanted || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			receiver := fn.Recv.List[0].Type
			if pointer, ok := receiver.(*ast.StarExpr); ok {
				receiver = pointer.X
			}
			if composer, ok := receiver.(*ast.Ident); !ok || composer.Name != "Composer" {
				continue
			}
			found = append(found, declaration{fn.Name.Name, file.rel, positions.Position(fn.Name.Pos()).Line})
		}
	}
	return found, nil
}

// stepRoles reads the one declaration `var builtinRoles = []RoleDef{...}` of the non-test Go of
// packages/daemon/internal/plan, and the Name of each RoleDef it lists, a string literal. A
// package that holds no such declaration, more than one, or one of another shape is refused,
// naming what it found: no list of roles stands in for the label's own.
func stepRoles(root string) (roleNames, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, "plan", positions)
	if err != nil {
		return roleNames{}, fmt.Errorf("the label's step roles (builtinRoles of packages/daemon/internal/plan): %w", err)
	}
	found := []roleNames{}
	for _, file := range files {
		for _, node := range file.tree.Decls {
			decl, ok := node.(*ast.GenDecl)
			if !ok || decl.Tok != token.VAR {
				continue
			}
			for _, spec := range decl.Specs {
				value := spec.(*ast.ValueSpec)
				for at, name := range value.Names {
					if name.Name != "builtinRoles" {
						continue
					}
					line := positions.Position(name.Pos()).Line
					if at >= len(value.Values) {
						return roleNames{}, fmt.Errorf("%s:%d declares builtinRoles with no value", file.rel, line)
					}
					names, err := roleDefNames(value.Values[at])
					if err != nil {
						return roleNames{}, fmt.Errorf("%s:%d: builtinRoles %w", file.rel, line, err)
					}
					found = append(found, roleNames{file.rel, line, names})
				}
			}
		}
	}
	switch len(found) {
	case 0:
		return roleNames{}, errors.New("the non-test Go of packages/daemon/internal/plan declares no var builtinRoles, the label's step roles")
	case 1:
		return found[0], nil
	}
	return roleNames{}, fmt.Errorf("the non-test Go of packages/daemon/internal/plan declares builtinRoles %d times", len(found))
}

// roleDefNames reads a []RoleDef composite literal: the Name of each element, a string literal.
func roleDefNames(value ast.Expr) ([]string, error) {
	list, ok := value.(*ast.CompositeLit)
	if !ok {
		return nil, errors.New("is no composite literal")
	}
	slice, ok := list.Type.(*ast.ArrayType)
	if !ok || slice.Len != nil {
		return nil, errors.New("is no []RoleDef literal")
	}
	if element, named := slice.Elt.(*ast.Ident); !named || element.Name != "RoleDef" {
		return nil, errors.New("is no []RoleDef literal")
	}
	names := []string{}
	for at, item := range list.Elts {
		def, ok := item.(*ast.CompositeLit)
		if !ok {
			return nil, fmt.Errorf("element %d is no RoleDef literal", at+1)
		}
		name := ""
		for _, field := range def.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := pair.Key.(*ast.Ident)
			literal, isString := pair.Value.(*ast.BasicLit)
			if !ok || key.Name != "Name" || !isString || literal.Kind != token.STRING {
				continue
			}
			unquoted, err := strconv.Unquote(literal.Value)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", at+1, err)
			}
			name = unquoted
		}
		if name == "" {
			return nil, fmt.Errorf("element %d names no Name as a string literal", at+1)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("lists no role")
	}
	return names, nil
}

func main() {
	var answer any
	switch {
	case len(os.Args) == 3 && os.Args[1] == "-step-roles":
		found, err := stepRoles(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer = found
	case len(os.Args) == 2:
		found, err := composerMethods(os.Args[1], "ComposeSubOwner")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer = map[string][]declaration{"prompts": found}
	default:
		fmt.Fprintln(os.Stderr, "usage: label-features <label checkout> | label-features -step-roles <label checkout>")
		os.Exit(2)
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
