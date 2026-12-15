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

// sourceListings is the line of each call in the Go source that lists the directory its test runs
// in: os.ReadDir, ioutil.ReadDir, filepath.Walk or filepath.WalkDir of "." or "./", fs.WalkDir or
// fs.ReadDir of it in an os.DirFS of it, or filepath.Glob there, or fs.Glob in an os.DirFS of it,
// of a pattern that, as filepath.Match reads it, names one of leftOut (the files of the package a
// Go test's data leaves out). A root or a pattern is a string constant: a literal, a name the file
// binds to one and never writes again (a constant, a variable, a :=), or a constant of another
// file of its Go package (packageConstants, each name with every value a file gives it, so a
// variant of another build constraint counts too). A root computed when the test runs is not seen.
func sourceListings(name string, source []byte, leftOut []string, packageConstants map[string][]string) ([]int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, 0)
	if err != nil {
		return nil, err
	}
	c := checker{imports: imports(file), constants: packageConstants, written: written(file)}
	lines := map[int]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok && c.lists(call, leftOut) {
			lines[fset.Position(call.Pos()).Line] = true
		}
		return true
	})
	out := make([]int, 0, len(lines))
	for line := range lines {
		out = append(out, line)
	}
	slices.Sort(out)
	return out, nil
}

// fileConstants is the Go package the source is of, and each package-level string constant it
// declares, by name, for the other files of that package.
func fileConstants(name string, source []byte) (string, map[string]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return "", nil, err
	}
	c := checker{written: written(file)}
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
	return file.Name.Name, out, nil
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

type checker struct {
	imports   map[string]string
	constants map[string][]string
	written   map[*ast.Object]bool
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

// strs is each value a string constant expression can have: a literal, a concatenation of them,
// a name bound to one, or a constant of another file of the package, with each value a file of it
// gives the name. It is empty where e is not such an expression.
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
			var out []string
			for _, a := range c.strs(x.X, depth+1) {
				for _, b := range c.strs(x.Y, depth+1) {
					out = append(out, a+b)
				}
			}
			return out
		}
	case *ast.Ident:
		if x.Obj == nil {
			return c.constants[x.Name]
		}
		if value := c.boundValue(x); value != nil {
			return c.strs(value, depth+1)
		}
	}
	return nil
}

// boundValue is the one value the declaration of the name binds it to, where nothing writes it
// again: a constant or variable declared with a value, or a := of one value. A parameter, a range
// variable, a name of a declaration of several values from one call, or a name written again has
// none.
func (c checker) boundValue(x *ast.Ident) ast.Expr {
	if x.Obj == nil || c.written[x.Obj] {
		return nil
	}
	switch decl := x.Obj.Decl.(type) {
	case *ast.ValueSpec:
		for i, name := range decl.Names {
			if name.Name == x.Name && i < len(decl.Values) {
				return decl.Values[i]
			}
		}
	case *ast.AssignStmt:
		if decl.Tok == token.DEFINE && len(decl.Lhs) == len(decl.Rhs) {
			for i, lhs := range decl.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == x.Name {
					return decl.Rhs[i]
				}
			}
		}
	}
	return nil
}
