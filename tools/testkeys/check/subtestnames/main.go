// Command subtestnames prints the names that the Go test binary of a directory reports, as far as
// its source decides them: each top-level test, each constant-named subtest, and a refusal for
// each other place that registers a subtest.
//
// Usage:
//
//	subtestnames [-json] <dir>...
//
// Each line is one of these, with tabs between the fields. With -json it is an object instead.
//
//	<dir>	<name>
//	<dir>	?<test>	<file>:<line>	<reason>: <the name's expression>
//
// The second form is a refusal: <test> can report subtests from that line that this list leaves
// out. Its <test> is empty where no test that this program follows reaches the line.
//
// A constant-named subtest is a call of (*testing.T).Run with a constant name and a function
// literal, which its test always makes exactly once. go list says which files and packages a test
// binary has, and go/types which function a call names, which strings are constant and which
// variables are the same.
//
// The program walks each test's body in the order it runs, and the body of each function it calls
// that can lead to a call of Run, in whichever package that function is.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/doc"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type record struct {
	Dir    string `json:"dir"`
	Name   string `json:"name,omitempty"`
	Parent string `json:"parent,omitempty"`
	Where  string `json:"where,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func main() {
	asJSON := flag.Bool("json", false, "print one JSON object per line")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: subtestnames [-json] <dir>...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	out := bufio.NewWriter(os.Stdout)
	if err := errors.Join(run(out, os.Stderr, *asJSON, flag.Args()), out.Flush()); err != nil {
		fmt.Fprintln(os.Stderr, "subtestnames:", err)
		os.Exit(1)
	}
}

func run(out, errs io.Writer, asJSON bool, dirs []string) error {
	modules := map[string][]string{}
	for _, dir := range dirs {
		root := moduleRoot(dir)
		modules[root] = append(modules[root], dir)
	}
	loaders := map[string]*loader{}
	failed := 0
	for _, dir := range dirs {
		root := moduleRoot(dir)
		if loaders[root] == nil {
			loaders[root] = newLoader(root, modules[root])
		}
		records, err := loaders[root].scan(dir)
		if err != nil {
			fmt.Fprintf(errs, "subtestnames: %s: %v\n", dir, err)
			failed++
		}
		for _, r := range records {
			if err := printRecord(out, asJSON, r); err != nil {
				return err
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d directories could not be read", failed, len(dirs))
	}
	return nil
}

func printRecord(out io.Writer, asJSON bool, r record) error {
	if asJSON {
		return json.NewEncoder(out).Encode(r)
	}
	line := r.Dir + "\t" + r.Name
	if r.Name == "" {
		line = r.Dir + "\t?" + r.Parent + "\t" + r.Where + "\t" + r.Reason
	}
	_, err := fmt.Fprintln(out, line)
	return err
}

func moduleRoot(dir string) string {
	at, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(at, "go.mod")); err == nil {
			return at
		}
		if at == filepath.Dir(at) {
			return ""
		}
		at = filepath.Dir(at)
	}
}

// listed is what go list says of a package. A package that a test binary compiles anew, because
// it holds test files or imports a package that does, is listed again as "path [tested.test]", and
// ImportMap names that copy for the packages that import it.
type listed struct {
	ImportPath, Dir, ForTest string
	GoFiles, CgoFiles        []string
	ImportMap                map[string]string
	Error                    *struct{ Err string }
}

type loader struct {
	err    error
	fset   *token.FileSet
	listed map[string]*listed
	byDir  map[string]*listed
	loaded map[string]*source
	run    *types.Func
	t      types.Type
}

// source is a type-checked package. Only a package that imports testing can name the type of a
// subtest's body, so only such a package keeps its syntax, its functions and who uses what.
type source struct {
	types   *types.Package
	info    *types.Info
	files   []*ast.File
	imports []*source
	bodies  map[any]*body
	users   map[any][]any
	named   map[*ast.FuncLit]bool
}

// body is the code that a function, a local variable that always holds one function literal, or a
// package variable's initializer stands for. Only the last has no parameters.
type body struct {
	src    *source
	params *ast.FieldList
	code   ast.Node
}

func newLoader(root string, dirs []string) *loader {
	l := &loader{fset: token.NewFileSet(), listed: map[string]*listed{}, byDir: map[string]*listed{}, loaded: map[string]*source{}}
	if root == "" {
		l.err = errors.New("no go.mod in the directory or above it")
		return l
	}
	args := []string{"list", "-e", "-deps", "-test", "-json=ImportPath,Dir,ForTest,GoFiles,CgoFiles,ImportMap,Error", "testing"}
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			l.err = err
			return l
		}
		args = append(args, abs)
	}
	cmd := exec.Command("go", args...)
	var stderr bytes.Buffer
	cmd.Dir, cmd.Stderr = root, &stderr
	text, err := cmd.Output()
	if err != nil {
		l.err = fmt.Errorf("go list: %w\n%s", err, stderr.Bytes())
		return l
	}
	for decoder := json.NewDecoder(bytes.NewReader(text)); decoder.More(); {
		p := &listed{}
		if err := decoder.Decode(p); err != nil {
			l.err = fmt.Errorf("the output of go list: %w", err)
			return l
		}
		l.listed[p.ImportPath] = p
		if p.ForTest == "" && !strings.HasSuffix(p.ImportPath, ".test") {
			l.byDir[p.Dir] = p
		}
	}
	src, err := l.load("testing")
	if err != nil {
		l.err = err
		return l
	}
	l.t = types.NewPointer(src.types.Scope().Lookup("T").Type())
	run, _, _ := types.LookupFieldOrMethod(l.t, false, src.types, "Run")
	l.run = run.(*types.Func)
	return l
}

func (l *loader) load(path string) (*source, error) {
	if path == "unsafe" {
		return &source{types: types.Unsafe}, nil
	}
	if src := l.loaded[path]; src != nil {
		return src, nil
	}
	p := l.listed[path]
	if p == nil {
		return nil, fmt.Errorf("go list does not list %s", path)
	}
	src := &source{}
	usesTesting := false
	for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
		file, err := parser.ParseFile(l.fset, filepath.Join(p.Dir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		src.files = append(src.files, file)
		usesTesting = usesTesting || slices.ContainsFunc(file.Imports, func(s *ast.ImportSpec) bool { return s.Path.Value == `"testing"` })
	}
	conf := types.Config{
		IgnoreFuncBodies: !usesTesting,
		FakeImportC:      true,
		Sizes:            types.SizesFor("gc", build.Default.GOARCH),
		Importer: importer(func(name string) (*types.Package, error) {
			imported, err := l.load(cmp.Or(p.ImportMap[name], name))
			if err != nil {
				return nil, err
			}
			src.imports = append(src.imports, imported)
			return imported.types, nil
		}),
	}
	if usesTesting {
		src.info = &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	}
	var err error
	if src.types, err = conf.Check(path, l.fset, src.files, src.info); err != nil {
		return nil, err
	}
	if usesTesting {
		l.index(src)
	} else {
		src.files = nil
	}
	l.loaded[path] = src
	return src, nil
}

type importer func(string) (*types.Package, error)

func (f importer) Import(path string) (*types.Package, error) { return f(path) }

func (l *loader) index(src *source) {
	src.bodies, src.users, src.named = map[any]*body{}, map[any][]any{}, map[*ast.FuncLit]bool{}
	add := func(object types.Object, params *ast.FieldList, code ast.Node) {
		src.bodies[object] = &body{src, params, code}
		ast.Inspect(code, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				used := l.key(src.info.Uses[id])
				src.users[used] = append(src.users[used], object)
			}
			return true
		})
	}
	literals, reassigned := map[types.Object]*ast.FuncLit{}, map[types.Object]bool{}
	for _, file := range src.files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				object := src.info.Defs[decl.Name]
				add(object, decl.Type.Params, decl.Body)
				if decl.Recv != nil {
					src.users[object] = append(src.users[object], decl.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					spec, ok := spec.(*ast.ValueSpec)
					if !ok || len(spec.Values) == 0 {
						continue
					}
					for i, name := range spec.Names {
						value := spec.Values[min(i, len(spec.Values)-1)]
						if lit, ok := value.(*ast.FuncLit); ok && len(spec.Values) == len(spec.Names) {
							src.named[lit] = true
							add(src.info.Defs[name], lit.Type.Params, lit.Body)
							continue
						}
						add(src.info.Defs[name], nil, value)
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, left := range n.Lhs {
					id, ok := left.(*ast.Ident)
					if !ok {
						continue
					}
					reassigned[src.info.Uses[id]] = true
					if object := src.info.Defs[id]; object != nil && len(n.Lhs) == len(n.Rhs) {
						if lit, ok := n.Rhs[i].(*ast.FuncLit); ok {
							literals[object] = lit
						}
					}
				}
			case *ast.UnaryExpr:
				if id, ok := n.X.(*ast.Ident); ok && n.Op == token.AND {
					reassigned[src.info.Uses[id]] = true
				}
			}
			return true
		})
	}
	for object, lit := range literals {
		if !reassigned[object] {
			src.named[lit] = true
			add(object, lit.Type.Params, lit.Body)
		}
	}
}

// alias records that a variable holds the *testing.T of a test, as t2 := t does.
func (w *walker) alias(stmt *ast.AssignStmt, e env) {
	if len(stmt.Lhs) != len(stmt.Rhs) {
		return
	}
	for i, left := range stmt.Lhs {
		id, ok := left.(*ast.Ident)
		if !ok {
			continue
		}
		object := e.src.info.Defs[id]
		if object == nil {
			object = e.src.info.Uses[id]
		}
		if object == nil {
			continue
		}
		delete(w.tests, object)
		if test, held := w.testOf(stmt.Rhs[i], e); held {
			w.tests[object] = test
		}
	}
}

// key is what a use of the object can run. A call through an interface can run any method of the
// name, so its key is the name; one whose signature is that of (*testing.T).Run counts as that.
func (l *loader) key(object types.Object) any {
	f, ok := object.(*types.Func)
	if !ok || l.run == nil {
		return object
	}
	f = f.Origin()
	switch receiver := f.Signature().Recv(); {
	case f.Name() == "Run" && types.Identical(f.Signature(), l.run.Signature()):
		return l.run
	case receiver != nil && types.IsInterface(receiver.Type()):
		return f.Name()
	}
	return f
}

// walker follows the tests of one test binary. registers holds the key of all code that can lead
// to a call of Run, tests the test whose *testing.T a variable holds, counts what unique counts,
// and taken each name that a refused call may have used.
type walker struct {
	*loader
	dir       string
	sources   []*source
	registers map[any]bool
	tests     map[types.Object]string
	counts    map[string]int
	taken     map[string]bool
	active    map[any]bool
	seen      map[*ast.CallExpr]bool
	records   []record
}

// env is where the walk is: the package of the code, the test that runs it, and why this program
// cannot say that the code runs exactly once, if it cannot.
type env struct {
	src    *source
	test   string
	unsure string
}

func (e env) because(reason string) env {
	e.unsure = cmp.Or(e.unsure, reason)
	return e
}

func (l *loader) scan(dir string) ([]record, error) {
	if l.err != nil {
		return nil, l.err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	p := l.byDir[abs]
	if p == nil {
		return nil, errors.New("go list finds no package there")
	}
	if p.Error != nil {
		return nil, errors.New(p.Error.Err)
	}
	w := &walker{
		loader: l, dir: filepath.Clean(dir), registers: map[any]bool{}, tests: map[types.Object]string{},
		counts: map[string]int{}, taken: map[string]bool{}, active: map[any]bool{}, seen: map[*ast.CallExpr]bool{},
	}
	type testFile struct {
		src  *source
		file *ast.File
	}
	var files []testFile
	for _, path := range []string{p.ImportPath, p.ImportPath + "_test"} {
		path += " [" + p.ImportPath + ".test]"
		if l.listed[path] == nil {
			continue
		}
		src, err := l.load(path)
		if err != nil {
			return nil, err
		}
		w.link(src, map[*source]bool{})
		for _, file := range src.files {
			if strings.HasSuffix(l.fset.Position(file.Package).Filename, "_test.go") {
				files = append(files, testFile{src, file})
			}
		}
	}
	w.mark(l.run)
	for _, kind := range []string{"Test", "Fuzz"} {
		for _, f := range files {
			for _, decl := range f.file.Decls {
				if decl, ok := decl.(*ast.FuncDecl); ok && isTest(decl, f.src, kind) {
					e := env{src: f.src, test: decl.Name.Name}
					w.records = append(w.records, record{Dir: w.dir, Name: e.test})
					if kind == "Fuzz" {
						w.refuse(decl, e.test, "its seed corpus names its subtests", decl.Name)
						e.unsure = "a fuzz target decides whether it runs"
					}
					w.enter(f.src.info.Defs[decl.Name], nil, decl.Name, e)
				}
			}
		}
	}
	for _, f := range files {
		examples := doc.Examples(f.file)
		slices.SortFunc(examples, func(a, b *doc.Example) int { return a.Order - b.Order })
		for _, example := range examples {
			if example.Output != "" || example.EmptyOutput {
				w.records = append(w.records, record{Dir: w.dir, Name: "Example" + example.Name})
			}
		}
	}
	for _, f := range files {
		ast.Inspect(f.file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && !w.seen[call] {
				if id := callee(call); id != nil && l.key(f.src.info.Uses[id]) == l.run {
					w.refuse(call, "", "no test that this program follows reaches it", call.Args[0])
				}
			}
			return true
		})
	}
	for path, listed := range l.listed {
		if listed.ForTest == p.ImportPath {
			delete(l.loaded, path)
		}
	}
	return w.records, nil
}

func isTest(decl *ast.FuncDecl, src *source, kind string) bool {
	rest, ok := strings.CutPrefix(decl.Name.Name, kind)
	first, _ := utf8.DecodeRuneInString(rest)
	if !ok || decl.Recv != nil || unicode.IsLower(first) {
		return false
	}
	signature := src.info.Defs[decl.Name].(*types.Func).Signature()
	return signature.Results().Len() == 0 && signature.Params().Len() == 1 &&
		signature.Params().At(0).Type().String() == "*testing."+kind[:1]
}

func (w *walker) link(src *source, linked map[*source]bool) {
	if linked[src] || slices.Contains(w.sources, src) {
		return
	}
	linked[src] = true
	if src.info != nil {
		w.sources = append(w.sources, src)
	}
	for _, imported := range src.imports {
		w.link(imported, linked)
	}
}

func (w *walker) mark(key any) {
	if w.registers[key] {
		return
	}
	w.registers[key] = true
	for _, src := range w.sources {
		for _, user := range src.users[key] {
			w.mark(user)
		}
	}
}

func (w *walker) refuse(at ast.Node, test, reason string, what ast.Expr) {
	position := w.fset.Position(at.Pos())
	r := record{Dir: w.dir, Parent: test, Where: position.Filename + ":" + strconv.Itoa(position.Line), Reason: reason + ": " + types.ExprString(what)}
	if wd, err := os.Getwd(); err == nil {
		if short, ok := strings.CutPrefix(r.Where, wd+string(filepath.Separator)); ok {
			r.Where = short
		}
	}
	if !slices.Contains(w.records, r) {
		w.records = append(w.records, r)
	}
}

func (w *walker) walk(n ast.Node, e env) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IfStmt:
			if n.Init != nil {
				w.walk(n.Init, e)
			}
			w.walk(n.Cond, e)
			branch := e.because("a condition decides whether it runs")
			w.walk(n.Body, branch)
			if n.Else != nil {
				w.walk(n.Else, branch)
			}
		case *ast.BinaryExpr:
			w.walk(n.X, e)
			if n.Op == token.LAND || n.Op == token.LOR {
				e = e.because("a condition decides whether it runs")
			}
			w.walk(n.Y, e)
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			w.children(n, e.because("a case decides whether it runs"))
		case *ast.ForStmt, *ast.RangeStmt:
			w.children(n, e.because("a loop decides how often it runs"))
		case *ast.GoStmt, *ast.DeferStmt:
			w.children(n, e.because("a go or defer statement decides when it runs"))
		case *ast.FuncLit:
			if !e.src.named[n] {
				w.bind(e.src, n.Type.Params, nil, e)
				w.walk(n.Body, e.because("the caller of a function value decides whether it runs"))
			}
		case *ast.CallExpr:
			w.call(n, e)
		case *ast.AssignStmt:
			for _, x := range n.Rhs {
				w.walk(x, e)
			}
			for _, x := range n.Lhs {
				w.walk(x, e)
			}
			w.alias(n, e)
		case *ast.Ident:
			if key := w.key(e.src.info.Uses[n]); w.registers[key] {
				w.enter(key, nil, n, e.because("the caller of a function value decides whether it runs"))
			}
		default:
			return true
		}
		return false
	})
}

func (w *walker) children(parent ast.Node, e env) {
	ast.Inspect(parent, func(n ast.Node) bool {
		if n != nil && n != parent {
			w.walk(n, e)
		}
		return n == parent
	})
}

func callee(call *ast.CallExpr) *ast.Ident {
	f := ast.Unparen(call.Fun)
	switch generic := f.(type) {
	case *ast.IndexExpr:
		f = generic.X
	case *ast.IndexListExpr:
		f = generic.X
	}
	switch f := f.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}

func (w *walker) call(call *ast.CallExpr, e env) {
	id := callee(call)
	var key any
	if id != nil {
		key = w.key(e.src.info.Uses[id])
	}
	selector, isMethod := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if key == w.run && isMethod && len(call.Args) == 2 {
		w.subtest(call, selector.X, e)
		return
	}
	for _, arg := range call.Args {
		w.walk(arg, e)
	}
	if lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit); ok {
		w.bind(e.src, lit.Type.Params, call.Args, e)
		w.walk(lit.Body, e)
		return
	}
	if !w.registers[key] {
		w.walk(call.Fun, e)
		return
	}
	if isMethod {
		w.walk(selector.X, e)
	}
	w.enter(key, call.Args, id, e)
}

// enter walks the code that the key stands for, as the call or the use of id in e runs it.
func (w *walker) enter(key any, args []ast.Expr, id *ast.Ident, e env) {
	var b *body
	for _, src := range w.sources {
		b = cmp.Or(b, src.bodies[key])
	}
	switch {
	case b == nil:
		w.refuse(id, e.test, "an interface method that can register subtests is called", id)
	case w.active[key]:
		w.refuse(id, e.test, "a function that can register subtests calls itself", id)
	default:
		w.active[key] = true
		if b.params != nil {
			w.bind(b.src, b.params, args, e)
		}
		w.walk(b.code, env{src: b.src, test: e.test, unsure: e.unsure})
		delete(w.active, key)
	}
}

// bind records which test's *testing.T each parameter holds. Without arguments the caller is not
// known, and a *testing.T is taken for that of the test that the walk is in.
func (w *walker) bind(src *source, params *ast.FieldList, args []ast.Expr, e env) {
	i := 0
	for _, field := range params.List {
		for _, name := range field.Names {
			param := src.info.Defs[name]
			delete(w.tests, param)
			if args == nil && types.Identical(param.Type(), w.t) {
				w.tests[param] = e.test
			} else if i < len(args) {
				if test, ok := w.testOf(args[i], e); ok {
					w.tests[param] = test
				}
			}
			i++
		}
	}
}

func (w *walker) testOf(x ast.Expr, e env) (string, bool) {
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok {
		return "", false
	}
	test, ok := w.tests[e.src.info.Uses[id]]
	return test, ok
}

func (w *walker) subtest(call *ast.CallExpr, receiver ast.Expr, e env) {
	w.seen[call] = true
	name, code := call.Args[0], call.Args[1]
	w.walk(name, e)
	test, known := w.testOf(receiver, e)
	value := e.src.info.Types[name].Value
	subname := ""
	if value != nil {
		subname = rewrite(constant.StringVal(value))
	}
	base := test + "/" + subname
	reason := e.unsure
	switch {
	case reason != "":
	case !known:
		test, reason = e.test, "the test that "+types.ExprString(receiver)+" belongs to is not known"
	case value == nil:
		reason = "its name is not a constant"
	case w.poisoned(test, base):
		reason = "a refused subtest may have taken its name"
	}
	if reason != "" {
		test = cmp.Or(test, e.test)
		w.poison(test, base, value != nil)
		w.refuse(call, test, reason, name)
		w.body(code, env{src: e.src, test: test, unsure: "the subtest around it is refused"})
		return
	}
	w.records = append(w.records, record{Dir: w.dir, Name: w.unique(test, subname)})
	w.body(code, env{src: e.src, test: w.records[len(w.records)-1].Name})
}

// body walks what a Run call runs: a function literal, or a function that the code names, which
// runs once with the subtest's own *testing.T.
func (w *walker) body(code ast.Expr, e env) {
	if lit, ok := ast.Unparen(code).(*ast.FuncLit); ok {
		w.bind(e.src, lit.Type.Params, nil, e)
		w.walk(lit.Body, e)
		return
	}
	if id := callee(&ast.CallExpr{Fun: code}); id != nil {
		if key := w.key(e.src.info.Uses[id]); w.registers[key] {
			w.enter(key, nil, id, e)
		}
		return
	}
	w.walk(code, e)
}

// poison records that a refused call may have taken a name: the one it names, or any name under
// the test and its subtests when this program cannot read its name.
func (w *walker) poison(test, base string, named bool) {
	if named {
		w.taken[base] = true
		return
	}
	w.taken[test+"/"] = true
}

// poisoned reports whether a refused call may have taken this name. A name that holds a slash
// lies under paths that the test's own name does not spell, so the walk goes up from the name
// itself, not from the test: a refusal under TestX/a can take the name TestX/a/b that a sibling
// of TestX registers as "a/b".
func (w *walker) poisoned(test, base string) bool {
	if w.taken[base] {
		return true
	}
	for at := base; at != ""; {
		cut := strings.LastIndex(at, "/")
		if cut < 0 {
			return false
		}
		if at = at[:cut]; w.taken[at+"/"] {
			return true
		}
	}
	return false
}

// unique is (*matcher).unique of the testing package. Its counter is keyed by the whole name, so
// a subtest named "a/b" and a subtest "b" of a subtest "a" count as one name.
func (w *walker) unique(parent, subname string) string {
	base := parent + "/" + subname
	for {
		n := w.counts[base]
		w.counts[base]++
		if n == 0 && subname != "" {
			if prefix, number := subtestNumber(base); prefix != base && number < w.counts[prefix] {
				continue
			}
			return base
		}
		if name := fmt.Sprintf("%s#%02d", base, n); w.counts[name] == 0 {
			return name
		}
	}
}

// subtestNumber is parseSubtestNumber of the testing package.
func subtestNumber(name string) (string, int) {
	i := strings.LastIndex(name, "#")
	if i < 0 {
		return name, 0
	}
	prefix, suffix := name[:i], name[i+1:]
	if len(suffix) < 2 || len(suffix) > 2 && suffix[0] == '0' {
		return name, 0
	}
	if suffix == "00" && !strings.HasSuffix(prefix, "/") {
		return name, 0
	}
	n, err := strconv.ParseInt(suffix, 10, 32)
	if err != nil || n < 0 {
		return name, 0
	}
	return prefix, int(n)
}

// rewrite is rewrite of the testing package, whose isSpace lists the runes of unicode.IsSpace.
func rewrite(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
