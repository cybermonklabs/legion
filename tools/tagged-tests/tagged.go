package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	files, hasTests, err := taggedFiles(dir, tag)
	if err != nil {
		return nil, err
	}
	if !hasTests {
		return nil, fmt.Errorf("no test files constrained by //go:build %s", tag)
	}
	var sequential []string
	for _, path := range files {
		found, err := sequentialNames(path)
		if err != nil {
			return nil, err
		}
		sequential = append(sequential, found...)
	}
	slices.Sort(sequential)
	return slices.Compact(sequential), nil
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
	files, hasTests, err := taggedFiles(dir, tag)
	if err != nil {
		return nil, hasTests, err
	}
	var names []string
	for _, path := range files {
		found, err := testNames(path)
		if err != nil {
			return nil, true, err
		}
		names = append(names, found...)
	}
	if hasTests && len(names) == 0 {
		return nil, true, fmt.Errorf("%s: no tests constrained by //go:build %s alone or with testhooks", dir, tag)
	}
	slices.Sort(names)
	return slices.Compact(names), hasTests, nil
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
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	config := types.Config{Error: func(error) {}}
	_, _ = config.Check(file.Name.Name, files, []*ast.File{file}, info)
	var sequential []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || !slices.Contains(names, fn.Name.Name) {
			continue
		}
		if !callsParallel(fn, info) {
			sequential = append(sequential, fn.Name.Name)
		}
	}
	return sequential, nil
}

func callsParallel(fn *ast.FuncDecl, info *types.Info) bool {
	param := testingT(fn.Type)
	if param == nil || fn.Body == nil || info.Defs[param] == nil {
		return false
	}
	for _, statement := range fn.Body.List {
		expression, ok := statement.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expression.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			continue
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Parallel" {
			continue
		}
		if receiver, ok := selector.X.(*ast.Ident); ok && info.Uses[receiver] == info.Defs[param] {
			return true
		}
	}
	return false
}

func testingT(fn *ast.FuncType) *ast.Ident {
	if fn.Params == nil || len(fn.Params.List) != 1 || len(fn.Params.List[0].Names) != 1 {
		return nil
	}
	star, ok := fn.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return nil
	}
	selector, ok := star.X.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "T" {
		return nil
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "testing" {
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
