package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A listing is a call that lists the directory a test runs in:
//   - os.ReadDir or ioutil.ReadDir of it, filepath.Walk or filepath.WalkDir of it, fs.WalkDir or
//     fs.ReadDir of it in an os.DirFS of it;
//   - ReadDir, Readdir or Readdirnames of the *os.File that os.Open or os.OpenFile of it returned;
//   - filepath.Glob there, or fs.Glob in an os.DirFS of it, of a pattern that, as filepath.Match
//     reads it, names one of leftOut (the files of the package a Go test's data leaves out);
//   - a call of a function of the same Go package with it at a root parameter: one that, given
//     ".", makes the function's body list the directory where it would not otherwise
//     (rootParameters), through any depth of such helpers.
//
// The directory is a string constant "." or "./": a literal, a name the file binds to one and
// never writes again (a constant, a variable, a :=, the first result of a call), a constant of
// another file of its Go package, os.Getwd's first result, or filepath.Join, filepath.Abs or
// filepath.Clean of such values.
//
// Not seen: a helper of another package (testparallel.Require, startwalk.Walk) or one that is a
// method or a function value, a variable of another file of the package, os.OpenRoot,
// parser.ParseDir, build.ImportDir, packages.Load, a root computed when the test runs from anything
// else, a listing in a library that tests of another package import, or a read in a test that runs
// in the checkout (tools/internal/testcheckout). This list and the one in
// docs/testing/running-tests-with-bazel.md are the only two places it is written; change both
// together.

// sourceListings is the line of each listing in the Go source, read as a package of its own with
// packageConstants, the constants of its package's other files.
func sourceListings(name string, source []byte, leftOut []string, packageConstants map[string][]string) ([]int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, 0)
	if err != nil {
		return nil, err
	}
	return packageListings(fset, []*ast.File{file}, leftOut, packageConstants)[file], nil
}

// packageListings is the line of each listing in each file of one Go package, whose constants
// across its files are constants (each name with every value a file gives it).
func packageListings(fset *token.FileSet, files []*ast.File, leftOut []string, constants map[string][]string) map[*ast.File][]int {
	facts := make(map[*ast.File]fileFacts, len(files))
	for _, file := range files {
		facts[file] = fileFacts{imports: imports(file), written: written(file)}
	}
	roots := rootParameters(files, facts, leftOut, constants)
	out := make(map[*ast.File][]int, len(files))
	for _, file := range files {
		c := checker{fileFacts: facts[file], constants: constants, roots: roots}
		lines := map[int]bool{}
		for pos := range c.listingCalls(file, leftOut) {
			lines[fset.Position(pos).Line] = true
		}
		sorted := make([]int, 0, len(lines))
		for line := range lines {
			sorted = append(sorted, line)
		}
		slices.Sort(sorted)
		out[file] = sorted
	}
	return out
}

// rootParameters is, for each function of the package by name, the index of each parameter that,
// given ".", makes the function's body list the directory at a call where it would not list it
// otherwise. It runs to a fixed point, so a function that hands such a parameter on to another
// helper counts too.
func rootParameters(files []*ast.File, facts map[*ast.File]fileFacts, leftOut []string, constants map[string][]string) map[string]map[int]bool {
	roots := map[string]map[int]bool{}
	for changed := true; changed; {
		changed = false
		for _, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || fn.Body == nil {
					continue
				}
				var without map[token.Pos]bool
				for i, param := range parameters(fn) {
					if param == nil || param.Obj == nil || roots[fn.Name.Name][i] {
						continue
					}
					if without == nil {
						without = checker{fileFacts: facts[file], constants: constants, roots: roots}.listingCalls(fn.Body, leftOut)
					}
					with := checker{fileFacts: facts[file], constants: constants, roots: roots, assumed: param.Obj}.listingCalls(fn.Body, leftOut)
					for pos := range with {
						if !without[pos] {
							if roots[fn.Name.Name] == nil {
								roots[fn.Name.Name] = map[int]bool{}
							}
							roots[fn.Name.Name][i] = true
							changed = true
							break
						}
					}
				}
			}
		}
	}
	return roots
}

// parameters is each parameter of the function by its index, nil for one with no name.
func parameters(fn *ast.FuncDecl) []*ast.Ident {
	var out []*ast.Ident
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			out = append(out, nil)
		}
		out = append(out, field.Names...)
	}
	return out
}

// fileConstants is the Go package the source is of, and each package-level string constant it
// declares, by name, for the other files of that package.
func fileConstants(name string, source []byte) (string, map[string]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return "", nil, err
	}
	return file.Name.Name, constantsOf(file), nil
}

// constantsOf is each package-level string constant the file declares, by name.
func constantsOf(file *ast.File) map[string]string {
	c := checker{fileFacts: fileFacts{imports: imports(file), written: written(file)}}
	out := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if i < len(value.Values) {
					if values := c.strs(value.Values[i], 0); len(values) == 1 {
						out[ident.Name] = values[0]
					}
				}
			}
		}
	}
	return out
}

// imports is the import path of each name the file imports a package as.
func imports(file *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != "_" && name != "." {
			out[name] = importPath
		}
	}
	return out
}

// written is each object of the file that a statement writes after its declaration: the left side
// of an assignment, a := that declares it again in a list, or an operand of &, through which a
// write is not seen.
func written(file *ast.File) map[*ast.Object]bool {
	out := map[*ast.Object]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if id, ok := ast.Unparen(lhs).(*ast.Ident); ok && id.Obj != nil && (x.Tok != token.DEFINE || id.Obj.Decl != x) {
					out[id.Obj] = true
				}
			}
		case *ast.UnaryExpr:
			if id, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && id.Obj != nil {
				out[id.Obj] = true
			}
		}
		return true
	})
	return out
}

// fileFacts is what a checker reads of its file once: the names of its imports and the objects it
// writes again.
type fileFacts struct {
	imports map[string]string
	written map[*ast.Object]bool
}

type checker struct {
	fileFacts
	constants map[string][]string
	roots     map[string]map[int]bool
	// assumed is a parameter taken to be "." (rootParameters), or nil.
	assumed *ast.Object
}

// listingCalls is the position of each listing under n.
func (c checker) listingCalls(n ast.Node, leftOut []string) map[token.Pos]bool {
	out := map[token.Pos]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && c.lists(call, leftOut) {
			out[call.Pos()] = true
		}
		return true
	})
	return out
}

// lists says whether the call lists the directory the test runs in.
func (c checker) lists(call *ast.CallExpr, leftOut []string) bool {
	pkg, fn := c.callee(call)
	args := call.Args
	switch {
	case (pkg == "os" || pkg == "io/ioutil") && fn == "ReadDir" && len(args) == 1,
		pkg == "path/filepath" && (fn == "Walk" || fn == "WalkDir") && len(args) == 2:
		return c.here(args[0])
	case pkg == "io/fs" && (fn == "WalkDir" || fn == "ReadDir") && len(args) >= 2:
		return c.hereFS(args[0], 0) && c.here(args[1])
	case pkg == "path/filepath" && fn == "Glob" && len(args) == 1:
		return c.globNames(args[0], leftOut)
	case pkg == "io/fs" && fn == "Glob" && len(args) == 2:
		return c.hereFS(args[0], 0) && c.globNames(args[1], leftOut)
	case pkg != "":
		return false
	}
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		// A function of the package: declared in this file (a Fun object) or in another of its
		// files (no object). A local of the same name is another value.
		if fun.Obj != nil && fun.Obj.Kind != ast.Fun {
			return false
		}
		for i := range c.roots[fun.Name] {
			if i < len(args) && c.here(args[i]) {
				return true
			}
		}
	case *ast.SelectorExpr:
		switch fun.Sel.Name {
		case "ReadDir", "Readdir", "Readdirnames":
			x, ok := ast.Unparen(fun.X).(*ast.Ident)
			if !ok || x.Obj == nil {
				return false
			}
			opened, ok := ast.Unparen(c.boundValue(x)).(*ast.CallExpr)
			if !ok {
				return false
			}
			pkg, fn := c.callee(opened)
			return pkg == "os" && (fn == "Open" || fn == "OpenFile") && len(opened.Args) >= 1 && c.here(opened.Args[0])
		}
	}
	return false
}

// callee is the import path and the name of a call of an imported package's function.
func (c checker) callee(call *ast.CallExpr) (string, string) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	x, ok := sel.X.(*ast.Ident)
	// A name the file declares (x.Obj set) is no package, even one spelled os.
	if !ok || x.Obj != nil {
		return "", ""
	}
	return c.imports[x.Name], sel.Sel.Name
}

// here says whether e can be "." or "./", the directory the test runs in.
func (c checker) here(e ast.Expr) bool {
	return slices.ContainsFunc(c.strs(e, 0), func(s string) bool { return s == "." || s == "./" })
}

// hereFS says whether e is an os.DirFS of the directory the test runs in, or a name bound to one.
func (c checker) hereFS(e ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		pkg, fn := c.callee(x)
		return pkg == "os" && fn == "DirFS" && len(x.Args) == 1 && c.here(x.Args[0])
	case *ast.Ident:
		if value := c.boundValue(x); value != nil {
			return c.hereFS(value, depth+1)
		}
	}
	return false
}

// globNames says whether a glob of the pattern e in the test's directory names one of leftOut.
func (c checker) globNames(e ast.Expr, leftOut []string) bool {
	for _, pattern := range c.strs(e, 0) {
		pattern = strings.TrimPrefix(pattern, "./")
		if strings.Contains(pattern, "/") {
			continue
		}
		for _, name := range leftOut {
			if matched, err := filepath.Match(pattern, name); err == nil && matched {
				return true
			}
		}
	}
	return false
}

// strs is each value a string expression can have: a literal, a concatenation, a name bound to
// one, a constant of another file of the package with each value a file of it gives the name,
// os.Getwd (the directory the test runs in, "."), or filepath.Join, filepath.Abs or
// filepath.Clean of such values. It is empty where e is none of these.
func (c checker) strs(e ast.Expr, depth int) []string {
	if depth > 8 {
		return nil
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if s, err := strconv.Unquote(x.Value); err == nil {
				return []string{s}
			}
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return c.combine([]ast.Expr{x.X, x.Y}, depth, func(parts []string) string { return parts[0] + parts[1] })
		}
	case *ast.Ident:
		if x.Obj == nil {
			return c.constants[x.Name]
		}
		if x.Obj == c.assumed && !c.written[x.Obj] {
			return []string{"."}
		}
		if value := c.boundValue(x); value != nil {
			return c.strs(value, depth+1)
		}
	case *ast.CallExpr:
		pkg, fn := c.callee(x)
		switch {
		case pkg == "os" && fn == "Getwd" && len(x.Args) == 0:
			return []string{"."}
		case pkg == "path/filepath" && (fn == "Abs" || fn == "Clean") && len(x.Args) == 1:
			return c.combine(x.Args, depth, func(parts []string) string { return filepath.Clean(parts[0]) })
		case pkg == "path/filepath" && fn == "Join" && len(x.Args) > 0 && x.Ellipsis == token.NoPos:
			return c.combine(x.Args, depth, func(parts []string) string { return filepath.Join(parts...) })
		}
	}
	return nil
}

// combine is join of each choice of a value of each expression, or none where one has no value; at
// most 64 choices, past which it gives none.
func (c checker) combine(exprs []ast.Expr, depth int, join func([]string) string) []string {
	choices := [][]string{{}}
	for _, e := range exprs {
		values := c.strs(e, depth+1)
		if len(values) == 0 || len(choices)*len(values) > 64 {
			return nil
		}
		var next [][]string
		for _, choice := range choices {
			for _, value := range values {
				next = append(next, append(slices.Clone(choice), value))
			}
		}
		choices = next
	}
	out := make([]string, 0, len(choices))
	for _, choice := range choices {
		if s := join(choice); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// boundValue is the one value the declaration of the name binds it to, where nothing writes it
// again: a constant or variable declared with a value, a := of one value, or the first result of
// the one call a declaration of several names binds. A parameter, a range variable, a later result
// of a call or a name written again has none.
func (c checker) boundValue(x *ast.Ident) ast.Expr {
	if x.Obj == nil || c.written[x.Obj] {
		return nil
	}
	var names []*ast.Ident
	var values []ast.Expr
	switch decl := x.Obj.Decl.(type) {
	case *ast.ValueSpec:
		names, values = decl.Names, decl.Values
	case *ast.AssignStmt:
		if decl.Tok != token.DEFINE {
			return nil
		}
		for _, lhs := range decl.Lhs {
			id, _ := lhs.(*ast.Ident)
			names = append(names, id)
		}
		values = decl.Rhs
	default:
		return nil
	}
	for i, name := range names {
		if name == nil || name.Name != x.Name {
			continue
		}
		switch {
		case len(values) == len(names):
			return values[i]
		case i == 0 && len(values) == 1:
			return values[0]
		}
	}
	return nil
}
