package testexec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func Unguarded(root string) ([]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	moduleRoot, module, err := owningModule(root)
	if err != nil {
		return nil, fmt.Errorf("read the module owning %s: %w", root, err)
	}
	dirs, tests := map[string][]string{}, 0
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == root {
				return nil
			}
			name := entry.Name()
			if name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") {
			dirs[filepath.Dir(path)] = append(dirs[filepath.Dir(path)], path)
			if strings.HasSuffix(path, "_test.go") {
				tests++
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if tests == 0 {
		return nil, fmt.Errorf("read no Go test file under %s: it holds none, or each directory below it that holds one has a go.mod of its own and is another module, so no write a test makes was read", root)
	}
	var offences []string
	for dir, paths := range dirs {
		relative, err := filepath.Rel(moduleRoot, dir)
		if err != nil {
			return nil, err
		}
		importPath := module
		if relative != "." {
			importPath += "/" + filepath.ToSlash(relative)
		}
		writer := importPath == "github.com/sjawhar/envoy/programfile" ||
			importPath == "github.com/cybermonklabs/legion/packages/envoy/programfile"
		found, err := unguardedInPackage(root, writer, paths)
		if err != nil {
			return nil, err
		}
		offences = append(offences, found...)
	}
	slices.Sort(offences)
	return offences, nil
}

func owningModule(root string) (string, string, error) {
	for directory := root; ; directory = filepath.Dir(directory) {
		path := filepath.Join(directory, "go.mod")
		if _, err := os.Stat(path); err == nil {
			module, err := modulePath(path)
			return directory, module, err
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", err
		}
		if parent := filepath.Dir(directory); parent == directory {
			return "", "", fmt.Errorf("no go.mod at or above %s", root)
		}
	}
}

func modulePath(path string) (string, error) {
	command := exec.Command("go", "mod", "edit", "-json", path)
	command.Dir = filepath.Dir(path)
	command.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("read %s with go mod edit -json: %v: %s", path, err, stderr.String())
	}
	var metadata struct{ Module struct{ Path string } }
	if err := json.Unmarshal(output, &metadata); err != nil {
		return "", fmt.Errorf("read %s with go mod edit -json: %w", path, err)
	}
	if metadata.Module.Path == "" {
		return "", fmt.Errorf("%s declares no module", path)
	}
	return metadata.Module.Path, nil
}

func unguardedInPackage(root string, writer bool, paths []string) ([]string, error) {
	files := token.NewFileSet()
	parsed := map[string]*ast.File{}
	parallel, support := false, false
	for _, path := range paths {
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		parsed[path] = file
		if strings.HasSuffix(path, "_test.go") {
			parallel = parallel || callsParallel(file)
			continue
		}
		name := file.Name.Name
		support = support || strings.HasPrefix(name, "test") || strings.HasSuffix(name, "test")
		if writer {
			file.Decls = slices.DeleteFunc(file.Decls, func(declaration ast.Decl) bool {
				function, ok := declaration.(*ast.FuncDecl)
				return ok && function.Recv == nil && function.Name.Name == "Write"
			})
		}
	}
	var offences []string
	for _, path := range paths {
		test := strings.HasSuffix(path, "_test.go")
		if test && !parallel && !support {
			continue
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		for _, line := range executableWrites(files, parsed[path]) {
			offences = append(offences, filepath.ToSlash(relative)+":"+strconv.Itoa(line))
		}
	}
	return offences, nil
}

func callsParallel(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 0 {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Parallel" {
				found = true
			}
		}
		return !found
	})
	return found
}

var osWriters = map[string]bool{"WriteFile": true, "OpenFile": true, "Create": true, "CreateTemp": true, "Chmod": true}

func executableWrites(files *token.FileSet, file *ast.File) []int {
	osName, lines := "", map[int]bool{}
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "os" {
			continue
		}
		switch {
		case spec.Name == nil:
			osName = "os"
		case spec.Name.Name == ".":
			lines[files.Position(spec.Pos()).Line] = true
		case spec.Name.Name != "_":
			osName = spec.Name.Name
		}
	}
	if osName != "" {
		osFunc := func(expression ast.Expr) string {
			if selector, ok := expression.(*ast.SelectorExpr); ok {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == osName {
					return selector.Sel.Name
				}
			}
			return ""
		}
		called := map[*ast.SelectorExpr]bool{}
		for _, declaration := range file.Decls {
			for _, open := range executableOpens(declaration, osFunc, called) {
				lines[files.Position(open.Pos()).Line] = true
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && !called[selector] && osWriters[osFunc(selector)] {
				lines[files.Position(selector.Pos()).Line] = true
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(lines))
}

func executableOpens(declaration ast.Decl, osFunc func(ast.Expr) string, called map[*ast.SelectorExpr]bool) []*ast.CallExpr {
	var opens, chmods []*ast.CallExpr
	byPath, byHandle := map[string][]*ast.CallExpr{}, map[string][]*ast.CallExpr{}
	held := func(expression ast.Expr) []*ast.CallExpr {
		if open := fileOpen(expression, osFunc); open != nil {
			return []*ast.CallExpr{open}
		}
		return byHandle[handleOf(expression)]
	}
	named := func(path ast.Expr) []*ast.CallExpr {
		if file := nameOf(path); file != nil {
			if open := fileOpen(file, osFunc); open != nil {
				return []*ast.CallExpr{open}
			}
		}
		return byPath[pathOf(path)]
	}
	var assigned func(handle string, value ast.Expr)
	assigned = func(handle string, value ast.Expr) {
		if handle == "_" {
			return
		}
		literal, _ := ast.Unparen(value).(*ast.CompositeLit)
		if address, ok := ast.Unparen(value).(*ast.UnaryExpr); ok && address.Op == token.AND {
			literal, _ = ast.Unparen(address.X).(*ast.CompositeLit)
		}
		if literal == nil {
			files := held(value)
			byHandle[handle] = append(byHandle[handle], files...)
			byPath[handle+".Name()"] = append(byPath[handle+".Name()"], files...)
			return
		}
		for _, element := range literal.Elts {
			if field, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := field.Key.(*ast.Ident); ok {
					assigned(handle+"."+key.Name, field.Value)
				}
			}
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for i := range min(len(node.Lhs), len(node.Rhs)) {
				assigned(handleOf(node.Lhs[i]), node.Rhs[i])
			}
		case *ast.ValueSpec:
			for i := range min(len(node.Names), len(node.Values)) {
				assigned(node.Names[i].Name, node.Values[i])
			}
		case *ast.CallExpr:
			function := osFunc(node.Fun)
			if function != "" {
				called[node.Fun.(*ast.SelectorExpr)] = true
			}
			switch {
			case (function == "WriteFile" || function == "OpenFile") && len(node.Args) == 3:
				if !withoutExecuteBit(node.Args[2]) {
					opens = append(opens, node)
				}
				path := pathOf(node.Args[0])
				byPath[path] = append(byPath[path], node)
			case function == "Create" && len(node.Args) == 1:
				path := pathOf(node.Args[0])
				byPath[path] = append(byPath[path], node)
			case function == "Rename" && len(node.Args) == 2:
				to := pathOf(node.Args[1])
				byPath[to] = append(byPath[to], named(node.Args[0])...)
			case function == "Chmod" && len(node.Args) == 2 && !withoutExecuteBit(node.Args[1]):
				chmods = append(chmods, node)
			case function == "" && len(node.Args) == 1:
				if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Chmod" && !withoutExecuteBit(node.Args[0]) {
					chmods = append(chmods, node)
				}
			}
		}
		return true
	})
	for _, chmod := range chmods {
		if osFunc(chmod.Fun) == "Chmod" {
			opens = append(opens, named(chmod.Args[0])...)
		} else {
			opens = append(opens, held(chmod.Fun.(*ast.SelectorExpr).X)...)
		}
	}
	return opens
}

func fileOpen(value ast.Expr, osFunc func(ast.Expr) string) *ast.CallExpr {
	call, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok {
		return nil
	}
	if function := osFunc(call.Fun); function == "Create" || function == "CreateTemp" || function == "OpenFile" {
		return call
	}
	for _, argument := range call.Args {
		if open := fileOpen(argument, osFunc); open != nil {
			return open
		}
	}
	return nil
}

func handleOf(expression ast.Expr) string {
	switch node := expression.(type) {
	case *ast.ParenExpr:
		return handleOf(node.X)
	case *ast.StarExpr:
		return handleOf(node.X)
	case *ast.SelectorExpr:
		return handleOf(node.X) + "." + node.Sel.Name
	}
	return types.ExprString(expression)
}

func pathOf(path ast.Expr) string {
	if file := nameOf(path); file != nil {
		return handleOf(file) + ".Name()"
	}
	return types.ExprString(path)
}

func nameOf(path ast.Expr) ast.Expr {
	if call, ok := ast.Unparen(path).(*ast.CallExpr); ok && len(call.Args) == 0 {
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Name" {
			return selector.X
		}
	}
	return nil
}

func withoutExecuteBit(mode ast.Expr) bool {
	if value, constant := modeOf(mode); constant {
		return value&0o111 == 0
	}
	masked, ok := ast.Unparen(mode).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	switch masked.Op {
	case token.AND:
		for _, side := range []ast.Expr{masked.X, masked.Y} {
			if value, constant := modeOf(side); constant && value&0o111 == 0 {
				return true
			}
		}
	case token.AND_NOT:
		value, constant := modeOf(masked.Y)
		return constant && value&0o111 == 0o111
	}
	return false
}

func modeOf(expression ast.Expr) (int64, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.INT {
			return 0, false
		}
		value, err := strconv.ParseInt(strings.ReplaceAll(node.Value, "_", ""), 0, 64)
		return value, err == nil
	case *ast.ParenExpr:
		return modeOf(node.X)
	case *ast.CallExpr:
		if len(node.Args) != 1 {
			return 0, false
		}
		switch fun := node.Fun.(type) {
		case *ast.SelectorExpr:
			if fun.Sel.Name != "FileMode" {
				return 0, false
			}
		case *ast.Ident:
			if fun.Name != "FileMode" {
				return 0, false
			}
		default:
			return 0, false
		}
		return modeOf(node.Args[0])
	case *ast.BinaryExpr:
		left, leftConstant := modeOf(node.X)
		right, rightConstant := modeOf(node.Y)
		if !leftConstant || !rightConstant {
			return 0, false
		}
		switch node.Op {
		case token.OR:
			return left | right, true
		case token.AND:
			return left & right, true
		case token.XOR:
			return left ^ right, true
		case token.ADD:
			return left + right, true
		}
	}
	return 0, false
}
