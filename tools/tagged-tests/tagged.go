package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	notTagChar  = regexp.MustCompile(`[^[:alnum:]_.]`)
)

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

func readTaggedFiles(dir, tag string, read func(path string) ([]string, error)) ([]string, bool, error) {
	files, hasTests, err := taggedFiles(dir, tag)
	if err != nil {
		return nil, hasTests, err
	}
	var found []string
	for _, path := range files {
		names, err := read(path)
		if err != nil {
			return nil, true, err
		}
		found = append(found, names...)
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

func sequentialNames(path string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	testing := testingNames(file)
	var sequential []string
	for _, fn := range declaredTests(file) {
		if strings.HasPrefix(fn.Name.Name, "Test") && !startsParallel(fn, testing) {
			sequential = append(sequential, fn.Name.Name)
		}
	}
	return sequential, nil
}

func declaredTests(file *ast.File) []*ast.FuncDecl {
	testing := testingNames(file)
	var found []*ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Results != nil || fn.Name.Name == "TestMain" {
			continue
		}
		name := fn.Name.Name
		_, test := testingParam(fn.Type, testing, "T")
		_, fuzz := testingParam(fn.Type, testing, "F")
		if named(name, "Test") && test || named(name, "Fuzz") && fuzz || named(name, "Example") && fn.Type.Params.NumFields() == 0 {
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

func startsParallel(fn *ast.FuncDecl, testing map[string]bool) bool {
	param, _ := testingParam(fn.Type, testing, "T")
	if param == nil || fn.Body == nil || len(fn.Body.List) == 0 {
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
	return ok && receiver.Name == param.Name
}

func testingNames(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "testing" {
			continue
		}
		name := "testing"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = true
	}
	return names
}

func testingParam(fn *ast.FuncType, testing map[string]bool, typ string) (*ast.Ident, bool) {
	if fn.Params == nil || len(fn.Params.List) != 1 || len(fn.Params.List[0].Names) > 1 {
		return nil, false
	}
	star, ok := fn.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return nil, false
	}
	switch t := star.X.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); !ok || !testing[pkg.Name] || t.Sel.Name != typ {
			return nil, false
		}
	case *ast.Ident:
		if !testing["."] || t.Name != typ {
			return nil, false
		}
	default:
		return nil, false
	}
	if names := fn.Params.List[0].Names; len(names) == 1 && names[0].Name != "_" {
		return names[0], true
	}
	return nil, true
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

func testNames(path string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, fn := range declaredTests(file) {
		names = append(names, fn.Name.Name)
	}
	return names, nil
}
