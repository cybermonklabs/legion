// Command testfuncs reads the Go test files named on its standard input, one path a line, for
// scripts/production-unit.sh. (go run takes each argument ending in .go for a source file of the
// program, so the paths come on stdin.)
//
//	usage: testfuncs [-neither] < <file of test file paths, one a line>
//
// Without -neither, each file is one that only the module's untagged build compiles, and it prints
// the tests that go test runs from each: "<the file's directory> <test name>", one a line, in the
// order of the files and of their declarations, which the production unit takes as its run list.
// It reads each file with go/parser, as go test reads it: a test is a function with no receiver
// named Test, or Test followed by a character that is not a lower-case letter, that returns nothing
// and takes one parameter of type *T from the name the file imports "testing" as (an alias counts,
// and a dot import makes the type *T). An unnamed parameter, an aliased import and a signature
// split over lines read as any other. It refuses a function so named with another signature, but
// TestMain taking *M, since go test refuses its package. It also refuses each function with no
// receiver named as go test names a fuzz target or an example (Fuzz or Example, alone or followed
// by a character that is not a lower-case letter), whatever its signature: go test -run runs a
// fuzz target's seed corpus, and an example with an Output comment, beside the tests, and the
// production unit runs tests alone.
//
// With -neither, each file is a test file that neither the untagged build nor the testhooks build
// compiles, and it refuses each //go:build line before the file's package clause whose expression,
// as go/build/constraint reads it, holds testhooks negated (under an odd number of !, as in
// !testhooks, !(testhooks) and natslive && !testhooks): each go_test of the module builds with
// testhooks and the production unit with no tag, so no run compiles such a file. A file under
// another suite's tag alone (natslive, natslive && testhooks) passes.
//
// Each refusal is a line on standard error, "testfuncs: <file>:<line>:<column>: <why>". Once it has
// read every file, any refusal fails the read, exit 1; a file that does not parse fails it at once,
// and so does a standard input that names no file.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/build/constraint"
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
	neither := flag.Bool("neither", false, "read test files that neither build compiles, "+
		"refusing each whose //go:build expression negates testhooks")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr,
			"usage: testfuncs [-neither] < <file of test file paths, one a line>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	reader := tests
	if *neither {
		reader = func(fset *token.FileSet, path string) ([]string, []string, error) {
			refusals, err := negations(fset, path)
			return nil, refusals, err
		}
	}
	fset := token.NewFileSet()
	out := bufio.NewWriter(os.Stdout)
	in := bufio.NewScanner(os.Stdin)
	var refused []string
	read := 0
	for in.Scan() {
		path := in.Text()
		names, refusals, err := reader(fset, path)
		if err != nil {
			fail(err)
		}
		for _, name := range names {
			fmt.Fprintf(out, "%s %s\n", filepath.Dir(path), name)
		}
		refused = append(refused, refusals...)
		read++
	}
	if err := in.Err(); err != nil {
		fail(err)
	}
	if read == 0 {
		fail(errors.New("no test file was named on stdin, so it read nothing"))
	}
	if len(refused) > 0 {
		for _, refusal := range refused {
			fmt.Fprintf(os.Stderr, "testfuncs: %s\n", refusal)
		}
		os.Exit(1)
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

// alone ends the refusal of a function that go test -run runs beside the tests.
const alone = "; the production unit runs tests alone, " +
	"so it belongs in a file both builds compile, or its check in a test"

// tests is the names of the tests go test runs from the file at path, in their order, and a refusal
// for each function of the file that go test refuses or runs beside them.
func tests(fset *token.FileSet, path string) (names, refusals []string, err error) {
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	imported := testingNames(file)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		name := fn.Name.Name
		switch {
		case isTest(name, "Fuzz"):
			refusals = append(refusals, fmt.Sprintf("%s: %s is a fuzz target, whose seed corpus "+
				"go test -run runs beside the tests"+alone, fset.Position(fn.Pos()), name))
		case isTest(name, "Example"):
			refusals = append(refusals, fmt.Sprintf("%s: %s is an example, which go test -run runs "+
				"beside the tests where it has an Output comment"+alone,
				fset.Position(fn.Pos()), name))
		case !isTest(name, "Test"):
			// No function go test -run runs.
		case takes(fn.Type, imported, "T"):
			names = append(names, name)
		case name == "TestMain" && takes(fn.Type, imported, "M"):
			// The package's main, which runs its tests.
		default:
			refusals = append(refusals, fmt.Sprintf("%s: %s is named as a test but is not "+
				"func %s(*testing.T), so go test refuses its package",
				fset.Position(fn.Pos()), name, name))
		}
	}
	return names, refusals, nil
}

// negations is a refusal for each //go:build line before the package clause of the file at path
// whose expression holds testhooks negated.
func negations(fset *token.FileSet, path string) ([]string, error) {
	file, err := parser.ParseFile(fset, path, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var refusals []string
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, line := range group.List {
			if !constraint.IsGoBuild(line.Text) {
				continue
			}
			at := fset.Position(line.Pos())
			expr, err := constraint.Parse(line.Text)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", at, err)
			}
			if negatesHooks(expr, false) {
				refusals = append(refusals, fmt.Sprintf("%s: %s negates testhooks, so neither "+
					"the untagged build nor the testhooks build compiles the file and its tests run "+
					"nowhere: each go_test of the module builds with testhooks, and the production "+
					"unit with no tag", at, line.Text))
			}
		}
	}
	return refusals, nil
}

// negatesHooks says whether expr holds testhooks under an odd number of negations, negated saying
// whether expr itself is under one.
func negatesHooks(expr constraint.Expr, negated bool) bool {
	switch x := expr.(type) {
	case *constraint.TagExpr:
		return negated && x.Tag == "testhooks"
	case *constraint.NotExpr:
		return negatesHooks(x.X, !negated)
	case *constraint.AndExpr:
		return negatesHooks(x.X, negated) || negatesHooks(x.Y, negated)
	case *constraint.OrExpr:
		return negatesHooks(x.X, negated) || negatesHooks(x.Y, negated)
	}
	return false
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

// isTest says whether go test reads name as a function of the kind prefix names (Test, Fuzz or
// Example): the prefix alone, or followed by a character that is not a lower-case letter.
func isTest(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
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
