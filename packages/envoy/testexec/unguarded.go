package testexec

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Unguarded names, as a root-relative path and line ("dir/file.go:12"), sorted, each place under
// root that opens a file for writing by package os rather than by programfile.Write and gives it
// an execute bit, where the file may run while another goroutine of its process forks:
//
//   - in any file that is no test file (_test.go): the code a deployment runs, whose processes
//     start commands from many goroutines, and a test-support package, which is a package whose
//     name begins or ends with "test" (clitest, testbin, capabilitiestest), whose functions tests
//     of any package call;
//   - in a test file of a package whose tests run beside each other, which is a package one of
//     whose test files calls Parallel, on a test or a subtest, and in a test file of a test-support
//     package.
//
// Such a place is a call of os.WriteFile or os.OpenFile whose mode has an execute bit. It is also
// a call of os.WriteFile, os.OpenFile, os.Create or os.CreateTemp whose file the same top-level
// function gives an execute bit with a Chmod: os.Chmod of the path the call names, spelled the
// same way, or of a path an os.Rename of the function moved it to after the open, or the Chmod
// method of an expression that holds the file, or os.Chmod of that one's Name(). The open holds
// its file, and so does a call that wraps it, at any depth, as must(wrap(os.CreateTemp(dir, "")))
// does. So does a variable or field an assignment of the function gave one of those, or a
// variable or field that held the file at that point, as g := f does. When the value assigned is
// a keyed composite literal or its address, so does each field the literal sets to one of those,
// in a nested literal too: h := &holder{f: f} gives h.f the file. The check reads a variable or
// field with its parentheses and stars dropped, so (*h).f is h.f. A mode the check cannot read as
// holding no execute bit, in the open or in the Chmod, is named too: one that is neither a
// constant nor masked by one, as perm&^0o111 is (withoutExecuteBit). So is a use of os.WriteFile,
// os.OpenFile, os.Create, os.CreateTemp or os.Chmod as a function value, whose file and mode it
// cannot follow, and a dot import of os, whose calls it cannot tell from the file's own functions.
// The one place left out is programfile.Write itself: the function Write of the package
// github.com/sjawhar/envoy/programfile, in a file that is no test file; every other function of
// that package is read, and so is a package of that name at any other import path. A directory
// below root that holds a go.mod of its own is another module, which that module's check reads,
// and node_modules, vendor, testdata and dot directories are not Go source of the module.
//
// Unguarded fails, naming root, where a check of root would name no write and pass while it read
// nothing, or read only part of its module: root holds no go.mod, as the parent of a module's
// directory or one of its subdirectories does; its go.mod cannot be read; its go.mod declares no
// module; or it read no test file under root, as under a root that holds none or whose every
// directory that holds one is another module. It also fails with the error of a directory below
// root it cannot read and of a Go file it cannot parse.
//
// The check reads each file's syntax alone, with no types, so it cannot see:
//
//   - a Chmod in another function than the open, or of the same path spelled another way, as a
//     variable that holds the filepath.Join the open spelled out, or the file's Name() kept in a
//     variable;
//   - a file handed to a name other than one an assignment of the open's own function gives it
//     from the open, from a call that wraps it or from a variable or field that holds it, directly
//     or through a keyed composite literal: a parameter of another top-level function, a channel,
//     a positional composite literal, a slice that append adds it to, the address of a variable
//     that holds it, or a copy of a struct value that holds it in a field;
//   - a file opened inside a function that returns it, such as a helper that calls os.CreateTemp
//     and returns the file, which its caller then gives an execute bit;
//   - a file written by another function of package os (os.CopyFS) or by a function of another
//     package (io/ioutil.WriteFile, syscall.Open, unix.Openat, a helper of another package);
//   - a test file of a package whose tests run one at a time, and is not a test-support package:
//     its test binary runs one test at a time, so only that test's own goroutines can fork beside
//     its write.
//
// A file a command such as cp writes is open in that command's process, not in the test's, so no
// fork of the test copies its descriptor, and the check has nothing to name there.
func Unguarded(root string) ([]string, error) {
	module, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, fmt.Errorf("read no module at %s: %w", root, err)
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
		relative, err := filepath.Rel(root, dir)
		if err != nil {
			return nil, err
		}
		importPath := module
		if relative != "." {
			importPath += "/" + filepath.ToSlash(relative)
		}
		found, err := unguardedInPackage(root, importPath == writerPackage, paths)
		if err != nil {
			return nil, err
		}
		offences = append(offences, found...)
	}
	slices.Sort(offences)
	return offences, nil
}

const writerPackage = "github.com/sjawhar/envoy/programfile"

func modulePath(path string) (string, error) {
	body, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("it holds no go.mod, so it is not the root of the module whose writes the check reads: %w", err)
	case err != nil:
		return "", fmt.Errorf("its go.mod could not be read: %w", err)
	}
	for line := range strings.Lines(string(body)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			spelled, _, _ := strings.Cut(rest, "//")
			if module, err := strconv.Unquote(strings.TrimSpace(spelled)); err == nil {
				return module, nil
			}
			return strings.TrimSpace(spelled), nil
		}
	}
	return "", fmt.Errorf("its go.mod declares no module (it has no module line), so it is not the root of a module whose writes the check reads: %s", path)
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
