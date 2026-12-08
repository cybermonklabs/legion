package textcheck

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// This file is the walk of TestEveryRecorderScenarioIsListedWithThePoolsItOpens, the same in the
// envoy and the daemon module's textcheck (packages/envoy/internal/textcheck and
// packages/daemon/internal/textcheck); each module's own tables are in its
// recorder_scenario_pools_test.go.
//
// It parses every Go file of the module and lists each setunset.Run call of its test files, keyed
// by file and test. From each scenario's Run value it follows calls by name, as a test binary that
// tests the scenario's package compiles them (that package's test files included, every other
// package's left out):
//
//   - an unqualified call, or reference, to a function or package variable of the same package;
//   - pkg.F, where pkg is a package of the module;
//   - a method call or method value x.M, to every method named M in the calling package and in the
//     module's packages it imports;
//   - a declared function passed as a value, and every function literal of a function it enters.
//
// It records each call of pgxpool.New and pgxpool.NewWithConfig it reaches. A call passes the copy
// policy where the configuration it opens has a policy applied before it (scenarioPoolWalk.policy):
// an always-true ShouldPing, a function or literal that sets one, a harness's policy, or a parameter
// a call bound to one of those.

const (
	scenarioPoolPgxpool  = "github.com/jackc/pgx/v5/pgxpool"
	scenarioPoolSetunset = "github.com/sjawhar/envoy/testdbcost/setunset"
)

// scenarioPoolFile is one parsed Go file of the module.
type scenarioPoolFile struct {
	relative string // slash path from the module's root
	dir      string // its directory, "." for the root
	test     bool   // a _test.go file
	external bool   // its package is an external test package (name_test)
	fset     *token.FileSet
	syntax   *ast.File
	imports  map[string]string // the name the file uses -> the import path
}

// scenarioPoolUnitKey is a package as a test binary compiles it: a directory, and whether the
// package is the directory's external test package.
type scenarioPoolUnitKey struct {
	dir      string
	external bool
}

// scenarioPoolUnit is one package's declarations by name.
type scenarioPoolUnit struct {
	key     scenarioPoolUnitKey
	name    string
	files   []*scenarioPoolFile
	funcs   map[string][]*scenarioPoolDecl
	methods map[string][]*scenarioPoolDecl
	vars    map[string][]*scenarioPoolDecl
}

// scenarioPoolDecl is what the walk enters by name: a function, a method or a package variable's
// value.
type scenarioPoolDecl struct {
	file     *scenarioPoolFile
	unit     *scenarioPoolUnit
	name     string        // the function's name, Type.name for a method, the variable's name
	fn       *ast.FuncDecl // nil for a variable
	value    ast.Expr      // a variable's value
	params   []string
	variadic bool
}

// site names d as the tables do: its file from the module's root and its name.
func (d *scenarioPoolDecl) site() string { return d.file.relative + " " + d.name }

// scenarioPoolModule is the parsed module.
type scenarioPoolModule struct {
	path   string
	files  []*scenarioPoolFile
	units  map[scenarioPoolUnitKey]*scenarioPoolUnit
	byPath map[string]string // import path -> directory
}

// readScenarioPoolFiles parses every .go file under root, passing over node_modules, vendor,
// testdata, dot directories and each directory that holds a go.mod of its own.
func readScenarioPoolFiles(root string) ([]*scenarioPoolFile, error) {
	fset := token.NewFileSet()
	var files []*scenarioPoolFile
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if at == root {
				return nil
			}
			if name := entry.Name(); name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(at, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(at, ".go") {
			return nil
		}
		relative, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		source, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		file, err := parseScenarioPoolFile(fset, filepath.ToSlash(relative), source)
		if err != nil {
			return err
		}
		files = append(files, file)
		return nil
	})
	return files, err
}

// parseScenarioPoolFile parses source as the file relative names.
func parseScenarioPoolFile(fset *token.FileSet, relative string, source []byte) (*scenarioPoolFile, error) {
	syntax, err := parser.ParseFile(fset, relative, source, 0)
	if err != nil {
		return nil, err
	}
	file := &scenarioPoolFile{
		relative: relative, dir: path.Dir(relative), test: strings.HasSuffix(relative, "_test.go"),
		external: strings.HasSuffix(syntax.Name.Name, "_test"), fset: fset, syntax: syntax, imports: map[string]string{},
	}
	for _, spec := range syntax.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		name := path.Base(importPath)
		if len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = path.Base(path.Dir(importPath))
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != "_" && name != "." {
			file.imports[name] = importPath
		}
	}
	return file, nil
}

// newScenarioPoolModule indexes files, the module modulePath's.
func newScenarioPoolModule(modulePath string, files []*scenarioPoolFile) *scenarioPoolModule {
	m := &scenarioPoolModule{path: modulePath, files: files, units: map[scenarioPoolUnitKey]*scenarioPoolUnit{}, byPath: map[string]string{}}
	for _, file := range files {
		key := scenarioPoolUnitKey{dir: file.dir, external: file.external}
		unit := m.units[key]
		if unit == nil {
			unit = &scenarioPoolUnit{key: key, name: file.syntax.Name.Name, funcs: map[string][]*scenarioPoolDecl{},
				methods: map[string][]*scenarioPoolDecl{}, vars: map[string][]*scenarioPoolDecl{}}
			m.units[key] = unit
		}
		unit.files = append(unit.files, file)
		if !file.external {
			importPath := modulePath
			if file.dir != "." {
				importPath += "/" + file.dir
			}
			m.byPath[importPath] = file.dir
		}
		for _, decl := range file.syntax.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				d := &scenarioPoolDecl{file: file, unit: unit, name: decl.Name.Name, fn: decl}
				d.params, d.variadic = scenarioPoolParams(decl.Type)
				if decl.Recv != nil && len(decl.Recv.List) > 0 {
					d.name = scenarioPoolReceiver(decl.Recv.List[0].Type) + "." + decl.Name.Name
					unit.methods[decl.Name.Name] = append(unit.methods[decl.Name.Name], d)
				} else {
					unit.funcs[decl.Name.Name] = append(unit.funcs[decl.Name.Name], d)
				}
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					value := spec.(*ast.ValueSpec)
					for i, name := range value.Names {
						if i < len(value.Values) && name.Name != "_" {
							unit.vars[name.Name] = append(unit.vars[name.Name], &scenarioPoolDecl{file: file, unit: unit, name: name.Name, value: value.Values[i]})
						}
					}
				}
			}
		}
	}
	return m
}

// scenarioPoolParams names a function's parameters in order ("" for one unnamed), and whether its
// last is variadic.
func scenarioPoolParams(fn *ast.FuncType) (names []string, variadic bool) {
	if fn.Params == nil {
		return nil, false
	}
	for _, field := range fn.Params.List {
		_, variadic = field.Type.(*ast.Ellipsis)
		if len(field.Names) == 0 {
			names = append(names, "")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names, variadic
}

// scenarioPoolReceiver is a method's receiver type name, its pointer and type arguments left out.
func scenarioPoolReceiver(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return scenarioPoolReceiver(expr.X)
	case *ast.IndexExpr:
		return scenarioPoolReceiver(expr.X)
	case *ast.IndexListExpr:
		return scenarioPoolReceiver(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return "?"
}

// scenarioPoolScenario is one setunset.Run call: its file and test, and its Run value.
type scenarioPoolScenario struct {
	key  string // "<file> <test>"
	file *scenarioPoolFile
	test *scenarioPoolDecl
	run  ast.Expr // nil where the call writes no Run value
}

// scenarios lists every setunset.Run call of the module's test files, under each name the file
// imports setunset by.
func (m *scenarioPoolModule) scenarios() []*scenarioPoolScenario {
	var found []*scenarioPoolScenario
	for _, file := range m.files {
		if !file.test {
			continue
		}
		var names []string
		for name, importPath := range file.imports {
			if importPath == scenarioPoolSetunset {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		unit := m.units[scenarioPoolUnitKey{dir: file.dir, external: file.external}]
		for _, decl := range file.syntax.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			test := &scenarioPoolDecl{file: file, unit: unit, name: fn.Name.Name, fn: fn}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "Run" {
					return true
				}
				if x, ok := selector.X.(*ast.Ident); !ok || !slices.Contains(names, x.Name) {
					return true
				}
				scenario := &scenarioPoolScenario{key: file.relative + " " + fn.Name.Name, file: file, test: test}
				for _, arg := range call.Args {
					literal, ok := arg.(*ast.CompositeLit)
					if !ok {
						continue
					}
					for _, element := range literal.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Run" {
								scenario.run = pair.Value
							}
						}
					}
				}
				found = append(found, scenario)
				return true
			})
		}
	}
	slices.SortFunc(found, func(a, b *scenarioPoolScenario) int { return strings.Compare(a.key, b.key) })
	return found
}

// scenarioPoolScope is a function as the walk enters it: the parameters a call bound to the copy
// policy (sorted, comma-separated), and the directory whose package the test binary compiles with
// its test files.
type scenarioPoolScope struct {
	decl    *scenarioPoolDecl
	bound   string
	testDir string
}

// scenarioPoolEdge is a call or reference from one scope into another.
type scenarioPoolEdge struct {
	to scenarioPoolScope
	at token.Pos
}

// scenarioPoolOpen is one reached call of pgxpool.New or pgxpool.NewWithConfig.
type scenarioPoolOpen struct {
	site     string // the function holding it, as scenarioPoolDecl.site names it
	at       string // its file and line
	call     string // pgxpool.New or pgxpool.NewWithConfig
	policied bool   // the configuration it opens has the copy policy applied before it
	copied   string // where the configuration is a variable assigned once, that assignment's text
}

// scenarioPoolStep is what one scope calls and opens.
type scenarioPoolStep struct {
	edges []scenarioPoolEdge
	opens []scenarioPoolOpen
}

// scenarioPoolAssign is one assignment of a local variable: its value, the index of the value a
// multi-value call answers, and whether it is a range loop's element over value.
type scenarioPoolAssign struct {
	value  ast.Expr
	index  int
	ranged bool
	pos    token.Pos
}

// scenarioPoolWalk walks one module view.
type scenarioPoolWalk struct {
	module      *scenarioPoolModule
	harness     map[string]string // "<dir> <expression>" -> where the harness sets it
	usedHarness map[string]bool
	steps       map[scenarioPoolScope]*scenarioPoolStep
	locals      map[*scenarioPoolDecl]map[string][]scenarioPoolAssign
	returns     map[scenarioPoolScope]int8
	configs     map[scenarioPoolScope]int8
	setters     map[scenarioPoolScope]int8
	inLocal     map[string]bool
	imports     map[scenarioPoolUnitKey]map[string][]string
}

func newScenarioPoolWalk(module *scenarioPoolModule, harness map[string]string) *scenarioPoolWalk {
	return &scenarioPoolWalk{
		module: module, harness: harness, usedHarness: map[string]bool{}, steps: map[scenarioPoolScope]*scenarioPoolStep{},
		locals: map[*scenarioPoolDecl]map[string][]scenarioPoolAssign{}, returns: map[scenarioPoolScope]int8{},
		configs: map[scenarioPoolScope]int8{}, setters: map[scenarioPoolScope]int8{}, inLocal: map[string]bool{},
		imports: map[scenarioPoolUnitKey]map[string][]string{},
	}
}

// visible is whether a declaration of file is compiled in a test binary of testDir's package.
func visible(file *scenarioPoolFile, testDir string) bool { return !file.test || file.dir == testDir }

// funcsOf are the functions and variables named name of the package in dir.
func (w *scenarioPoolWalk) funcsOf(key scenarioPoolUnitKey, name, testDir string) []*scenarioPoolDecl {
	unit := w.module.units[key]
	if unit == nil {
		return nil
	}
	var out []*scenarioPoolDecl
	for _, d := range append(slices.Clone(unit.funcs[name]), unit.vars[name]...) {
		if visible(d.file, testDir) {
			out = append(out, d)
		}
	}
	return out
}

// methodsOf are the methods named name of the package key and of the module's packages it imports.
func (w *scenarioPoolWalk) methodsOf(key scenarioPoolUnitKey, name, testDir string) []*scenarioPoolDecl {
	var out []*scenarioPoolDecl
	keys := []scenarioPoolUnitKey{key}
	for _, dir := range w.importedDirs(key, testDir) {
		keys = append(keys, scenarioPoolUnitKey{dir: dir})
	}
	for _, k := range keys {
		if unit := w.module.units[k]; unit != nil {
			for _, d := range unit.methods[name] {
				if visible(d.file, testDir) {
					out = append(out, d)
				}
			}
		}
	}
	return out
}

// importedDirs are the module's packages the package key imports, in the files a test binary of
// testDir compiles.
func (w *scenarioPoolWalk) importedDirs(key scenarioPoolUnitKey, testDir string) []string {
	if w.imports[key] == nil {
		w.imports[key] = map[string][]string{}
	}
	if dirs, ok := w.imports[key][testDir]; ok {
		return dirs
	}
	var dirs []string
	if unit := w.module.units[key]; unit != nil {
		for _, file := range unit.files {
			if !visible(file, testDir) {
				continue
			}
			for _, importPath := range file.imports {
				if dir, ok := w.module.byPath[importPath]; ok && !slices.Contains(dirs, dir) && dir != key.dir {
					dirs = append(dirs, dir)
				}
			}
		}
	}
	slices.Sort(dirs)
	w.imports[key][testDir] = dirs
	return dirs
}

// moduleImport is the directory of the module package file imports under name.
func (w *scenarioPoolWalk) moduleImport(file *scenarioPoolFile, name string) (dir, importPath string, imported bool) {
	importPath, imported = file.imports[name]
	if !imported {
		return "", "", false
	}
	dir = w.module.byPath[importPath]
	if dir == "" && importPath == w.module.path {
		dir = "."
	}
	return dir, importPath, true
}

// targets are the declarations a call's function, or a reference, names; fromImport is the
// import path where it names a package outside the module.
func (w *scenarioPoolWalk) targets(s scenarioPoolScope, expr ast.Expr) (out []*scenarioPoolDecl, external, sel string, inspect ast.Expr) {
	file := s.decl.file
	key := s.decl.unit.key
	switch expr := scenarioPoolUnwrap(expr).(type) {
	case *ast.Ident:
		if scenarioPoolShadowed(s.decl, expr) {
			return nil, "", "", nil
		}
		return w.funcsOf(key, expr.Name, s.testDir), "", "", nil
	case *ast.SelectorExpr:
		if x, ok := expr.X.(*ast.Ident); ok && !scenarioPoolShadowed(s.decl, x) {
			if dir, importPath, imported := w.moduleImport(file, x.Name); imported {
				if dir == "" {
					return nil, importPath, expr.Sel.Name, nil
				}
				if found := w.funcsOf(scenarioPoolUnitKey{dir: dir}, expr.Sel.Name, s.testDir); len(found) > 0 {
					return found, "", "", nil
				}
			}
		}
		return w.methodsOf(key, expr.Sel.Name, s.testDir), "", "", expr.X
	}
	return nil, "", "", expr
}

// scenarioPoolShadowed is whether id refers to a declaration inside d's function rather than a
// package declaration. The parser resolves local scopes, including receiver and parameter names,
// short declarations, var declarations, range variables and type-switch bindings. Keeping object
// resolution enabled also distinguishes a declaration's right-hand side from its new binding.
func scenarioPoolShadowed(d *scenarioPoolDecl, id *ast.Ident) bool {
	if d.fn == nil || id.Obj == nil {
		return false
	}
	decl, ok := id.Obj.Decl.(ast.Node)
	return ok && d.fn.Pos() <= decl.Pos() && decl.End() <= d.fn.End()
}

func scenarioPoolUnwrap(expr ast.Expr) ast.Expr {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		default:
			return expr
		}
	}
}

// step is what scope s's body calls, references and opens, read once.
func (w *scenarioPoolWalk) step(s scenarioPoolScope) *scenarioPoolStep {
	if step, ok := w.steps[s]; ok {
		return step
	}
	step := &scenarioPoolStep{}
	w.steps[s] = step
	if s.decl.fn != nil {
		w.inspect(s, s.decl.fn.Body, step)
	} else {
		w.inspect(s, s.decl.value, step)
	}
	return step
}

// inspect reads node in scope s into step.
func (w *scenarioPoolWalk) inspect(s scenarioPoolScope, node ast.Node, step *scenarioPoolStep) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			w.call(s, n, step)
			return false
		case *ast.SelectorExpr, *ast.Ident:
			w.reference(s, n.(ast.Expr), step)
			return false
		case *ast.KeyValueExpr:
			if _, ok := n.Key.(*ast.Ident); !ok {
				w.inspect(s, n.Key, step)
			}
			w.inspect(s, n.Value, step)
			return false
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				return true
			}
			for _, rhs := range n.Rhs {
				w.inspect(s, rhs, step)
			}
			return false
		case *ast.RangeStmt:
			if n.Tok != token.DEFINE {
				return true
			}
			w.inspect(s, n.X, step)
			w.inspect(s, n.Body, step)
			return false
		case *ast.ValueSpec:
			for _, value := range n.Values {
				w.inspect(s, value, step)
			}
			return false
		case *ast.FuncLit:
			w.inspect(s, n.Body, step)
			return false
		case *ast.CompositeLit:
			for _, element := range n.Elts {
				w.inspect(s, element, step)
			}
			return false
		case *ast.LabeledStmt:
			w.inspect(s, n.Stmt, step)
			return false
		case *ast.BranchStmt, *ast.FuncType, *ast.StructType, *ast.InterfaceType, *ast.TypeSpec, *ast.Field, *ast.FieldList,
			*ast.ArrayType, *ast.MapType, *ast.ChanType:
			return false
		}
		return true
	})
}

// reference follows a function, a package variable or a method named as a value.
func (w *scenarioPoolWalk) reference(s scenarioPoolScope, expr ast.Expr, step *scenarioPoolStep) {
	found, external, sel, inner := w.targets(s, expr)
	if external == scenarioPoolPgxpool && (sel == "New" || sel == "NewWithConfig") {
		step.opens = append(step.opens, w.open(s, expr.Pos(), "pgxpool."+sel, false, ""))
	}
	if inner != nil {
		w.inspect(s, inner, step)
	}
	for _, d := range found {
		step.edges = append(step.edges, scenarioPoolEdge{to: scenarioPoolScope{decl: d, testDir: s.testDir}, at: expr.Pos()})
	}
}

// call follows a call, binding each parameter its argument passes the copy policy to, and records
// a call of pgxpool's constructors.
func (w *scenarioPoolWalk) call(s scenarioPoolScope, call *ast.CallExpr, step *scenarioPoolStep) {
	found, external, sel, inner := w.targets(s, call.Fun)
	if external == scenarioPoolPgxpool && (sel == "New" || sel == "NewWithConfig") {
		policied, copied := false, ""
		if sel == "NewWithConfig" && len(call.Args) == 2 {
			policied = w.policiedConfig(s, call.Args[1], call.Pos())
			if id, ok := call.Args[1].(*ast.Ident); ok {
				if assigns := w.localsOf(s.decl)[id.Name]; len(assigns) == 1 && assigns[0].index == 0 && !assigns[0].ranged {
					copied = w.text(s.decl.file, assigns[0].value)
				}
			}
		}
		step.opens = append(step.opens, w.open(s, call.Pos(), "pgxpool."+sel, policied, copied))
	}
	if inner != nil {
		w.inspect(s, inner, step)
	}
	for _, d := range found {
		step.edges = append(step.edges, scenarioPoolEdge{to: scenarioPoolScope{decl: d, bound: w.bindings(s, call, d), testDir: s.testDir}, at: call.Pos()})
	}
	for _, arg := range call.Args {
		w.inspect(s, arg, step)
	}
}

func (w *scenarioPoolWalk) open(s scenarioPoolScope, at token.Pos, call string, policied bool, copied string) scenarioPoolOpen {
	position := s.decl.file.fset.Position(at)
	return scenarioPoolOpen{site: s.decl.site(), at: s.decl.file.relative + ":" + strconv.Itoa(position.Line), call: call, policied: policied, copied: copied}
}

// bindings are d's parameters to which call passes the copy policy.
func (w *scenarioPoolWalk) bindings(s scenarioPoolScope, call *ast.CallExpr, d *scenarioPoolDecl) string {
	if d.fn == nil {
		return ""
	}
	var names []string
	for i, arg := range call.Args {
		index := i
		if d.variadic && index >= len(d.params)-1 {
			index = len(d.params) - 1
		}
		if index >= len(d.params) {
			break
		}
		if name := d.params[index]; name != "" && name != "_" && !slices.Contains(names, name) && w.policy(s, arg) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

// localsOf are d's local variables by name, with each assignment, function literals included.
func (w *scenarioPoolWalk) localsOf(d *scenarioPoolDecl) map[string][]scenarioPoolAssign {
	if locals, ok := w.locals[d]; ok {
		return locals
	}
	locals := map[string][]scenarioPoolAssign{}
	w.locals[d] = locals
	if d.fn == nil {
		return locals
	}
	ast.Inspect(d.fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				switch {
				case len(n.Rhs) == len(n.Lhs):
					locals[id.Name] = append(locals[id.Name], scenarioPoolAssign{value: n.Rhs[i], pos: n.Pos()})
				case len(n.Rhs) == 1:
					locals[id.Name] = append(locals[id.Name], scenarioPoolAssign{value: n.Rhs[0], index: i, pos: n.Pos()})
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if i < len(n.Values) {
					locals[id.Name] = append(locals[id.Name], scenarioPoolAssign{value: n.Values[i], pos: n.Pos()})
				}
			}
		case *ast.RangeStmt:
			if id, ok := n.Key.(*ast.Ident); ok && id.Name != "_" {
				locals[id.Name] = append(locals[id.Name], scenarioPoolAssign{value: n.X, index: -1, pos: n.Pos()})
			}
			if id, ok := n.Value.(*ast.Ident); ok && id.Name != "_" {
				locals[id.Name] = append(locals[id.Name], scenarioPoolAssign{value: n.X, ranged: true, pos: n.Pos()})
			}
		}
		return true
	})
	return locals
}

// text is expr as gofmt writes it.
func (w *scenarioPoolWalk) text(file *scenarioPoolFile, expr ast.Node) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, file.fset, expr); err != nil {
		return ""
	}
	return buf.String()
}

// harnessPolicy is whether expr, written in s's directory, is a harness's copy policy.
func (w *scenarioPoolWalk) harnessPolicy(s scenarioPoolScope, expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
	case *ast.CallExpr:
		if len(e.Args) > 0 {
			return false
		}
		if _, ok := e.Fun.(*ast.SelectorExpr); !ok {
			return false
		}
	default:
		return false
	}
	key := s.decl.file.dir + " " + w.text(s.decl.file, expr)
	if _, ok := w.harness[key]; ok {
		w.usedHarness[key] = true
		return true
	}
	return false
}

// policy is whether expr, in scope s, is the copy policy: a harness's policy, a parameter a call
// bound to it, a local variable every assignment of which is one, an element of a bound list, a
// function or function literal that sets an always-true ShouldPing or applies a policy to its
// configuration as its last statement, an always-true ShouldPing literal, or a call of functions
// each of which answers one.
func (w *scenarioPoolWalk) policy(s scenarioPoolScope, expr ast.Expr) bool {
	expr = scenarioPoolUnparen(expr)
	if w.harnessPolicy(s, expr) {
		return true
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if e.Name == "nil" {
			return false
		}
		if s.bound != "" && slices.Contains(strings.Split(s.bound, ","), e.Name) {
			return true
		}
		if assigns, ok := w.localsOf(s.decl)[e.Name]; ok {
			guard := fmt.Sprintf("%p %s", s.decl, e.Name)
			if w.inLocal[guard] {
				return false
			}
			w.inLocal[guard] = true
			defer delete(w.inLocal, guard)
			for _, assign := range assigns {
				if assign.index != 0 || !w.policy(s, assign.value) {
					return false
				}
			}
			return true
		}
		return w.setterFuncs(s, w.funcsOf(s.decl.unit.key, e.Name, s.testDir))
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			if dir, _, imported := w.moduleImport(s.decl.file, x.Name); imported && dir != "" {
				return w.setterFuncs(s, w.funcsOf(scenarioPoolUnitKey{dir: dir}, e.Sel.Name, s.testDir))
			}
		}
	case *ast.FuncLit:
		return scenarioPoolAlwaysTrue(e) || w.applies(s, e.Type, e.Body)
	case *ast.CallExpr:
		found, _, _, _ := w.targets(s, e.Fun)
		if len(found) == 0 {
			return false
		}
		for _, d := range found {
			if !w.answers(w.returns, scenarioPoolScope{decl: d, bound: w.bindings(s, e, d), testDir: s.testDir}, w.policy) {
				return false
			}
		}
		return true
	}
	return false
}

func scenarioPoolUnparen(expr ast.Expr) ast.Expr {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}

// scenarioPoolAlwaysTrue is whether fn is a ShouldPing that answers true whatever it is asked.
func scenarioPoolAlwaysTrue(fn *ast.FuncLit) bool {
	if len(fn.Body.List) != 1 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	id, ok := ret.Results[0].(*ast.Ident)
	return ok && id.Name == "true"
}

// setterFuncs is whether every one of found, at least one, is a function that makes the copy
// policy of the configuration it is given (applies).
func (w *scenarioPoolWalk) setterFuncs(s scenarioPoolScope, found []*scenarioPoolDecl) bool {
	if len(found) == 0 {
		return false
	}
	for _, d := range found {
		if d.fn == nil {
			return false
		}
		scope := scenarioPoolScope{decl: d, testDir: s.testDir}
		switch w.setters[scope] {
		case 1, 3:
			return false
		case 2:
			continue
		}
		w.setters[scope] = 1
		if !w.applies(scope, d.fn.Type, d.fn.Body) {
			w.setters[scope] = 3
			return false
		}
		w.setters[scope] = 2
	}
	return true
}

// applies is whether a function of type fn and body body applies the copy policy to its first
// parameter as its last statement: calls a policy with it, sets its ShouldPing to one, either
// under an if with no else.
func (w *scenarioPoolWalk) applies(s scenarioPoolScope, fn *ast.FuncType, body *ast.BlockStmt) bool {
	params, _ := scenarioPoolParams(fn)
	if len(params) == 0 || params[0] == "" || body == nil || len(body.List) == 0 {
		return false
	}
	return w.appliesIn(s, body.List[len(body.List)-1], params[0])
}

func (w *scenarioPoolWalk) appliesIn(s scenarioPoolScope, stmt ast.Stmt, config string) bool {
	switch st := stmt.(type) {
	case *ast.ExprStmt:
		call, ok := st.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return false
		}
		id, ok := call.Args[0].(*ast.Ident)
		return ok && id.Name == config && w.policy(s, call.Fun)
	case *ast.AssignStmt:
		if st.Tok != token.ASSIGN || len(st.Lhs) != 1 || len(st.Rhs) != 1 {
			return false
		}
		selector, ok := st.Lhs[0].(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "ShouldPing" {
			return false
		}
		id, ok := selector.X.(*ast.Ident)
		return ok && id.Name == config && w.policy(s, st.Rhs[0])
	case *ast.IfStmt:
		return st.Init == nil && st.Else == nil && len(st.Body.List) > 0 && w.appliesIn(s, st.Body.List[len(st.Body.List)-1], config)
	}
	return false
}

// answers is whether every return statement of scope's function (its literals' left out) that
// answers a first value other than nil answers one judge accepts in scope, and there is one.
func (w *scenarioPoolWalk) answers(memo map[scenarioPoolScope]int8, scope scenarioPoolScope, judge func(scenarioPoolScope, ast.Expr) bool) bool {
	switch memo[scope] {
	case 1, 3:
		return false
	case 2:
		return true
	}
	if scope.decl.fn == nil {
		memo[scope] = 3
		return false
	}
	memo[scope] = 1
	var results []ast.Expr
	ast.Inspect(scope.decl.fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) > 0 {
				if id, ok := n.Results[0].(*ast.Ident); !ok || id.Name != "nil" {
					results = append(results, n.Results[0])
				}
			}
		}
		return true
	})
	ok := len(results) > 0
	for _, result := range results {
		if ok && !judge(scope, result) {
			ok = false
		}
	}
	if ok {
		memo[scope] = 2
	} else {
		memo[scope] = 3
	}
	return ok
}

// policiedConfig is whether the configuration expr, read at pos in scope s, has the copy policy:
// a call of functions each of which answers such a configuration, a variable a policy is applied
// to before pos (a call of a policy with it, or its ShouldPing set to one), or a variable every
// assignment of which is such a configuration.
func (w *scenarioPoolWalk) policiedConfig(s scenarioPoolScope, expr ast.Expr, pos token.Pos) bool {
	expr = scenarioPoolUnparen(expr)
	if call, ok := expr.(*ast.CallExpr); ok {
		found, _, _, _ := w.targets(s, call.Fun)
		if len(found) == 0 {
			return false
		}
		for _, d := range found {
			scope := scenarioPoolScope{decl: d, bound: w.bindings(s, call, d), testDir: s.testDir}
			if !w.answers(w.configs, scope, func(inner scenarioPoolScope, result ast.Expr) bool {
				return w.policiedConfig(inner, result, result.Pos())
			}) {
				return false
			}
		}
		return true
	}
	if s.decl.fn == nil {
		return false
	}
	text := w.text(s.decl.file, expr)
	applied := false
	ast.Inspect(s.decl.fn.Body, func(n ast.Node) bool {
		if applied || n == nil || n.Pos() >= pos {
			return false
		}
		if n.End() > pos {
			return true
		}
		switch n := n.(type) {
		case *ast.CallExpr:
			if len(n.Args) == 1 && w.text(s.decl.file, n.Args[0]) == text && w.policy(s, n.Fun) {
				applied = true
			}
		case *ast.AssignStmt:
			if n.Tok == token.ASSIGN && len(n.Lhs) == 1 && len(n.Rhs) == 1 && w.text(s.decl.file, n.Lhs[0]) == text+".ShouldPing" && w.policy(s, n.Rhs[0]) {
				applied = true
			}
		case *ast.RangeStmt:
			// a range over bound options that applies each (cipher's Open)
			if value, ok := n.Value.(*ast.Ident); ok && w.policy(s, n.X) && len(n.Body.List) == 1 {
				if st, ok := n.Body.List[0].(*ast.ExprStmt); ok {
					if call, ok := st.X.(*ast.CallExpr); ok && len(call.Args) == 1 && w.text(s.decl.file, call.Args[0]) == text {
						if fun, ok := call.Fun.(*ast.Ident); ok && fun.Name == value.Name {
							applied = true
						}
					}
				}
			}
		}
		return !applied
	})
	if applied {
		return true
	}
	id, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	assigns := w.localsOf(s.decl)[id.Name]
	if len(assigns) == 0 {
		return false
	}
	for _, assign := range assigns {
		if assign.index != 0 || assign.ranged || assign.pos >= pos || !w.policiedConfig(s, assign.value, assign.pos) {
			return false
		}
	}
	return true
}

// scenarioPoolHop is how the walk first reached a scope: the scope it came from and where.
type scenarioPoolHop struct {
	from scenarioPoolScope
	at   token.Pos
	root bool
}

// scenarioPoolReach is one walk from a root: each scope it reached and how, each open with the
// scope holding it, and each pruned (exempt) function it reached.
type scenarioPoolReach struct {
	hops   map[scenarioPoolScope]scenarioPoolHop
	opens  []scenarioPoolReached
	pruned map[string]scenarioPoolScope
}

type scenarioPoolReached struct {
	open  scenarioPoolOpen
	scope scenarioPoolScope
	root  bool
}

// reach walks breadth first from root's step, entering no function prune names.
func (w *scenarioPoolWalk) reach(rootScope scenarioPoolScope, root *scenarioPoolStep, prune func(string) bool) *scenarioPoolReach {
	r := &scenarioPoolReach{hops: map[scenarioPoolScope]scenarioPoolHop{}, pruned: map[string]scenarioPoolScope{}}
	for _, open := range root.opens {
		r.opens = append(r.opens, scenarioPoolReached{open: open, scope: rootScope, root: true})
	}
	var queue []scenarioPoolScope
	enqueue := func(from scenarioPoolScope, isRoot bool, edges []scenarioPoolEdge) {
		for _, edge := range edges {
			if _, seen := r.hops[edge.to]; seen {
				continue
			}
			r.hops[edge.to] = scenarioPoolHop{from: from, at: edge.at, root: isRoot}
			queue = append(queue, edge.to)
		}
	}
	enqueue(rootScope, true, root.edges)
	for len(queue) > 0 {
		scope := queue[0]
		queue = queue[1:]
		if prune(scope.decl.site()) {
			if _, ok := r.pruned[scope.decl.site()]; !ok {
				r.pruned[scope.decl.site()] = scope
			}
			continue
		}
		step := w.step(scope)
		for _, open := range step.opens {
			r.opens = append(r.opens, scenarioPoolReached{open: open, scope: scope})
		}
		enqueue(scope, false, step.edges)
	}
	return r
}

// chain names how r reached scope from its root, one call to a line.
func (r *scenarioPoolReach) chain(scope scenarioPoolScope, root bool) string {
	var hops []string
	for !root {
		hop, ok := r.hops[scope]
		if !ok {
			break
		}
		position := hop.from.decl.file.fset.Position(hop.at)
		hops = append(hops, fmt.Sprintf("%s (%s:%d)", scope.decl.name, hop.from.decl.file.relative, position.Line))
		scope, root = hop.from, hop.root
	}
	slices.Reverse(hops)
	return strings.Join(append([]string{"Run"}, hops...), " -> ")
}

// scenarioPoolRoute is a pool a route opens with the copy policy: how it takes it, and, where its
// configuration is a copy of a route's pool's, the expression it copies.
type scenarioPoolRoute struct {
	how    string
	copies string
}

// scenarioPoolExemption is a function the name-level walk reaches that no scenario runs: why, the
// scenarios ("<file> <test>") whose walk reaches it, and the pools ("<file> <function>") it would
// open that no route covers.
type scenarioPoolExemption struct {
	why   string
	by    []string
	opens []string
}

// scenarioPoolInventory is what TestEveryRecorderScenarioIsListedWithThePoolsItOpens judges.
type scenarioPoolInventory struct {
	listed      []string
	offences    []string
	usedRoutes  map[string][]string // route -> the scenarios that reach it with the policy
	usedExempt  map[string][]string // exemption -> the scenarios that reach it
	exemptOpens map[string][]string // exemption -> the uncovered pools it hides
	usedHarness map[string]bool
}

// judge is whether open is covered: inside a route, with the copy policy.
func scenarioPoolCovered(open scenarioPoolOpen, routes map[string]scenarioPoolRoute) (string, bool) {
	route, ok := routes[open.site]
	switch {
	case !ok:
		return "is in no route and no exemption", false
	case open.policied, route.copies != "" && open.copied == route.copies:
		return "", true
	}
	return "is a route's pool reached without the copy policy", false
}

// inventory walks every scenario of module.
func scenarioPoolsOf(module *scenarioPoolModule, routes map[string]scenarioPoolRoute, harness map[string]string, exempt map[string]scenarioPoolExemption) *scenarioPoolInventory {
	w := newScenarioPoolWalk(module, harness)
	inv := &scenarioPoolInventory{usedRoutes: map[string][]string{}, usedExempt: map[string][]string{}, exemptOpens: map[string][]string{}}
	prune := func(site string) bool { _, ok := exempt[site]; return ok }
	reachedFrom := map[string]scenarioPoolScope{}
	for _, scenario := range module.scenarios() {
		inv.listed = append(inv.listed, scenario.key)
		if scenario.run == nil {
			inv.offences = append(inv.offences, scenario.key+": the setunset.Run call writes no Run value in its Scenario literal, which the walk starts from")
			continue
		}
		rootScope := scenarioPoolScope{decl: scenario.test, testDir: scenario.file.dir}
		root := &scenarioPoolStep{}
		w.inspect(rootScope, scenario.run, root)
		r := w.reach(rootScope, root, prune)
		seen := map[string]bool{}
		for _, reached := range r.opens {
			if why, ok := scenarioPoolCovered(reached.open, routes); !ok {
				line := fmt.Sprintf("%s: %s %s (%s) %s\n\t\tvia %s", scenario.key, reached.open.call, reached.open.site, reached.open.at, why, r.chain(reached.scope, reached.root))
				if !seen[line] {
					seen[line] = true
					inv.offences = append(inv.offences, line)
				}
				continue
			}
			if !slices.Contains(inv.usedRoutes[reached.open.site], scenario.key) {
				inv.usedRoutes[reached.open.site] = append(inv.usedRoutes[reached.open.site], scenario.key)
			}
		}
		for site, scope := range r.pruned {
			inv.usedExempt[site] = append(inv.usedExempt[site], scenario.key)
			if _, ok := reachedFrom[site]; !ok {
				reachedFrom[site] = scope
			}
		}
	}
	for site, scope := range reachedFrom {
		from := scenarioPoolScope{decl: scope.decl, testDir: scope.testDir}
		r := w.reach(from, w.step(from), func(other string) bool { return other != site && prune(other) })
		var opens []string
		for _, reached := range r.opens {
			if _, ok := scenarioPoolCovered(reached.open, routes); !ok && !slices.Contains(opens, reached.open.site) {
				opens = append(opens, reached.open.site)
			}
		}
		slices.Sort(opens)
		inv.exemptOpens[site] = opens
	}
	inv.usedHarness = w.usedHarness
	slices.Sort(inv.offences)
	return inv
}
