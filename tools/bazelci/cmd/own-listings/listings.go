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
// declares as one (a constant, a variable or a := of one value), or one of the package's other
// constants (packageConstants); a root computed when the test runs is not seen.
func sourceListings(name string, source []byte, leftOut []string, packageConstants map[string]string) ([]int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, 0)
	if err != nil {
		return nil, err
	}
	c := checker{imports: imports(file), constants: packageConstants}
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

// fileConstants is each package-level string constant or variable of one value that the Go source
// declares, by name, for the other files of its package.
func fileConstants(name string, source []byte) (map[string]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return nil, err
	}
	c := checker{}
	out := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if i < len(value.Values) {
					if s, ok := c.str(value.Values[i], 0); ok {
						out[ident.Name] = s
					}
				}
			}
		}
	}
	return out, nil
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

type checker struct {
	imports   map[string]string
	constants map[string]string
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

func (c checker) here(e ast.Expr) bool {
	s, ok := c.str(e, 0)
	return ok && (s == "." || s == "./")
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
	pattern, ok := c.str(e, 0)
	if !ok {
		return false
	}
	pattern = strings.TrimPrefix(pattern, "./")
	if strings.Contains(pattern, "/") {
		return false
	}
	for _, name := range leftOut {
		if matched, err := filepath.Match(pattern, name); err == nil && matched {
			return true
		}
	}
	return false
}

// str is the value of a string constant expression: a literal, a concatenation of them, or a name
// bound to one.
func (c checker) str(e ast.Expr, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, ok1 := c.str(x.X, depth+1)
			b, ok2 := c.str(x.Y, depth+1)
			return a + b, ok1 && ok2
		}
	case *ast.Ident:
		if x.Obj == nil {
			s, ok := c.constants[x.Name]
			return s, ok
		}
		if value := c.boundValue(x); value != nil {
			return c.str(value, depth+1)
		}
	}
	return "", false
}

// boundValue is the one value the declaration of the name binds it to: a constant or variable
// declared with a value, or a := of one value. A parameter, a range variable or a name of a
// declaration of several values from one call has none.
func (c checker) boundValue(x *ast.Ident) ast.Expr {
	if x.Obj == nil {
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
