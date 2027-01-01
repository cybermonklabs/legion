package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	testFunc    = regexp.MustCompile(`^func[[:space:]]+(Test|Fuzz|Example)([^a-z][A-Za-z0-9_]*)?[[:space:]]*\(`)
	funcPrefix  = regexp.MustCompile(`^func[[:space:]]+`)
	funcRest    = regexp.MustCompile(`[[:space:]]*\(.*$`)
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
		files = append(files, path)
	}
	if hasTests && len(files) == 0 {
		return nil, true, fmt.Errorf("%s: no tests constrained by //go:build %s alone or with testhooks", dir, tag)
	}
	return files, hasTests, nil
}

func sequentialNames(path string) ([]string, error) {
	names, err := testNames(path)
	if err != nil {
		return nil, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	testing := testingNames(file)
	var sequential []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || !slices.Contains(names, fn.Name.Name) {
			continue
		}
		if !startsParallel(fn, testing) {
			sequential = append(sequential, fn.Name.Name)
		}
	}
	return sequential, nil
}

func startsParallel(fn *ast.FuncDecl, testing map[string]bool) bool {
	param := testingT(fn.Type, testing)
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

func testingT(fn *ast.FuncType, testing map[string]bool) *ast.Ident {
	if fn.Params == nil || len(fn.Params.List) != 1 || len(fn.Params.List[0].Names) != 1 {
		return nil
	}
	star, ok := fn.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return nil
	}
	switch typ := star.X.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := typ.X.(*ast.Ident); !ok || !testing[pkg.Name] || typ.Sel.Name != "T" {
			return nil
		}
	case *ast.Ident:
		if !testing["."] || typ.Name != "T" {
			return nil
		}
	default:
		return nil
	}
	if name := fn.Params.List[0].Names[0]; name.Name != "_" {
		return name
	}
	return nil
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
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var names []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if testFunc.MatchString(line) {
			name := funcRest.ReplaceAllString(funcPrefix.ReplaceAllString(line, ""), "")
			if name != "TestMain" {
				names = append(names, name)
			}
		}
	}
	return names, scanner.Err()
}
