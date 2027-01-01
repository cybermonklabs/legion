package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	notTagChar  = regexp.MustCompile(`[^[:alnum:]_.]`)
)

// TaggedFilter returns a -test.run filter, one part for each package of inputs, that names the tests of
// its test files that //go:build tag constrains. It names the functions that the test main of rules_go
// (go/tools/builders/generate_test_main.go) runs: a Test or Fuzz function with no result list and one
// parameter of type *x.T or *x.F, and an example with an Output comment. It leaves out the names that
// nogo's tests analyzer refuses: a lower-case letter after Test or Fuzz, and a generic test.
func TaggedFilter(root, tag string, inputs []string) (string, error) {
	var dirs, parts []string
	for _, input := range inputs {
		dir, err := packageDir(root, input)
		if err != nil {
			return "", err
		}
		if slices.Contains(dirs, dir) {
			continue
		}
		dirs = append(dirs, dir)
		names, hasTests, err := taggedNames(dir, tag)
		if err != nil {
			return "", err
		}
		if hasTests {
			parts = append(parts, "^("+strings.Join(names, "|")+")$")
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("no test files constrained by //go:build %s", tag)
	}
	return strings.Join(parts, ","), nil
}

func SequentialTests(root, tag, input string) ([]string, error) {
	dir, err := packageDir(root, input)
	if err != nil {
		return nil, err
	}
	sequential, hasTests, err := readTaggedFiles(dir, tag, sequentialNames)
	if err != nil {
		return nil, err
	}
	if !hasTests {
		return nil, fmt.Errorf("no test files constrained by //go:build %s", tag)
	}
	return sequential, nil
}

func packageDir(root, input string) (string, error) {
	if strings.HasPrefix(input, "-") || strings.HasPrefix(input, "@") || strings.Contains(input, "...") {
		return "", fmt.Errorf("%s: tagged mode requires a concrete package", input)
	}
	dir := input
	if strings.HasPrefix(input, "//") {
		dir, _, _ = strings.Cut(input[2:], ":")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, filepath.FromSlash(dir))
	}
	return dir, nil
}

func taggedNames(dir, tag string) ([]string, bool, error) {
	names, hasTests, err := readTaggedFiles(dir, tag, testNames)
	if err == nil && hasTests && len(names) == 0 {
		err = fmt.Errorf("%s: no tests constrained by //go:build %s alone or with testhooks", dir, tag)
	}
	if err != nil {
		return nil, hasTests, err
	}
	return names, hasTests, nil
}

func readTaggedFiles(dir, tag string, read func(file *ast.File) []string) ([]string, bool, error) {
	files, hasTests, err := taggedFiles(dir, tag)
	if err != nil {
		return nil, hasTests, err
	}
	var found []string
	for _, path := range files {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, true, err
		}
		found = append(found, read(file)...)
	}
	slices.Sort(found)
	return slices.Compact(found), hasTests, nil
}

func taggedFiles(dir, tag string) ([]string, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	context := build.Default
	context.BuildTags = []string{tag, "testhooks"}
	var files []string
	hasTests := false
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		hasTests = true
		path := filepath.Join(dir, entry.Name())
		constraint, err := constraintOf(path)
		if err != nil {
			return nil, true, err
		}
		if constraint != tag && constraint != tag+" && testhooks" {
			if slices.Contains(strings.Fields(notTagChar.ReplaceAllString(constraint, " ")), tag) {
				return nil, true, fmt.Errorf("%s: //go:build %s mentions %s in an unsupported shape", path, constraint, tag)
			}
			continue
		}
		built, err := context.MatchFile(dir, entry.Name())
		if err != nil {
			return nil, true, err
		}
		if built {
			files = append(files, path)
		}
	}
	if hasTests && len(files) == 0 {
		return nil, true, fmt.Errorf("%s: no tests constrained by //go:build %s alone or with testhooks", dir, tag)
	}
	return files, hasTests, nil
}

func sequentialNames(file *ast.File) []string {
	var sequential []string
	for _, fn := range testFuncs(file) {
		if strings.HasPrefix(fn.Name.Name, "Test") && !startsParallel(fn) {
			sequential = append(sequential, fn.Name.Name)
		}
	}
	return sequential
}

func testFuncs(file *ast.File) []*ast.FuncDecl {
	var found []*ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if named(fn.Name.Name, "Test") && takes(fn.Type, "T") || named(fn.Name.Name, "Fuzz") && takes(fn.Type, "F") {
			found = append(found, fn)
		}
	}
	return found
}

func named(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

func takes(fn *ast.FuncType, typ string) bool {
	if fn.TypeParams != nil || fn.Results != nil || fn.Params.NumFields() != 1 {
		return false
	}
	star, ok := fn.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	selector, ok := star.X.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == typ
}

func startsParallel(fn *ast.FuncDecl) bool {
	names := fn.Type.Params.List[0].Names
	if len(names) != 1 || fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	expression, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expression.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Parallel" {
		return false
	}
	receiver, ok := selector.X.(*ast.Ident)
	return ok && receiver.Name == names[0].Name
}

func constraintOf(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if buildLine.MatchString(line) {
			return strings.TrimSpace(buildLine.ReplaceAllString(line, "")), nil
		}
		if packageLine.MatchString(line) {
			return "", nil
		}
	}
	return "", scanner.Err()
}

func testNames(file *ast.File) []string {
	var names []string
	for _, fn := range testFuncs(file) {
		names = append(names, fn.Name.Name)
	}
	for _, example := range doc.Examples(file) {
		if example.Output != "" || example.EmptyOutput {
			names = append(names, "Example"+example.Name)
		}
	}
	return names
}
