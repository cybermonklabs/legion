// Command testfuncs prints the tests that go test runs from each Go test file named on its standard
// input, one path a line: "<the file's directory> <test name>", one a line, in the order of the
// files and of their declarations. scripts/production-unit.sh takes them as its run list. (go run
// takes each argument ending in .go for a source file of the program, so the paths come on stdin.)
//
// It reads each file with go/parser, as go test reads it: a test is a function with no receiver
// named Test, or Test followed by a character that is not a lower-case letter, that returns nothing
// and takes one parameter of type *T from the name the file imports "testing" as (an alias counts,
// and a dot import makes the type *T). An unnamed parameter, an aliased import and a signature
// split over lines read as any other. A function so named with another signature, but TestMain
// taking *M, fails the read, since go test refuses its package; so does a file that does not parse.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: testfuncs < <file of test file paths, one a line>")
		os.Exit(2)
	}
	fset := token.NewFileSet()
	out := bufio.NewWriter(os.Stdout)
	in := bufio.NewScanner(os.Stdin)
	read := 0
	for in.Scan() {
		path := in.Text()
		names, err := tests(fset, path)
		if err != nil {
			fail(err)
		}
		for _, name := range names {
			fmt.Fprintf(out, "%s %s\n", filepath.Dir(path), name)
		}
		read++
	}
	if err := in.Err(); err != nil {
		fail(err)
	}
	if read == 0 {
		fail(errors.New("no test file was named on stdin, so it read nothing"))
	}
	if err := out.Flush(); err != nil {
		fail(err)
	}
}

// fail ends the read with err, exit 1.
func fail(err error) {
	fmt.Fprintf(os.Stderr, "testfuncs: %v\n", err)
	os.Exit(1)
}

// tests is the names of the tests go test runs from the file at path, in their order.
func tests(fset *token.FileSet, path string) ([]string, error) {
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	imported := testingNames(file)
	var names []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !isTestName(fn.Name.Name) {
			continue
		}
		switch {
		case takes(fn.Type, imported, "T"):
			names = append(names, fn.Name.Name)
		case fn.Name.Name == "TestMain" && takes(fn.Type, imported, "M"):
			// The package's main, which runs its tests.
		default:
			return nil, fmt.Errorf("%s: %s is named as a test but is not func %s(*testing.T), "+
				"so go test refuses its package", fset.Position(fn.Pos()), fn.Name.Name, fn.Name.Name)
		}
	}
	return names, nil
}

// testingNames is each name the file imports "testing" as: testing, an alias, or "." for a dot
// import.
func testingNames(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "testing" {
			continue
		}
		if spec.Name == nil {
			names["testing"] = true
		} else {
			names[spec.Name.Name] = true
		}
	}
	return names
}

// isTestName says whether go test reads name as a test's: Test, or Test followed by a character
// that is not a lower-case letter.
func isTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(first)
}

// takes says whether a function of type fn has no type parameter, returns nothing and takes one
// parameter of type *<typ> from package testing, under a name the file imports it as.
func takes(fn *ast.FuncType, imported map[string]bool, typ string) bool {
	if fn.TypeParams != nil || fn.Results != nil && len(fn.Results.List) > 0 ||
		len(fn.Params.List) != 1 || len(fn.Params.List[0].Names) > 1 {
		return false
	}
	star, ok := fn.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch x := star.X.(type) {
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		return ok && imported[pkg.Name] && x.Sel.Name == typ
	case *ast.Ident:
		return imported["."] && x.Name == typ
	}
	return false
}
