// Command go-tests is scripts/red-at-base/census.py's reader of Go files at one revision of a git
// checkout. It reads the paths on stdin, one a line, takes each file's text at the revision from
// git cat-file, and writes JSON to stdout:
//
//	go-tests tests <revision>
//	    each test function: a top-level func TestXxx(t *testing.T), with its file, line, the build
//	    tags it needs (none, e2e, or unbuilt where no tag set of a linux/amd64 build holds it) and
//	    a hash of its body's tokens, so that a change of comments or blank lines leaves it alike;
//	    and each other function or method of the file, a helper, with its receiver's type; each
//	    with the names its body uses (refs);
//	go-tests decls <revision> <name>...
//	    each declaration of one of the names: a top-level func, type, var or const; a method,
//	    with the type it is declared on; a field of a struct type, or a method of an interface
//	    type, with that type; each with its file, directory and package clause;
//	go-tests files <revision>
//	    each file's package clause and build, and each of its top-level declarations:
//	    the names it declares (for a method, none, and its receiver's type and its name), its first
//	    and last line, and a hash of its tokens;
//	go-tests calls|uses <root> <tags>
//	    with paths on stdin the package directories under root, a checkout, type-checked with the
//	    tags given after go list -export compiles what they import: calls, each function and method
//	    of their test files with those of their test files it calls or names; uses, for each of
//	    their files, the file and line of each package-level name, method or field it uses that
//	    another file declares.
//
// The census builds it from a copy of this module in a directory of its own.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type test struct {
	File  string   `json:"file"`
	Name  string   `json:"name"`
	Kind  string   `json:"kind"`
	Recv  string   `json:"recv"`
	Line  int      `json:"line"`
	Build string   `json:"build"`
	Hash  string   `json:"hash"`
	Refs  []string `json:"refs"`
}

type decl struct {
	File    string `json:"file"`
	Dir     string `json:"dir"`
	Package string `json:"package"`
	Name    string `json:"name"`
	Type    string `json:"type"`
}

type fileDecls struct {
	File    string     `json:"file"`
	Package string     `json:"package"`
	Build   string     `json:"build"`
	Decls   []declUses `json:"decls"`
}

type declUses struct {
	Names  []string `json:"names"`
	Recv   string   `json:"recv,omitempty"`
	Method string   `json:"method,omitempty"`
	First  int      `json:"first"`
	Last   int      `json:"last"`
	Hash   string   `json:"hash"`
}

// knownOS and knownArch are the GOOS and GOARCH values a file name's suffix can name.
var (
	knownOS = map[string]bool{
		"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true,
		"hurd": true, "illumos": true, "ios": true, "js": true, "linux": true, "nacl": true,
		"netbsd": true, "openbsd": true, "plan9": true, "solaris": true, "wasip1": true,
		"windows": true, "zos": true,
	}
	knownArch = map[string]bool{
		"386": true, "amd64": true, "arm": true, "arm64": true, "loong64": true, "mips": true,
		"mips64": true, "mips64le": true, "mipsle": true, "ppc64": true, "ppc64le": true,
		"riscv64": true, "s390x": true, "wasm": true,
	}
)

// satisfied reports whether a build tag holds for a linux/amd64 gc build, with e2e as given.
func satisfied(tag string, e2e bool) bool {
	switch tag {
	case "linux", "amd64", "unix", "gc", "cgo":
		return true
	case "e2e":
		return e2e
	}
	return strings.HasPrefix(tag, "go1.")
}

// build is "none" when a linux/amd64 build holds the file with no tag, "e2e" when it holds it
// only with the tag e2e, and "unbuilt" otherwise.
func build(name string, f *ast.File) string {
	stem := strings.TrimSuffix(strings.TrimSuffix(path.Base(name), ".go"), "_test")
	parts := strings.Split(stem, "_")
	if n := len(parts); n > 1 {
		last := parts[n-1]
		if knownArch[last] && last != "amd64" {
			return "unbuilt"
		}
		if knownArch[last] && n > 2 && knownOS[parts[n-2]] && parts[n-2] != "linux" {
			return "unbuilt"
		}
		if knownOS[last] && last != "linux" {
			return "unbuilt"
		}
	}
	var expr constraint.Expr
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) {
				parsed, err := constraint.Parse(c.Text)
				if err != nil {
					return "unbuilt"
				}
				expr = parsed
			}
		}
	}
	if expr == nil {
		return "none"
	}
	if expr.Eval(func(tag string) bool { return satisfied(tag, false) }) {
		return "none"
	}
	if expr.Eval(func(tag string) bool { return satisfied(tag, true) }) {
		return "e2e"
	}
	return "unbuilt"
}

// isTestName is the go command's rule: Test, then nothing or a character that is not lower case.
func isTestName(name string) bool {
	if !strings.HasPrefix(name, "Test") || name == "TestMain" {
		return false
	}
	if len(name) == 4 {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[4:])
	return !unicode.IsLower(r)
}

// takesT reports whether the function's one parameter is a *testing.T.
func takesT(fn *ast.FuncDecl, testing string) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 || fn.Type.Results != nil || fn.Type.TypeParams != nil {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == testing
}

// testingName is the name the file imports "testing" as, or "" where it does not.
func testingName(f *ast.File) string {
	for _, spec := range f.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err != nil || p != "testing" {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return "testing"
	}
	return ""
}

// bodyHash hashes the tokens of src between two offsets, comments and layout left out.
func bodyHash(src []byte, from, to int) string {
	body := src[from:to]
	fset := token.NewFileSet()
	file := fset.AddFile("", -1, len(body))
	var s scanner.Scanner
	s.Init(file, body, nil, 0)
	h := sha256.New()
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			lit = ""
		}
		fmt.Fprintf(h, "%d %s\n", tok, lit)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// importPaths is each import of the file by the name its code knows it by. A blank or dot import
// names nothing the file's code reads through a selector.
func importPaths(f *ast.File) map[string]string {
	paths := map[string]string{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name != nil {
			if spec.Name.Name != "_" && spec.Name.Name != "." {
				paths[spec.Name.Name] = p
			}
			continue
		}
		parts := strings.Split(p, "/")
		last := parts[len(parts)-1]
		if len(parts) > 1 && len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == "" {
			last = parts[len(parts)-2]
		}
		paths[strings.SplitN(last, ".", 2)[0]] = p
	}
	return paths
}

// files reads one file's package clause, build, imports and top-level declarations.
func files(name string, src []byte) (fileDecls, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return fileDecls{}, err
	}
	out := fileDecls{File: name, Package: f.Name.Name, Build: build(name, f), Decls: []declUses{}}
	add := func(names []string, recv, method string, node ast.Node) {
		out.Decls = append(out.Decls, declUses{
			Names:  names,
			Recv:   recv,
			Method: method,
			First:  fset.Position(node.Pos()).Line,
			Last:   fset.Position(node.End()).Line,
			Hash:   bodyHash(src, fset.Position(node.Pos()).Offset, fset.Position(node.End()).Offset),
		})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				add([]string{d.Name.Name}, "", "", d)
			} else {
				recv := ""
				if len(d.Recv.List) == 1 {
					recv = receiver(d.Recv.List[0].Type)
				}
				add([]string{}, recv, d.Name.Name, d)
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add([]string{spec.Name.Name}, "", "", spec)
				case *ast.ValueSpec:
					names := make([]string, 0, len(spec.Names))
					for _, id := range spec.Names {
						names = append(names, id.Name)
					}
					add(names, "", "", spec)
				}
			}
		}
	}
	return out, nil
}

// refs is each name a function's body uses that may be a function or method of its own package:
// "f:<name>" for a name no declaration inside a function binds (a call, or a function passed as a
// value), and "m:<name>" for a method called on a value that is no imported package. A field read
// and a local variable that shares a helper's name are neither.
func refs(body ast.Node, imports map[string]string, file *ast.Scope) []string {
	seen := map[string]bool{}
	local := func(id *ast.Ident) bool {
		return id.Obj != nil && file.Lookup(id.Name) != id.Obj
	}
	var walk func(ast.Node) bool
	walk = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); !ok || imports[id.Name] == "" || local(id) {
					seen["m:"+sel.Sel.Name] = true
				}
			}
		case *ast.SelectorExpr:
			ast.Inspect(n.X, walk)
			return false
		case *ast.Ident:
			if !local(n) {
				seen["f:"+n.Name] = true
			}
		}
		return true
	}
	ast.Inspect(body, walk)
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// tests is each test function of the file, and each other function or method it declares (a
// helper), with the names its body uses.
func tests(name string, src []byte) ([]test, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	how := build(name, f)
	testing := testingName(f)
	imports := importPaths(f)
	var out []test
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		kind, recv := "helper", ""
		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			recv = receiver(fn.Recv.List[0].Type)
		} else if fn.Recv == nil && isTestName(fn.Name.Name) && testing != "" && takesT(fn, testing) {
			kind = "test"
		}
		out = append(out, test{
			File:  name,
			Name:  fn.Name.Name,
			Kind:  kind,
			Recv:  recv,
			Line:  fset.Position(fn.Pos()).Line,
			Build: how,
			Hash:  bodyHash(src, fset.Position(fn.Body.Pos()).Offset, fset.Position(fn.Body.End()).Offset),
			Refs:  refs(fn.Body, imports, f.Scope),
		})
	}
	return out, nil
}

// receiver is the name of the type a method is declared on, its pointer and type parameters
// left out.
func receiver(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

func decls(name string, src []byte, want map[string]bool) ([]decl, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []decl
	add := func(declared, onType string) {
		if want[declared] {
			out = append(out, decl{File: name, Dir: path.Dir(name), Package: f.Name.Name, Name: declared, Type: onType})
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				add(d.Name.Name, "")
			} else if len(d.Recv.List) == 1 {
				add(d.Name.Name, receiver(d.Recv.List[0].Type))
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						add(id.Name, "")
					}
				case *ast.TypeSpec:
					add(spec.Name.Name, "")
					members(spec.Name.Name, spec.Type, add)
				}
			}
		}
	}
	return out, nil
}

// members adds each field of a struct type, an embedded one by its type's name, and each method
// of an interface type.
func members(typeName string, expr ast.Expr, add func(string, string)) {
	var fields *ast.FieldList
	switch t := expr.(type) {
	case *ast.StructType:
		fields = t.Fields
	case *ast.InterfaceType:
		fields = t.Methods
	default:
		return
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			if embedded := receiver(field.Type); embedded != "" {
				add(embedded, typeName)
			} else if sel, ok := field.Type.(*ast.SelectorExpr); ok {
				add(sel.Sel.Name, typeName)
			} else if star, ok := field.Type.(*ast.StarExpr); ok {
				if sel, ok := star.X.(*ast.SelectorExpr); ok {
					add(sel.Sel.Name, typeName)
				}
			}
			continue
		}
		for _, id := range field.Names {
			add(id.Name, typeName)
		}
	}
}

// blobs reads each path's text at the revision through one git cat-file --batch.
func blobs(revision string, paths []string, each func(string, []byte) error) error {
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		w := bufio.NewWriter(in)
		for _, p := range paths {
			fmt.Fprintf(w, "%s:%s\n", revision, p)
		}
		w.Flush()
		in.Close()
	}()
	r := bufio.NewReader(out)
	for _, p := range paths {
		header, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("git cat-file stopped before %s: %w", p, err)
		}
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			return fmt.Errorf("%s:%s is missing", revision, p)
		}
		if len(fields) != 3 || fields[1] != "blob" {
			return fmt.Errorf("%s:%s is no file: %s", revision, p, strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return fmt.Errorf("git cat-file header %q: %w", strings.TrimSpace(header), err)
		}
		data := make([]byte, size+1)
		if _, err := io.ReadFull(r, data); err != nil {
			return fmt.Errorf("reading %s:%s: %w", revision, p, err)
		}
		if err := each(p, data[:size]); err != nil {
			return err
		}
	}
	return cmd.Wait()
}

// listed is what go list says of one package: Error is why it could not load or build, and
// DepsErrors why a package it imports could not.
type listed struct {
	ImportPath, Dir, Export, Name, ForTest       string
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
	Error                                        *struct{ Err string }
	DepsErrors                                   []*struct{ Err string }
}

// callee is a function or method of a package's test files.
type callee struct {
	File string `json:"file"`
	Recv string `json:"recv"`
	Name string `json:"name"`
}

type caller struct {
	callee
	Calls []callee `json:"calls"`
}

// unit is one package of a directory, type-checked: its own files with its internal tests, or its
// external tests. tests holds the absolute path of each of the unit's test files.
type unit struct {
	root  string
	fset  *token.FileSet
	files []*ast.File
	tests map[string]bool
	info  *types.Info
}

// rel is a position's file relative to root, or, for a file outside it (go list -trimpath writes
// an imported package's files by import path), the file as the position names it.
func (u unit) rel(pos token.Position) string {
	if rel, err := filepath.Rel(u.root, pos.Filename); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(pos.Filename)
}

// typecheck type-checks each package directory under root (paths relative to root), a build with
// the tags given, and calls each on each unit: the package's files with its internal tests, and
// its external tests. go list -export -trimpath, in the module that holds the directory, compiles
// the packages it imports, and the type-check reads their export data.
func typecheck(root, tags string, dirs []string, each func(unit) error) error {
	byModule := map[string][]string{}
	for _, dir := range dirs {
		module := filepath.Join(root, dir)
		for {
			if _, err := os.Stat(filepath.Join(module, "go.mod")); err == nil {
				break
			}
			if module == root || module == filepath.Dir(module) {
				return fmt.Errorf("%s is in no Go module under %s", dir, root)
			}
			module = filepath.Dir(module)
		}
		rel, err := filepath.Rel(module, filepath.Join(root, dir))
		if err != nil {
			return err
		}
		byModule[module] = append(byModule[module], "./"+filepath.ToSlash(rel))
	}
	for module, patterns := range byModule {
		args := append([]string{"list", "-e", "-test", "-deps", "-export", "-trimpath", "-tags=" + tags,
			"-json=ImportPath,Dir,Export,Name,ForTest,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Error,DepsErrors"}, patterns...)
		cmd := exec.Command("go", args...)
		cmd.Dir = module
		cmd.Stderr = os.Stderr
		text, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("go list in %s: %w", module, err)
		}
		export := map[string]string{}
		var packages []listed
		for dec := json.NewDecoder(bytes.NewReader(text)); ; {
			var p listed
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return err
			}
			export[p.ImportPath] = p.Export
			packages = append(packages, p)
		}
		for _, p := range packages {
			// Only a package as its directory holds it: not a variant built for a test, and not
			// the test's generated main package.
			if p.ForTest != "" || strings.Contains(p.ImportPath, " ") || len(p.CgoFiles) > 0 ||
				(p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test")) {
				continue
			}
			rel, err := filepath.Rel(root, p.Dir)
			if err != nil || !contains(dirs, filepath.ToSlash(rel)) {
				continue
			}
			if p.Error != nil {
				return fmt.Errorf("go list in %s could not load %s: %s", module, p.ImportPath, p.Error.Err)
			}
			if len(p.DepsErrors) > 0 {
				return fmt.Errorf("go list in %s could not load what %s imports: %s", module, p.ImportPath, p.DepsErrors[0].Err)
			}
			u, err := check(root, p, p.GoFiles, p.TestGoFiles, export, "")
			if err != nil {
				return err
			}
			if err := each(u); err != nil {
				return err
			}
			if len(p.XTestGoFiles) > 0 {
				u, err := check(root, p, nil, p.XTestGoFiles, export, " ["+p.ImportPath+".test]")
				if err != nil {
					return err
				}
				if err := each(u); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// check type-checks the files plain and tests of p's directory as one package, its imports read
// from the export data go list wrote (a package's variant for p's tests, suffix, where it has one).
func check(root string, p listed, plain, tests []string, export map[string]string, suffix string) (unit, error) {
	u := unit{root: root, fset: token.NewFileSet(), tests: map[string]bool{},
		info: &types.Info{Uses: map[*ast.Ident]types.Object{}}}
	for _, name := range append(append([]string{}, plain...), tests...) {
		f, err := parser.ParseFile(u.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return unit{}, err
		}
		u.files = append(u.files, f)
	}
	for _, name := range tests {
		u.tests[filepath.Join(p.Dir, name)] = true
	}
	lookup := func(path string) (io.ReadCloser, error) {
		file := export[path+suffix]
		if file == "" {
			file = export[path]
		}
		if file == "" {
			return nil, fmt.Errorf("go list wrote no export data of %s", path)
		}
		return os.Open(file)
	}
	var first error
	conf := types.Config{Importer: importer.ForCompiler(u.fset, "gc", lookup), Error: func(err error) {
		if first == nil {
			first = err
		}
	}}
	if _, err := conf.Check(p.ImportPath, u.fset, u.files, u.info); err != nil && first != nil {
		return unit{}, fmt.Errorf("type-checking %s: %w", p.ImportPath, first)
	}
	return u, nil
}

// calls is each function and method of the units' test files with the functions and methods of
// those files that it calls or names.
func calls(root, tags string, dirs []string) ([]caller, error) {
	out := []caller{}
	err := typecheck(root, tags, dirs, func(u unit) error {
		key := func(fn *types.Func) (callee, bool) {
			fn = fn.Origin()
			pos := u.fset.Position(fn.Pos())
			if !u.tests[pos.Filename] {
				return callee{}, false
			}
			recv := ""
			if r := fn.Type().(*types.Signature).Recv(); r != nil {
				t := r.Type()
				if ptr, ok := t.(*types.Pointer); ok {
					t = ptr.Elem()
				}
				if named, ok := t.(*types.Named); ok {
					recv = named.Obj().Name()
				}
			}
			return callee{File: u.rel(pos), Recv: recv, Name: fn.Name()}, true
		}
		for _, f := range u.files {
			if !u.tests[u.fset.Position(f.Pos()).Filename] {
				continue
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				recv := ""
				if fd.Recv != nil && len(fd.Recv.List) == 1 {
					recv = receiver(fd.Recv.List[0].Type)
				}
				seen := map[callee]bool{}
				c := caller{callee: callee{File: u.rel(u.fset.Position(f.Pos())), Recv: recv, Name: fd.Name.Name}, Calls: []callee{}}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					fn, ok := u.info.Uses[id].(*types.Func)
					if !ok {
						return true
					}
					if k, ok := key(fn); ok && !seen[k] {
						seen[k] = true
						c.Calls = append(c.Calls, k)
					}
					return true
				})
				out = append(out, c)
			}
		}
		return nil
	})
	return out, err
}

type use struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

type fileUses struct {
	File string `json:"file"`
	Uses []use  `json:"uses"`
}

// typedUses is, for each file of the units, where each package-level name, method or field it
// uses is declared in another file: that file (relative to root, or as go list -trimpath names an
// imported package's file) and line.
func typedUses(root, tags string, dirs []string) ([]fileUses, error) {
	out := []fileUses{}
	err := typecheck(root, tags, dirs, func(u unit) error {
		for _, f := range u.files {
			self := u.fset.Position(f.Pos()).Filename
			seen := map[use]bool{}
			fu := fileUses{File: u.rel(u.fset.Position(f.Pos())), Uses: []use{}}
			ast.Inspect(f, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj := u.info.Uses[id]
				if obj == nil || obj.Pkg() == nil || !obj.Pos().IsValid() {
					return true
				}
				if _, ok := obj.(*types.PkgName); ok {
					return true
				}
				if parent := obj.Parent(); parent != nil && parent != obj.Pkg().Scope() {
					return true
				}
				if fn, ok := obj.(*types.Func); ok {
					obj = fn.Origin()
				}
				pos := u.fset.Position(obj.Pos())
				if pos.Filename == self {
					return true
				}
				k := use{File: u.rel(pos), Line: pos.Line}
				if !seen[k] {
					seen[k] = true
					fu.Uses = append(fu.Uses, k)
				}
				return true
			})
			out = append(out, fu)
		}
		return nil
	})
	return out, err
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	known := map[string]bool{"tests": true, "decls": true, "files": true, "calls": true, "uses": true}
	typed := args[0] == "calls" || args[0] == "uses"
	if len(args) < 2 || !known[args[0]] || (args[0] == "decls" && len(args) < 3) || (typed && len(args) != 3) {
		return fmt.Errorf("usage: go-tests tests|files <revision> | go-tests decls <revision> <name>... | " +
			"go-tests calls|uses <root> <tags> (paths on stdin)")
	}
	var paths []string
	lines := bufio.NewScanner(stdin)
	for lines.Scan() {
		if p := strings.TrimSpace(lines.Text()); p != "" {
			paths = append(paths, p)
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	var result any
	switch args[0] {
	case "tests":
		found := []test{}
		err := blobs(args[1], paths, func(p string, src []byte) error {
			t, err := tests(p, src)
			if err != nil {
				return fmt.Errorf("%s at %s: %w", p, args[1], err)
			}
			found = append(found, t...)
			return nil
		})
		if err != nil {
			return err
		}
		result = found
	case "files":
		found := []fileDecls{}
		err := blobs(args[1], paths, func(p string, src []byte) error {
			f, err := files(p, src)
			if err != nil {
				return fmt.Errorf("%s at %s: %w", p, args[1], err)
			}
			found = append(found, f)
			return nil
		})
		if err != nil {
			return err
		}
		result = found
	case "calls":
		found, err := calls(args[1], args[2], paths)
		if err != nil {
			return err
		}
		result = found
	case "uses":
		found, err := typedUses(args[1], args[2], paths)
		if err != nil {
			return err
		}
		result = found
	case "decls":
		want := map[string]bool{}
		for _, name := range args[2:] {
			want[name] = true
		}
		found := []decl{}
		err := blobs(args[1], paths, func(p string, src []byte) error {
			mentions := false
			for name := range want {
				if bytes.Contains(src, []byte(name)) {
					mentions = true
					break
				}
			}
			if !mentions {
				return nil
			}
			d, err := decls(p, src, want)
			if err != nil {
				// A file that does not parse declares nothing the census can read.
				fmt.Fprintf(os.Stderr, "go-tests: %s at %s does not parse: %v\n", p, args[1], err)
				return nil
			}
			found = append(found, d...)
			return nil
		})
		if err != nil {
			return err
		}
		result = found
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", " ")
	return enc.Encode(result)
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "go-tests:", err)
		os.Exit(2)
	}
}
